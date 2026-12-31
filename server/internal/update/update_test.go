package update

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

const sampleStatus = `{"apiVersion":"org.containers.bootc/v1","kind":"BootcHost","metadata":{"name":"host"},
"spec":{"bootOrder":"default","image":{"image":"ghcr.io/onfire7/maitre-server:main","transport":"registry"}},
"status":{"booted":{"image":{"image":{"image":"ghcr.io/onfire7/maitre-server:main","transport":"registry"},"version":"42.20261001.0","timestamp":"2026-10-01T10:00:00Z","imageDigest":"sha256:aaa"},"cachedUpdate":null,"incompatible":false,"pinned":false,"ostree":{"checksum":"c","deploySerial":0,"stateroot":"default"}},
"rollback":{"image":{"image":{"image":"ghcr.io/onfire7/maitre-server:main","transport":"registry"},"version":"42.20260901.0","timestamp":"2026-09-01T10:00:00Z","imageDigest":"sha256:bbb"}},
"staged":null,"rollbackQueued":false,"type":"bootcHost"}}`

func TestParseStatus(t *testing.T) {
	st := &maitrev1.UpdateStatus{}
	if err := ParseStatus(strings.NewReader(sampleStatus), st); err != nil {
		t.Fatal(err)
	}
	if st.GetBooted().GetImage() != "ghcr.io/onfire7/maitre-server:main" || st.GetBooted().GetDigest() != "sha256:aaa" || st.GetBooted().GetVersion() != "42.20261001.0" {
		t.Errorf("booted = %v", st.GetBooted())
	}
	if st.GetStaged() != nil {
		t.Errorf("staged should be nil")
	}
	if st.GetRollback().GetDigest() != "sha256:bbb" {
		t.Errorf("rollback = %v", st.GetRollback())
	}
}

func TestRegistryHost(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io/onfire7/maitre-server:main":          "ghcr.io",
		"docker://192.168.1.5:8080/maitre-server:dev": "192.168.1.5:8080",
		"maitre-depot.local:8080/maitre-server:dev":   "maitre-depot.local:8080",
		"localhost/maitre-server:dev":                 "localhost",
		"library/fedora:42":                           "",
		"fedora":                                      "",
	} {
		if got := RegistryHost(in); got != want {
			t.Errorf("RegistryHost(%q) = %q, want %q", in, got, want)
		}
	}
}

type fakeRunner struct {
	calls    []string
	switched string
	upgraded bool
	fail     bool
}

func (f *fakeRunner) Upgrade(_ context.Context, progress func(Progress)) error {
	f.upgraded = true
	progress(Progress{Type: "ProgressBytes", Task: "pulling", Description: "Pulling", Bytes: 50, BytesTotal: 100})
	if f.fail {
		return errors.New("boom")
	}
	return nil
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name == "bootc" && args[0] == "status" {
		return sampleStatus, nil
	}
	return "", nil
}

func (f *fakeRunner) Switch(_ context.Context, image string, progress func(Progress)) error {
	f.switched = image
	progress(Progress{Type: "ProgressBytes", Task: "pulling", Description: "Pulling", Bytes: 50, BytesTotal: 100})
	if f.fail {
		return errors.New("boom")
	}
	return nil
}

func wait(t *testing.T, m *Manager, want maitrev1.UpdateStatus_State) *maitrev1.UpdateStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, err := m.Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if st.GetState() == want {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state never became %v", want)
	return nil
}

func TestStartStagesAndReboots(t *testing.T) {
	f := &fakeRunner{}
	m := New(f, nil)
	m.RegistriesDir = t.TempDir()
	if err := m.Start("192.168.1.5:8080/maitre-server:dev", true, true, "test-device"); err != nil {
		t.Fatal(err)
	}
	st := wait(t, m, maitrev1.UpdateStatus_STATE_REBOOTING)
	if f.switched != "192.168.1.5:8080/maitre-server:dev" || st.GetTarget() != f.switched {
		t.Errorf("switched %q target %q", f.switched, st.GetTarget())
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "systemctl reboot") {
		t.Errorf("no reboot: %v", f.calls)
	}
	b, err := os.ReadFile(filepath.Join(m.RegistriesDir, InsecureDropIn))
	if err != nil || !strings.Contains(string(b), `location = "192.168.1.5:8080"`) || !strings.Contains(string(b), "insecure = true") {
		t.Errorf("registries drop-in: %v %s", err, b)
	}
	if err := m.Start("x/y:z", false, false, "test-device"); !errors.Is(err, ErrBusy) {
		t.Errorf("second start: %v", err)
	}
}

func TestStartWithoutReboot(t *testing.T) {
	f := &fakeRunner{}
	m := New(f, nil)
	if err := m.Start("ghcr.io/onfire7/maitre-server:main", false, false, "test-device"); err != nil {
		t.Fatal(err)
	}
	st := wait(t, m, maitrev1.UpdateStatus_STATE_IDLE)
	if !strings.Contains(st.GetMessage(), "staged") || st.GetProgress() != 1 {
		t.Errorf("status = %v", st)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "reboot") {
			t.Errorf("rebooted without being asked: %v", f.calls)
		}
	}
}

func TestStartFailure(t *testing.T) {
	f := &fakeRunner{fail: true}
	m := New(f, nil)
	if err := m.Start("ghcr.io/onfire7/maitre-server:main", true, false, "test-device"); err != nil {
		t.Fatal(err)
	}
	st := wait(t, m, maitrev1.UpdateStatus_STATE_FAILED)
	if !strings.Contains(st.GetMessage(), "boom") {
		t.Errorf("message = %q", st.GetMessage())
	}
	// A failed update does not block the next one.
	if err := m.Start("ghcr.io/onfire7/maitre-server:main", false, false, "test-device"); err != nil {
		t.Fatal(err)
	}
}

func TestRollback(t *testing.T) {
	f := &fakeRunner{}
	m := New(f, nil)
	if err := m.Rollback(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.calls, "\n")
	if !strings.Contains(joined, "bootc rollback") || !strings.Contains(joined, "systemctl reboot") {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestReadProgress(t *testing.T) {
	var got []Progress
	// Lines as bootc writes them (crates/lib/src/progress_jsonl.rs).
	ReadProgress(strings.NewReader(`{"type":"Start","version":"0.1.0"}
{"type":"ProgressBytes","task":"pulling","description":"Pulling Image: sha256:2b0f","id":"sha256:2b0f","bytesCached":512,"bytes":10,"bytesTotal":40,"stepsCached":1,"steps":0,"stepsTotal":4,"subtasks":[{"subtask":"layer","description":"layer","id":"sha256:9a1c","bytesCached":0,"bytes":10,"bytesTotal":20}]}
not json
{"type":"ProgressSteps","task":"staging","description":"Deploying Image","id":"sha256:2b0f","stepsCached":0,"steps":1,"stepsTotal":3,"subtasks":[{"subtask":"merging","description":"Merging Image","id":"fetching","completed":true}]}
`), func(p Progress) { got = append(got, p) })
	if len(got) != 3 || got[1].Bytes != 10 || got[1].BytesTotal != 40 || got[2].Steps != 1 || got[2].StepsTotal != 3 {
		t.Errorf("got %+v", got)
	}
}

// The staging fraction fills through every bootc task and never drops back.
func TestStagingProgress(t *testing.T) {
	var s stagingProgress
	steps := []struct {
		p    Progress
		want float64
	}{
		{Progress{Type: "Start"}, 0},
		{Progress{Type: "ProgressBytes", Task: "pulling", Bytes: 0, BytesTotal: 100}, 0},
		{Progress{Type: "ProgressBytes", Task: "pulling", Bytes: 50, BytesTotal: 100}, 0.4},
		// A retry counts attempts: the fraction holds.
		{Progress{Type: "ProgressSteps", Task: "pulling", Steps: 1, StepsTotal: 3}, 0.4},
		// The retried pull counts from 0 again: the fraction holds until it passes.
		{Progress{Type: "ProgressBytes", Task: "pulling", Bytes: 10, BytesTotal: 100}, 0.4},
		{Progress{Type: "ProgressBytes", Task: "pulling", Bytes: 100, BytesTotal: 100}, 0.8},
		{Progress{Type: "ProgressSteps", Task: "importing", Steps: 0, StepsTotal: 1}, 0.8},
		{Progress{Type: "ProgressSteps", Task: "importing", Steps: 1, StepsTotal: 1}, 0.9},
		{Progress{Type: "ProgressSteps", Task: "staging", Steps: 0, StepsTotal: 3}, 0.9},
		{Progress{Type: "ProgressSteps", Task: "something-new", Steps: 0, StepsTotal: 5}, 0.9},
		{Progress{Type: "ProgressSteps", Task: "staging", Steps: 3, StepsTotal: 3}, 1},
	}
	for i, c := range steps {
		if got := s.next(c.p); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("step %d (%+v): %v, want %v", i, c.p, got, c.want)
		}
	}
}

func TestInsecureOnlyForLANHosts(t *testing.T) {
	f := &fakeRunner{}
	m := New(f, nil)
	m.RegistriesDir = t.TempDir()
	if err := m.Start("ghcr.io/onfire7/maitre-server:main", false, true, "test-device"); err != nil {
		t.Fatal(err)
	}
	st := wait(t, m, maitrev1.UpdateStatus_STATE_FAILED)
	if !strings.Contains(st.GetMessage(), "refusing") || f.switched != "" {
		t.Errorf("status %v switched %q", st, f.switched)
	}
	for in, want := range map[string]bool{"192.168.4.54:8080": true, "maitre-depot.local:8080": true, "localhost": true, "ghcr.io": false, "evil.example.com:8080": false, "[::1]:8080": true} {
		if got := LANHost(in); got != want {
			t.Errorf("LANHost(%q) = %v", in, got)
		}
	}
	// A secure update removes a previous insecure drop-in.
	os.WriteFile(filepath.Join(m.RegistriesDir, InsecureDropIn), []byte("x"), 0o644)
	if err := m.Start("ghcr.io/onfire7/maitre-server:main", false, false, "test-device"); err != nil {
		t.Fatal(err)
	}
	wait(t, m, maitrev1.UpdateStatus_STATE_IDLE)
	if _, err := os.Stat(filepath.Join(m.RegistriesDir, InsecureDropIn)); err == nil {
		t.Error("insecure drop-in survived a secure update")
	}
	if err := m.Start("--retain", false, false, "test-device"); err != nil {
		t.Fatal(err)
	}
	if st := wait(t, m, maitrev1.UpdateStatus_STATE_FAILED); !strings.Contains(st.GetMessage(), "not an image reference") {
		t.Errorf("option-looking ref accepted: %v", st)
	}
}

func TestSameReferenceUpgrades(t *testing.T) {
	f := &fakeRunner{}
	m := New(f, nil)
	// sampleStatus boots ghcr.io/onfire7/maitre-server:main.
	if err := m.Start("ghcr.io/onfire7/maitre-server:main", false, false, "test-device"); err != nil {
		t.Fatal(err)
	}
	wait(t, m, maitrev1.UpdateStatus_STATE_IDLE)
	if !f.upgraded || f.switched != "" {
		t.Errorf("same reference: upgraded=%v switched=%q", f.upgraded, f.switched)
	}
	f2 := &fakeRunner{}
	m2 := New(f2, nil)
	if err := m2.Start("ghcr.io/onfire7/maitre-server:other", false, false, "test-device"); err != nil {
		t.Fatal(err)
	}
	wait(t, m2, maitrev1.UpdateStatus_STATE_IDLE)
	if f2.upgraded || f2.switched == "" {
		t.Errorf("other reference: upgraded=%v switched=%q", f2.upgraded, f2.switched)
	}
}

func TestHooks(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   bool
		reboot bool
		want   maitrev1.UpdateRun_Outcome // unspecified: none before the reboot
	}{
		{"reboots", false, true, maitrev1.UpdateRun_OUTCOME_UNSPECIFIED},
		{"staged", false, false, maitrev1.UpdateRun_OUTCOME_STAGED},
		{"fails", true, true, maitrev1.UpdateRun_OUTCOME_FAILED},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := New(&fakeRunner{fail: c.fail}, nil)
			var mu sync.Mutex
			var started, startedBy string
			var ended maitrev1.UpdateRun_Outcome
			m.OnStart = func(image, by string) { mu.Lock(); started, startedBy = image, by; mu.Unlock() }
			m.OnEnd = func(o maitrev1.UpdateRun_Outcome, _ string) { mu.Lock(); ended = o; mu.Unlock() }
			if err := m.Start("ghcr.io/onfire7/maitre-server:main", c.reboot, false, "test-device"); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			if started != "ghcr.io/onfire7/maitre-server:main" {
				t.Errorf("OnStart not called before Start returned: %q", started)
			}
			// The caller reaches the record through OnStart, which is the
			// only place that knows it.
			if startedBy != "test-device" {
				t.Errorf("OnStart lost who asked: %q", startedBy)
			}
			mu.Unlock()
			state := map[maitrev1.UpdateRun_Outcome]maitrev1.UpdateStatus_State{
				maitrev1.UpdateRun_OUTCOME_UNSPECIFIED: maitrev1.UpdateStatus_STATE_REBOOTING,
				maitrev1.UpdateRun_OUTCOME_STAGED:      maitrev1.UpdateStatus_STATE_IDLE,
				maitrev1.UpdateRun_OUTCOME_FAILED:      maitrev1.UpdateStatus_STATE_FAILED,
			}[c.want]
			wait(t, m, state)
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if ended != c.want {
				t.Errorf("ended %v, want %v", ended, c.want)
			}
		})
	}
}

// The staged rollout re-pulls the booted reference; one from a Depot on
// the LAN needs plain HTTP allowed again (decision 291).
func TestPlainHTTPFollowsTheRegistryHost(t *testing.T) {
	for in, want := range map[string]bool{
		"192.168.4.54:8080/maitre-server:dev":          true,
		"depot.local:8080/maitre-server:dev":           true,
		"localhost:5000/maitre-server:dev":             true,
		"ghcr.io/onfire7/maitre-server:dev":            false,
		"docker.io/library/postgres:15":                false,
		"postgres:15":                                  false,
		"docker://192.168.4.54:8080/maitre-server:dev": true,
	} {
		if got := PlainHTTP(in); got != want {
			t.Errorf("PlainHTTP(%q) = %v, want %v", in, got, want)
		}
	}
}

// The Node says when it begins restarting, before the reboot, so the run
// has a downtime as well as a total; an update staged without a restart,
// or one that fails, never says it.
func TestOnRestartComesJustBeforeTheReboot(t *testing.T) {
	for _, c := range []struct {
		name          string
		fail, reboot  bool
		wantRestarted bool
	}{
		{"reboots", false, true, true},
		{"staged", false, false, false},
		{"fails", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeRunner{fail: c.fail}
			m := New(f, nil)
			restarted := make(chan []string, 1)
			// Called on the update's own goroutine, as Run is, so the
			// calls so far can be read here.
			m.OnRestart = func() { restarted <- slices.Clone(f.calls) }
			ended := make(chan struct{}, 1)
			m.OnEnd = func(maitrev1.UpdateRun_Outcome, string) { ended <- struct{}{} }
			if err := m.Start("ghcr.io/onfire7/maitre-server:main", c.reboot, false, "test-device"); err != nil {
				t.Fatal(err)
			}
			select {
			case calls := <-restarted:
				if !c.wantRestarted {
					t.Fatal("said it was restarting")
				}
				if strings.Contains(strings.Join(calls, "\n"), "systemctl reboot") {
					t.Errorf("said so only after the reboot: %v", calls)
				}
			case <-ended:
				if c.wantRestarted {
					t.Fatal("ended without restarting")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("neither restarted nor ended")
			}
		})
	}
}
