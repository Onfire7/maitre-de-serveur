package services_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/quadlet"
	"github.com/Onfire7/maitre-de-serveur/server/internal/services"
	"github.com/Onfire7/maitre-de-serveur/server/internal/store"
)

// A Service with one volume of each kind (decision 335).
func scratchSpec() *maitrev1.ServiceSpec {
	return &maitrev1.ServiceSpec{
		Name:    "forge",
		Image:   "docker.io/example/forge:1@sha256:" + strings.Repeat("a", 64),
		Quadlet: "[Container]\nImage={{ .Image }}\nVolume={{ .Volumes.home }}:/home:Z\nVolume={{ .Volumes.store }}:/nix:Z\nVolume={{ .Volumes.tmp }}:/tmp:Z\n",
		Volumes: []*maitrev1.ServiceVolume{
			{Name: "home", Path: "/home"},
			{Name: "store", Path: "/nix", Scratch: services.ScratchCache},
			{Name: "tmp", Path: "/tmp", Scratch: services.ScratchTemporary},
		},
	}
}

// newScratchManager is a Node with a default Space and, when scratch is not
// "", a Scratch Space it has a Drive in.
func newScratchManager(t *testing.T, scratch string) (*services.Manager, string) {
	t.Helper()
	st, _ := store.Open(filepath.Join(t.TempDir(), "fleet.db"), "node-a")
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	pools := filepath.Join(dir, "pools")
	for _, space := range []string{"general", "scratch"} {
		if err := os.MkdirAll(filepath.Join(pools, space), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := services.New(services.Config{
		UnitsDir: filepath.Join(dir, "units"), SystemdDir: filepath.Join(dir, "systemd"), PoolsDir: pools,
		DefaultSpace: func(context.Context) string { return "general" },
		ScratchSpace: func(context.Context) string { return scratch },
		HostPortBase: 20000, ValidateUnits: quadlet.Generator() != "",
	}, st, &fakeRunner{state: "active"})
	return m, dir
}

// Scratch volumes with no Space chosen go to the Scratch Space; the rest,
// and everything on a Node with no Scratch Space, to the default Space.
func TestScratchVolumesLandInTheScratchSpace(t *testing.T) {
	ctx := context.Background()
	m, _ := newScratchManager(t, "scratch")
	st, err := m.Install(ctx, scratchSpec())
	if err != nil {
		t.Fatal(err)
	}
	got := st.GetSpec().GetVolumeSpaces()
	if got["home"] != "general" || got["store"] != "scratch" || got["tmp"] != "scratch" {
		t.Fatalf("volume Spaces %v", got)
	}

	// A Space the person chose is kept, scratch or not.
	m, _ = newScratchManager(t, "scratch")
	spec := scratchSpec()
	spec.VolumeSpaces = map[string]string{"store": "general"}
	if st, err = m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if got := st.GetSpec().GetVolumeSpaces(); got["store"] != "general" || got["tmp"] != "scratch" {
		t.Fatalf("with a chosen Space: %v", got)
	}

	// No Scratch Space on this Node: the default Space, and it installs.
	m, _ = newScratchManager(t, "")
	if st, err = m.Install(ctx, scratchSpec()); err != nil {
		t.Fatal(err)
	}
	if got := st.GetSpec().GetVolumeSpaces(); got["home"] != "general" || got["store"] != "general" || got["tmp"] != "general" {
		t.Fatalf("without a Scratch Space: %v", got)
	}

	// A kind this Node does not know is refused, not treated as ordinary.
	m, _ = newScratchManager(t, "scratch")
	spec = scratchSpec()
	spec.Volumes[1].Scratch = "forever"
	if _, err := m.Install(ctx, spec); err == nil || !strings.Contains(err.Error(), "scratch") {
		t.Fatalf("an unknown kind: %v", err)
	}
}

// A temporary volume is emptied before the container starts, every start;
// a cache volume and an ordinary one are not touched.
func TestATemporaryVolumeIsEmptiedAtStart(t *testing.T) {
	ctx := context.Background()
	m, dir := newScratchManager(t, "scratch")
	if _, err := m.Install(ctx, scratchSpec()); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(dir, "units", "forge.container"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "pools", "scratch", ".Services", "forge", "tmp")
	want := `ExecStartPre=-/usr/bin/find "` + tmp + `" -xdev -mindepth 1 -delete`
	if !strings.Contains(string(unit), want) {
		t.Fatalf("unit does not empty the temporary volume with %q:\n%s", want, unit)
	}
	if n := strings.Count(string(unit), "ExecStartPre="); n != 1 {
		t.Fatalf("%d ExecStartPre lines, want one: the cache and the ordinary volume are kept\n%s", n, unit)
	}

	// The command does what the line says: everything inside goes, hidden
	// files and folders too, and the folder itself stays.
	find, err := exec.LookPath("find")
	if err != nil {
		t.Skip("no find on this machine")
	}
	for _, f := range []string{"a", ".hidden", "deep/er/file"} {
		p := filepath.Join(tmp, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command(find, tmp, "-xdev", "-mindepth", "1", "-delete").CombinedOutput(); err != nil {
		t.Fatalf("find: %v %s", err, out)
	}
	left, err := os.ReadDir(tmp)
	if err != nil || len(left) != 0 {
		t.Fatalf("after emptying: %v, %d entries left", err, len(left))
	}
}

// A temporary volume pointed at a folder the person picked is never
// emptied: that folder holds their own files.
func TestAPickedFolderIsNeverEmptied(t *testing.T) {
	ctx := context.Background()
	m, dir := newScratchManager(t, "scratch")
	spec := scratchSpec()
	spec.VolumeSpaces = map[string]string{"tmp": "general"}
	spec.VolumeFolders = map[string]string{"tmp": "Downloads"}
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	unit, _ := os.ReadFile(filepath.Join(dir, "units", "forge.container"))
	if strings.Contains(string(unit), "ExecStartPre=") {
		t.Fatalf("a picked folder is emptied at start:\n%s", unit)
	}
}

// In a Service of several containers one unit empties the temporary
// volumes, once, before every component, and belongs to the Service's
// target so that a restart of the Service runs it again.
func TestSeveralContainersEmptyTemporaryVolumesOnce(t *testing.T) {
	ctx := context.Background()
	m, _, dir := newMultiManager(t, &fakeRunner{state: "active"})
	spec := multiSpec()
	spec.Volumes[0].Scratch = services.ScratchTemporary
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(dir, "systemd", "notes_temporary.service"))
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "pools", "general", ".Services", "notes", "data")
	for _, want := range []string{
		"PartOf=notes.target",
		"Type=oneshot",
		"RemainAfterExit=yes",
		`ExecStart=-/usr/bin/find "` + data + `" -xdev -mindepth 1 -delete`,
		"WantedBy=notes.target",
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the emptying unit misses %q:\n%s", want, unit)
		}
	}
	for _, c := range []string{"notes-app.container", "notes-db.container"} {
		body, _ := os.ReadFile(filepath.Join(dir, "units", c))
		if !strings.Contains(string(body), "After=notes_temporary.service") || !strings.Contains(string(body), "Wants=notes_temporary.service") {
			t.Errorf("%s does not wait for the emptying unit:\n%s", c, body)
		}
		if strings.Contains(string(body), "ExecStartPre=") {
			t.Errorf("%s empties the volume itself, under the other components:\n%s", c, body)
		}
	}
	// Removing the Service takes the unit away with the rest.
	if _, err := m.Control(ctx, &maitrev1.ControlServiceRequest{Name: "notes", Action: maitrev1.ControlServiceRequest_ACTION_REMOVE}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "systemd", "notes_temporary.service")); !os.IsNotExist(err) {
		t.Error("the emptying unit outlives its Service")
	}
	// A Service with no temporary volume has no such unit.
	m, _, dir = newMultiManager(t, &fakeRunner{state: "active"})
	if _, err := m.Install(ctx, multiSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "systemd", "notes_temporary.service")); !os.IsNotExist(err) {
		t.Error("a Service with no temporary volume has an emptying unit")
	}
}

// A move to another Node removes the Service here and deletes only the
// scratch volumes it leaves behind; removal alone keeps them all.
func TestRemoveCanDeleteOnlyScratchVolumes(t *testing.T) {
	ctx := context.Background()
	folder := func(dir, space, volume string) string {
		return filepath.Join(dir, "pools", space, ".Services", "forge", volume)
	}
	install := func() (*services.Manager, string) {
		m, dir := newScratchManager(t, "scratch")
		if _, err := m.Install(ctx, scratchSpec()); err != nil {
			t.Fatal(err)
		}
		for space, volume := range map[string]string{"general": "home", "scratch": "store"} {
			if err := os.WriteFile(filepath.Join(folder(dir, space, volume), "file"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return m, dir
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	m, dir := install()
	if _, err := m.Control(ctx, &maitrev1.ControlServiceRequest{Name: "forge", Action: maitrev1.ControlServiceRequest_ACTION_REMOVE, DeleteScratch: true}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(folder(dir, "general", "home"), "file")) {
		t.Error("the ordinary volume was deleted with the scratch ones")
	}
	if exists(folder(dir, "scratch", "store")) || exists(folder(dir, "scratch", "tmp")) {
		t.Error("a scratch volume was left behind")
	}

	m, dir = install()
	if _, err := m.Control(ctx, &maitrev1.ControlServiceRequest{Name: "forge", Action: maitrev1.ControlServiceRequest_ACTION_REMOVE}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(folder(dir, "scratch", "store"), "file")) || !exists(filepath.Join(folder(dir, "general", "home"), "file")) {
		t.Error("removal that keeps data deleted a volume")
	}
}

// A unit from before decision 339 is written again when the agent starts,
// with no restart, and only once.
func TestRepairUnitsTakesOverVolumeOwners(t *testing.T) {
	ctx := context.Background()
	m, dir := newScratchManager(t, "")
	spec := scratchSpec()
	spec.Quadlet = strings.Replace(spec.Quadlet, ":/home:Z", ":/home:Z,U", 1)
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "units", "forge.container")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(good), "ExecStartPre=/usr/bin/maitre volume-owner -image ") || strings.Contains(string(good), "Z,U") {
		t.Fatalf("unit:\n%s", good)
	}
	old := strings.Replace(string(good), ":/home:Z", ":/home:Z,U", 1)
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	m.RepairUnits(ctx)
	if got, _ := os.ReadFile(path); string(got) != string(good) {
		t.Errorf("not repaired:\n%s", got)
	}
	if err := os.Chtimes(path, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	m.RepairUnits(ctx)
	if fi, _ := os.Stat(path); fi.ModTime().Unix() != 1 {
		t.Error("written again when nothing was wrong")
	}
}
