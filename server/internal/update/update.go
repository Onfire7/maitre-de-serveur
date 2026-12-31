// Package update drives bootc on a Node: report the booted, staged and
// rollback images, stage a new image (bootc switch), roll back, reboot.
// Decision 82: updates are staged; the Console decides whether to reboot
// right away.
package update

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

// Runner executes bootc and systemctl; swapped for a fake in tests.
type Runner interface {
	// Run executes a command and returns its combined output.
	Run(ctx context.Context, name string, args ...string) (string, error)
	// Switch runs `bootc switch` streaming progress events (bootc
	// --progress-fd) to progress until the command exits.
	Switch(ctx context.Context, image string, progress func(Progress)) error
	// Upgrade runs `bootc upgrade`: same reference, newer digest. bootc
	// treats a switch to the current reference as "unchanged" and pulls
	// nothing, so a rebuilt tag needs this path.
	Upgrade(ctx context.Context, progress func(Progress)) error
}

// Progress is one event from bootc's --progress-fd stream. Only the fields
// the Console shows are decoded. bootc writes the field names in camelCase
// (crates/lib/src/progress_jsonl.rs).
type Progress struct {
	Type        string `json:"type"`
	Task        string `json:"task"`
	Description string `json:"description"`
	Bytes       uint64 `json:"bytes"`
	BytesTotal  uint64 `json:"bytesTotal"`
	Steps       uint64 `json:"steps"`
	StepsTotal  uint64 `json:"stepsTotal"`
}

// stagingBands are the parts of the staging fraction each bootc task fills,
// in the order bootc runs them: pulling by bytes (most of the time), then
// importing and staging by steps.
var stagingBands = map[string][2]float64{
	"pulling":   {0, 0.8},
	"importing": {0.8, 0.9},
	"staging":   {0.9, 1},
}

// stagingProgress turns bootc's events into one staging fraction that only
// goes up. Each bootc task counts from 0, so each fills its own band. A
// pulling steps event is a retry (id pull-retry): its steps count attempts,
// not work, so it leaves the fraction where it was, as does any task not
// listed.
type stagingProgress struct{ frac float64 }

func (s *stagingProgress) next(p Progress) float64 {
	band, ok := stagingBands[p.Task]
	var done, total uint64
	switch {
	case !ok:
	case p.Task == "pulling":
		if p.Type == "ProgressBytes" {
			done, total = p.Bytes, p.BytesTotal
		}
	default:
		done, total = p.Steps, p.StepsTotal
	}
	if total > 0 {
		f := min(float64(done)/float64(total), 1)
		s.frac = max(s.frac, band[0]+f*(band[1]-band[0]))
	}
	return s.frac
}

// Manager serialises update operations on one Node.
type Manager struct {
	run Runner
	log *slog.Logger
	// RegistriesDir receives insecure-registry drop-ins
	// (default /etc/containers/registries.conf.d).
	RegistriesDir string
	// OnStart runs before an update starts, so the Node can mark itself
	// as updating in its record first (decision 214); OnEnd when one ends
	// without the reboot (it failed, or was only staged). Both optional; a
	// reboot's end is recorded at the next start (Back).
	OnStart func(image, requestedBy string)
	OnEnd   func(outcome maitrev1.UpdateRun_Outcome, msg string)
	// OnRestart runs just before an update's reboot, so the Node can record
	// when its Services went down (Restarting): the run's downtime. Optional.
	OnRestart func()

	mu       sync.Mutex
	state    maitrev1.UpdateStatus_State
	message  string
	progress float64
	target   string
}

// New builds a Manager. A nil Runner means the real one.
func New(run Runner, log *slog.Logger) *Manager {
	if run == nil {
		run = ExecRunner{}
	}
	if log == nil {
		log = slog.Default()
	}
	return &Manager{run: run, log: log, RegistriesDir: "/etc/containers/registries.conf.d", state: maitrev1.UpdateStatus_STATE_IDLE}
}

// Status reports bootc's view plus any update in flight.
func (m *Manager) Status(ctx context.Context) (*maitrev1.UpdateStatus, error) {
	out, err := m.run.Run(ctx, "bootc", "status", "--format", "json")
	st := &maitrev1.UpdateStatus{Supported: true}
	if err != nil {
		return nil, fmt.Errorf("bootc status: %w", err)
	}
	if err := ParseStatus(strings.NewReader(out), st); err != nil {
		return nil, err
	}
	m.mu.Lock()
	st.State, st.Message, st.Progress, st.Target = m.state, m.message, m.progress, m.target
	m.mu.Unlock()
	if b, err := os.ReadFile(RollbackMarker); err == nil {
		st.LastRollback = strings.TrimSpace(string(b))
	}
	return st, nil
}

// RollbackMarker is written by greenboot's red script (image/greenboot)
// when a boot failed its health checks and the previous image came back.
const RollbackMarker = "/var/lib/maitre/last-rollback"

// Busy reports whether an update is running.
func (m *Manager) Busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == maitrev1.UpdateStatus_STATE_UPDATING || m.state == maitrev1.UpdateStatus_STATE_REBOOTING
}

// ErrBusy is returned when an update is already running.
var ErrBusy = errors.New("an update is already in progress")

// Start stages image in the background. When reboot is set the Node reboots
// once staging succeeds. insecure marks the image's registry host as plain
// HTTP / untrusted TLS before pulling.
func (m *Manager) Start(image string, reboot, insecure bool, requestedBy string) error {
	image = strings.TrimSpace(image)
	if image == "" {
		return errors.New("image reference is empty")
	}
	m.mu.Lock()
	if m.state == maitrev1.UpdateStatus_STATE_UPDATING || m.state == maitrev1.UpdateStatus_STATE_REBOOTING {
		m.mu.Unlock()
		return ErrBusy
	}
	m.state, m.message, m.progress, m.target = maitrev1.UpdateStatus_STATE_UPDATING, "starting", 0, image
	m.mu.Unlock()
	if m.OnStart != nil {
		m.OnStart(image, requestedBy)
	}
	go m.stage(image, reboot, insecure)
	return nil
}

// fail ends an update before its reboot.
func (m *Manager) fail(msg string, progress float64) {
	m.set(maitrev1.UpdateStatus_STATE_FAILED, msg, progress)
	if m.OnEnd != nil {
		m.OnEnd(maitrev1.UpdateRun_OUTCOME_FAILED, msg)
	}
}

func (m *Manager) set(state maitrev1.UpdateStatus_State, msg string, progress float64) {
	m.mu.Lock()
	m.state, m.message, m.progress = state, msg, progress
	m.mu.Unlock()
}

func (m *Manager) stage(image string, reboot, insecure bool) {
	ctx := context.Background()
	if insecure {
		if err := m.allowInsecure(image); err != nil {
			m.fail(err.Error(), 0)
			return
		}
	} else {
		_ = os.Remove(filepath.Join(m.RegistriesDir, InsecureDropIn))
	}
	if !refRE.MatchString(image) {
		m.fail(fmt.Sprintf("%q is not an image reference", image), 0)
		return
	}
	same := false
	if out, err := m.run.Run(ctx, "bootc", "status", "--format", "json"); err == nil {
		cur := &maitrev1.UpdateStatus{}
		if ParseStatus(strings.NewReader(out), cur) == nil && cur.GetBooted().GetImage() == image {
			same = true
		}
	}
	m.log.Info("update: staging", "image", image, "reboot", reboot, "same_reference", same)
	var staging stagingProgress
	onProgress := func(p Progress) {
		frac := staging.next(p)
		msg := p.Description
		if msg == "" {
			msg = p.Task
		}
		if p.BytesTotal > 0 {
			msg = fmt.Sprintf("%s (%s of %s)", msg, humanBytes(p.Bytes), humanBytes(p.BytesTotal))
		}
		m.set(maitrev1.UpdateStatus_STATE_UPDATING, msg, frac)
	}
	// Decision 324: the room held for exactly this is handed back now,
	// since bootc stages into ostree's repository under /sysroot and root
	// is sysroot. Made again once the update has been applied, on the
	// next boot.
	DropReserve(m.log)
	var err error
	if same {
		err = m.run.Upgrade(ctx, onProgress)
	} else {
		err = m.run.Switch(ctx, image, onProgress)
	}
	if err != nil {
		m.log.Error("update failed", "image", image, "err", err)
		m.fail(err.Error(), 0)
		return
	}
	if !reboot {
		m.log.Info("update: staged, reboot pending", "image", image)
		m.set(maitrev1.UpdateStatus_STATE_IDLE, "staged; reboot to apply", 1)
		if m.OnEnd != nil {
			m.OnEnd(maitrev1.UpdateRun_OUTCOME_STAGED, "staged; applies at the next restart")
		}
		return
	}
	m.set(maitrev1.UpdateStatus_STATE_REBOOTING, "staged; rebooting", 1)
	if m.OnRestart != nil {
		m.OnRestart()
	}
	if err := m.Reboot(ctx); err != nil {
		m.fail("staged, but reboot failed: "+err.Error(), 1)
	}
}

// Rollback queues the previous image for the next boot.
func (m *Manager) Rollback(ctx context.Context, reboot bool) error {
	if m.Busy() {
		return ErrBusy
	}
	if _, err := m.run.Run(ctx, "bootc", "rollback"); err != nil {
		return fmt.Errorf("bootc rollback: %w", err)
	}
	m.set(maitrev1.UpdateStatus_STATE_IDLE, "rollback queued; reboot to apply", 0)
	if reboot {
		m.set(maitrev1.UpdateStatus_STATE_REBOOTING, "rollback queued; rebooting", 0)
		return m.Reboot(ctx)
	}
	return nil
}

// Reboot restarts the Node.
func (m *Manager) Reboot(ctx context.Context) error {
	m.log.Info("rebooting")
	if _, err := m.run.Run(ctx, "systemctl", "reboot"); err != nil {
		return fmt.Errorf("reboot: %w", err)
	}
	return nil
}

// allowInsecure writes a containers-registries.conf drop-in marking the
// image's registry host as insecure, so bootc (via skopeo) accepts plain
// HTTP from a local Depot.
func (m *Manager) allowInsecure(image string) error {
	host := RegistryHost(image)
	if host == "" {
		return fmt.Errorf("cannot find a registry host in %q", image)
	}
	if !LANHost(host) {
		return fmt.Errorf("refusing to mark %s insecure: only IP addresses, localhost and .local names may skip TLS", host)
	}
	if err := os.MkdirAll(m.RegistriesDir, 0o755); err != nil {
		return err
	}
	body := fmt.Sprintf("# Written by maitre: Depot %s speaks plain HTTP on the LAN. Replaced on every update.\n[[registry]]\nlocation = %q\ninsecure = true\n", host, host)
	return os.WriteFile(filepath.Join(m.RegistriesDir, InsecureDropIn), []byte(body), 0o644)
}

// InsecureDropIn is the single registries.conf.d file an insecure Depot
// occupies, so there is never more than one such host and a secure update
// removes it.
const InsecureDropIn = "maitre-depot.conf"

// PlainHTTP reports whether an update to image must let its registry
// speak plain HTTP: the registry is a LAN host, as a Depot on the LAN is
// (decision 291). The Console applies the same rule to the image it offers;
// the staged rollout, which re-pulls the booted reference, applies it here,
// since staging a secure reference removes the drop-in and the next pull
// from the Depot would ask it for TLS it does not speak.
func PlainHTTP(image string) bool { return LANHost(RegistryHost(image)) }

// LANHost reports whether host (host or host:port) is an IP literal,
// localhost, or a .local name: the only registries allowed without TLS.
func LANHost(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" || strings.HasSuffix(h, ".local") {
		return true
	}
	return net.ParseIP(h) != nil
}

// refRE is a conservative image reference: registry, path, tag and/or digest.
var refRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?(@sha256:[a-f0-9]{64})?$`)

// ValidRef reports whether s looks like an image reference and cannot be
// mistaken for a command-line option or a template fragment.
func ValidRef(s string) bool { return refRE.MatchString(s) }

// RegistryHost returns the registry part of an image reference, or "" when
// the first path component is not a host (plain docker.io short names).
func RegistryHost(image string) string {
	image = strings.TrimPrefix(image, "docker://")
	first, _, ok := strings.Cut(image, "/")
	if !ok {
		return ""
	}
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		return first
	}
	return ""
}

// bootcStatus mirrors the parts of `bootc status --format json` we read.
type bootcStatus struct {
	Status struct {
		Booted         *bootcDeployment `json:"booted"`
		Staged         *bootcDeployment `json:"staged"`
		Rollback       *bootcDeployment `json:"rollback"`
		RollbackQueued bool             `json:"rollbackQueued"`
	} `json:"status"`
}

type bootcDeployment struct {
	Image *struct {
		Image struct {
			Image string `json:"image"`
		} `json:"image"`
		Version     string `json:"version"`
		Timestamp   string `json:"timestamp"`
		ImageDigest string `json:"imageDigest"`
	} `json:"image"`
}

func (d *bootcDeployment) proto() *maitrev1.ImageDeployment {
	if d == nil || d.Image == nil {
		return nil
	}
	return &maitrev1.ImageDeployment{
		Image:     d.Image.Image.Image,
		Digest:    d.Image.ImageDigest,
		Version:   d.Image.Version,
		Timestamp: d.Image.Timestamp,
	}
}

// ParseStatus fills the deployment fields of st from bootc status JSON.
func ParseStatus(r io.Reader, st *maitrev1.UpdateStatus) error {
	var bs bootcStatus
	if err := json.NewDecoder(r).Decode(&bs); err != nil {
		return fmt.Errorf("bootc status: %w", err)
	}
	st.Booted = bs.Status.Booted.proto()
	st.Staged = bs.Status.Staged.proto()
	st.Rollback = bs.Status.Rollback.proto()
	st.RollbackQueued = bs.Status.RollbackQueued
	return nil
}

// ExecRunner runs the real commands.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Switch implements Runner: `bootc switch --progress-fd 3 <image>` with the
// progress pipe passed as fd 3.
func (ExecRunner) Switch(ctx context.Context, image string, progress func(Progress)) error {
	return bootcWithProgress(ctx, progress, "switch", "--quiet", "--progress-fd", "3", "--", image)
}

// Upgrade implements Runner: `bootc upgrade --progress-fd 3`.
func (ExecRunner) Upgrade(ctx context.Context, progress func(Progress)) error {
	return bootcWithProgress(ctx, progress, "upgrade", "--quiet", "--progress-fd", "3")
}

func bootcWithProgress(ctx context.Context, progress func(Progress), args ...string) error {
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "bootc", args...)
	cmd.ExtraFiles = []*os.File{pw}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.Stdout = &stderr
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return err
	}
	pw.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ReadProgress(pr, progress)
	}()
	werr := cmd.Wait()
	pr.Close()
	<-done
	if werr != nil {
		return fmt.Errorf("bootc %s: %w: %s", strings.Join(args, " "), werr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// ReadProgress decodes newline-delimited JSON progress events until EOF.
func ReadProgress(r io.Reader, fn func(Progress)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var p Progress
		if json.Unmarshal(sc.Bytes(), &p) == nil && fn != nil {
			fn(p)
		}
	}
}

func humanBytes(n uint64) string {
	const unit = 1024
	switch {
	case n >= unit*unit*unit:
		return fmt.Sprintf("%.1f GiB", float64(n)/(unit*unit*unit))
	case n >= unit*unit:
		return fmt.Sprintf("%.0f MiB", float64(n)/(unit*unit))
	default:
		return fmt.Sprintf("%.0f KiB", float64(n)/unit)
	}
}

// RunningServicesFile lists the Maître Services active before an update;
// greenboot's check expects each of them back.
const RunningServicesFile = "/var/lib/maitre/running-services"

func writeRunningServices() {
	out, err := exec.Command("systemctl", "list-units", "--type=service", "--state=active", "--no-legend", "--plain").Output()
	if err != nil {
		return
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if b, err := os.ReadFile("/etc/containers/systemd/" + strings.TrimSuffix(f[0], ".service") + ".container"); err == nil && strings.Contains(string(b), "dev.maitre.service=") {
			names = append(names, f[0])
		}
	}
	_ = os.WriteFile(RunningServicesFile, []byte(strings.Join(names, "\n")+"\n"), 0o644)
}
