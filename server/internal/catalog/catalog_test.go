package catalog_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Onfire7/maitre-de-serveur/server/internal/catalog"
)

func TestRepoCatalogLoadsAndRoundTrips(t *testing.T) {
	idx, err := catalog.LoadDir("../../../catalog/entries")
	if err != nil {
		t.Fatal(err)
	}
	// Every folder is an entry; the count grows with each batch.
	dirs, _ := os.ReadDir("../../../catalog/entries")
	if len(idx.Entries) != len(dirs) || len(idx.Entries) < 12 {
		t.Fatalf("got %d entries from %d folders", len(idx.Entries), len(dirs))
	}
	raw, _ := json.Marshal(idx)
	back, err := catalog.ParseIndex(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Decision 327: AdGuard holds no port of the Node. It takes an
	// address of its own on the home network instead, and asks for it
	// under the one key the Console and the agent both know.
	ag := back.Find("adguard-home")
	if ag == nil || !ag.Infrastructure || !ag.Lan || len(ag.HostPorts) != 0 || ag.Web.Port != 3000 {
		t.Fatalf("adguard entry wrong: %+v", ag)
	}
	if len(ag.Settings) != 1 || ag.Settings[0].Key != catalog.LANAddressSetting || ag.Settings[0].Type != "address" {
		t.Fatalf("adguard asks for its address wrongly: %+v", ag.Settings)
	}
	if strings.Contains(ag.Quadlet, "PublishPort") {
		t.Fatalf("adguard still publishes a port of the Node:\n%s", ag.Quadlet)
	}
	if jf := back.Find("jellyfin"); jf == nil || jf.Settings[0].Type != "timezone" || jf.Volumes[2].Size != "large" {
		t.Fatalf("jellyfin entry wrong: %+v", jf)
	}
	// An entry of several containers: each with its template, the bundle's
	// own volume unit, and the page served by one of them.
	im := back.Find("immich")
	if im == nil || len(im.Components) != 4 || im.Web.Component != "server" || im.Image != "" || im.Quadlet != "" {
		t.Fatalf("immich entry wrong: %+v", im)
	}
	if !strings.Contains(im.Components[0].Quadlet, "{{ .Volumes.library }}") || len(im.Units) != 1 || im.Units[0].Name != "model-cache.volume" {
		t.Fatalf("immich templates or units wrong: %+v", im)
	}
	spec := catalog.SpecFor(im, "photos", nil, "")
	if spec.GetWebComponent() != "server" || len(spec.GetComponents()) != 4 || spec.GetComponents()[0].GetAfter()[1] != "database" || len(spec.GetUnits()) != 1 {
		t.Fatalf("immich spec wrong: %+v", spec)
	}
	// Its database password is made up at install: letters and digits.
	if pw := spec.GetSettings()["DB_PASSWORD"]; len(pw) != 32 || strings.Trim(pw, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789") != "" {
		t.Fatalf("generated password %q", pw)
	}
	if catalog.SpecFor(im, "", nil, "").GetSettings()["DB_PASSWORD"] == spec.GetSettings()["DB_PASSWORD"] {
		t.Fatal("two installs got the same password")
	}
}

func TestComponentsValidate(t *testing.T) {
	pin := "@sha256:" + repeat("a", 64)
	good := func() catalog.Manifest {
		return catalog.Manifest{ID: "xy", Name: "X", Summary: "s", Exposure: "remote",
			Web: &catalog.Web{Port: 80, Component: "app"},
			Components: []catalog.Component{
				{Name: "app", Image: "docker.io/x/app:1" + pin, After: []string{"db"}, Quadlet: "[Container]\nVolume={{ .Volumes.data }}:/d\n"},
				{Name: "db", Image: "docker.io/x/db:1" + pin, Quadlet: "[Container]\n"},
			},
			Volumes: []catalog.Volume{{Name: "data", Path: "/d"}},
		}
	}
	if m := good(); m.Validate() != nil {
		t.Fatal(m.Validate())
	}
	for name, break_ := range map[string]func(*catalog.Manifest){
		"unpinned component":          func(m *catalog.Manifest) { m.Components[1].Image = "docker.io/x/db:latest" },
		"image beside components":     func(m *catalog.Manifest) { m.Image = "docker.io/x/x:1" + pin },
		"after an unknown component":  func(m *catalog.Manifest) { m.Components[0].After = []string{"cache"} },
		"a ring of waits":             func(m *catalog.Manifest) { m.Components[1].After = []string{"app"} },
		"page from no component":      func(m *catalog.Manifest) { m.Web.Component = "" },
		"two of a name":               func(m *catalog.Manifest) { m.Components[1].Name = "app" },
		"no [Container]":              func(m *catalog.Manifest) { m.Components[1].Quadlet = "Image=x\n" },
		"a dash in a volume name":     func(m *catalog.Manifest) { m.Volumes[0].Name = "my-data" },
		"a bad unit name":             func(m *catalog.Manifest) { m.Units = []catalog.Unit{{Name: "cache.pod"}} },
		"network other than internal": func(m *catalog.Manifest) { m.Network = "host" },
		"a generated non-password": func(m *catalog.Manifest) {
			m.Settings = []catalog.Setting{{Key: "PORT", Type: "number", Default: catalog.Generate}}
		},
	} {
		m := good()
		break_(&m)
		if m.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// A folder's templates are its components', and nothing else.
func TestLoadEntryBundle(t *testing.T) {
	pin := "@sha256:" + repeat("a", 64)
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest.yaml", "id: xy\nname: X\nsummary: s\nexposure: private\nnetwork: internal\ncomponents:\n  - name: app\n    image: docker.io/x/app:1"+pin+"\n    egress: true\n  - name: db\n    image: docker.io/x/db:1"+pin+"\n    wait_healthy: true\n")
	write("app.container", "[Container]\nImage={{ .Image }}\n")
	write("db.container", "[Container]\nImage={{ .Image }}\nVolume=data.volume:/var/lib/db\n")
	write("data.volume", "[Volume]\n")
	m, err := catalog.LoadEntry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Components[1].Quadlet == "" || !m.Components[1].WaitHealthy || !m.Components[0].Egress || m.Units[0].Name != "data.volume" {
		t.Fatalf("loaded %+v", m)
	}
	if spec := catalog.SpecFor(m, "", nil, ""); !spec.GetNetworkInternal() || !spec.GetComponents()[0].GetEgress() {
		t.Fatalf("spec %+v", spec)
	}
	// A template no component names is refused.
	write("cache.container", "[Container]\n")
	if _, err := catalog.LoadEntry(dir); err == nil || !strings.Contains(err.Error(), "cache.container") {
		t.Fatalf("stray template: %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	good := catalog.Manifest{ID: "xy", Name: "X", Summary: "s", Image: "docker.io/x/x:1@sha256:" + repeat("a", 64), Exposure: "remote", Quadlet: "[Container]\n"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.Image = "docker.io/x/x:latest"
	if err := bad.Validate(); err == nil {
		t.Fatal("unpinned image accepted")
	}
	bad = good
	bad.Infrastructure = true
	if err := bad.Validate(); err == nil {
		t.Fatal("infrastructure without host ports accepted")
	}
	bad = good
	bad.Volumes = []catalog.Volume{{Name: "data", Path: "/data"}}
	if err := bad.Validate(); err == nil {
		t.Fatal("unused volume accepted")
	}
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

// A user's Catalog shows the entries that load and says why the others
// do not.
func TestLoadDirLenient(t *testing.T) {
	dir := t.TempDir()
	pin := "@sha256:" + repeat("a", 64)
	os.MkdirAll(filepath.Join(dir, "good"), 0o755)
	os.WriteFile(filepath.Join(dir, "good", "manifest.yaml"), []byte("id: good\nname: G\nsummary: s\nexposure: private\nimage: docker.io/x/x:1"+pin+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "good", "good.container"), []byte("[Container]\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "bad"), 0o755)
	os.WriteFile(filepath.Join(dir, "bad", "manifest.yaml"), []byte("id: bad\nname: B\nsummary: s\nexposure: private\nimage: docker.io/x/x:latest\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "bad", "bad.container"), []byte("[Container]\n"), 0o644)
	idx, problems, err := catalog.LoadDirLenient(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Entries) != 1 || idx.Entries[0].ID != "good" || len(problems) != 1 || problems[0].Entry != "bad" || !strings.Contains(problems[0].Error, "digest") {
		t.Fatalf("entries %v problems %v", idx.Entries, problems)
	}
}

// Decision 327: an entry that wants an address of its own on the home
// network holds no port of the Node, gives that address to one container,
// and asks for it under one fixed key.
func TestLanEntriesValidate(t *testing.T) {
	pin := "@sha256:" + repeat("a", 64)
	good := func() catalog.Manifest {
		return catalog.Manifest{ID: "dns", Name: "D", Summary: "s", Exposure: "private",
			Image: "docker.io/x/dns:1" + pin, Quadlet: "[Container]\nImage={{ .Image }}\n",
			Infrastructure: true, Lan: true,
			Settings: []catalog.Setting{{Key: catalog.LANAddressSetting, Label: "Address", Type: "address"}},
		}
	}
	if m := good(); m.Validate() != nil {
		t.Fatal(m.Validate())
	}
	// Infrastructure is satisfied by an address of its own, where before
	// it could only be satisfied by host_ports.
	for name, break_ := range map[string]func(*catalog.Manifest){
		"host ports as well":   func(m *catalog.Manifest) { m.HostPorts = []string{"53/udp"} },
		"no address setting":   func(m *catalog.Manifest) { m.Settings = nil },
		"the setting mistyped": func(m *catalog.Manifest) { m.Settings[0].Type = "text" },
		"the setting misnamed": func(m *catalog.Manifest) { m.Settings[0].Key = "address" },
		"infrastructure alone": func(m *catalog.Manifest) { m.Lan = false; m.Settings = nil },
		"several components": func(m *catalog.Manifest) {
			m.Image, m.Quadlet = "", ""
			m.Components = []catalog.Component{
				{Name: "app", Image: "docker.io/x/app:1" + pin, Quadlet: "[Container]\n"},
				{Name: "db", Image: "docker.io/x/db:1" + pin, Quadlet: "[Container]\n"},
			}
		},
	} {
		m := good()
		break_(&m)
		if m.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// The address reaches the spec, and the network choice with it.
	m := good()
	spec := catalog.SpecFor(&m, "", map[string]string{catalog.LANAddressSetting: "192.168.4.81"}, "")
	if spec.GetNetworkKind() != "lan" || spec.GetLanAddress() != "192.168.4.81" {
		t.Errorf("spec: kind %q address %q", spec.GetNetworkKind(), spec.GetLanAddress())
	}
}

// An entry may say which shell a Terminal runs (ADR 0011): an argv, on the
// entry for one container or on each component; the Service carries it.
func TestShellIsDeclaredAndCarriedToTheService(t *testing.T) {
	pin := "@sha256:" + repeat("a", 64)
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest.yaml", "id: xy\nname: X\nsummary: s\nexposure: private\ncomponents:\n  - name: app\n    image: docker.io/x/app:1"+pin+"\n    shell: [/bin/bash, -l]\n  - name: db\n    image: docker.io/x/db:1"+pin+"\n")
	write("app.container", "[Container]\nImage={{ .Image }}\n")
	write("db.container", "[Container]\nImage={{ .Image }}\n")
	m, err := catalog.LoadEntry(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := catalog.SpecFor(m, "", nil, "")
	if got := spec.GetComponents()[0].GetShell(); strings.Join(got, " ") != "/bin/bash -l" || len(spec.GetComponents()[1].GetShell()) != 0 {
		t.Fatalf("components' shells %v, %v", got, spec.GetComponents()[1].GetShell())
	}

	one := t.TempDir()
	os.WriteFile(filepath.Join(one, "manifest.yaml"), []byte("id: xy\nname: X\nsummary: s\nexposure: private\nimage: docker.io/x/x:1"+pin+"\nshell: [/usr/bin/fish]\n"), 0o644)
	os.WriteFile(filepath.Join(one, "xy.container"), []byte("[Container]\n"), 0o644)
	m, err = catalog.LoadEntry(one)
	if err != nil {
		t.Fatal(err)
	}
	if got := catalog.SpecFor(m, "", nil, "").GetShell(); len(got) != 1 || got[0] != "/usr/bin/fish" {
		t.Fatalf("the entry's shell %v", got)
	}
	// It survives the index the Console bundles.
	raw, _ := json.Marshal(&catalog.Index{Format: 1, Entries: []catalog.Manifest{*m}})
	back, err := catalog.ParseIndex(raw)
	if err != nil || len(back.Entries[0].Shell) != 1 {
		t.Fatalf("round trip: %v %+v", err, back)
	}
}

// A shell is an absolute program and its arguments, declared where it runs.
func TestABadShellIsRefused(t *testing.T) {
	pin := "@sha256:" + repeat("a", 64)
	one := func() catalog.Manifest {
		return catalog.Manifest{ID: "xy", Name: "X", Summary: "s", Image: "docker.io/x/x:1" + pin, Exposure: "remote", Quadlet: "[Container]\n"}
	}
	several := func() catalog.Manifest {
		return catalog.Manifest{ID: "xy", Name: "X", Summary: "s", Exposure: "remote",
			Components: []catalog.Component{{Name: "app", Image: "docker.io/x/app:1" + pin, Quadlet: "[Container]\n"}}}
	}
	for name, m := range map[string]catalog.Manifest{
		"a relative program": func() catalog.Manifest { m := one(); m.Shell = []string{"bash"}; return m }(),
		"an empty program":   func() catalog.Manifest { m := one(); m.Shell = []string{""}; return m }(),
		"on the entry of components": func() catalog.Manifest {
			m := several()
			m.Shell = []string{"/bin/sh"}
			return m
		}(),
		"a component's relative program": func() catalog.Manifest {
			m := several()
			m.Components[0].Shell = []string{"sh", "-l"}
			return m
		}(),
	} {
		if m.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	m := one()
	m.Shell = []string{"/bin/ash", "-l"}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A volume says its data can be made again (decision 335): the kind reaches
// the Service and the index the Console bundles, and anything else is refused.
func TestScratchVolumesAreDeclaredAndCarriedToTheService(t *testing.T) {
	pin := "@sha256:" + repeat("a", 64)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte("id: xy\nname: X\nsummary: s\nexposure: private\nimage: docker.io/x/x:1"+pin+"\nvolumes:\n  - name: data\n    path: /data\n  - name: store\n    path: /nix\n    scratch: cache\n  - name: tmp\n    path: /tmp\n    scratch: temporary\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "xy.container"), []byte("[Container]\nVolume={{ .Volumes.data }}:/data\nVolume={{ .Volumes.store }}:/nix\nVolume={{ .Volumes.tmp }}:/tmp\n"), 0o644)
	m, err := catalog.LoadEntry(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, v := range catalog.SpecFor(m, "", nil, "").GetVolumes() {
		got[v.GetName()] = v.GetScratch()
	}
	if got["data"] != "" || got["store"] != catalog.ScratchCache || got["tmp"] != catalog.ScratchTemporary {
		t.Fatalf("the Service's volumes are %v", got)
	}
	raw, _ := json.Marshal(&catalog.Index{Format: 1, Entries: []catalog.Manifest{*m}})
	back, err := catalog.ParseIndex(raw)
	if err != nil || back.Entries[0].Volumes[1].Scratch != catalog.ScratchCache || back.Entries[0].Volumes[0].Scratch != "" {
		t.Fatalf("round trip: %v %+v", err, back.Entries[0].Volumes)
	}

	entry := func(v catalog.Volume) catalog.Manifest {
		return catalog.Manifest{ID: "xy", Name: "X", Summary: "s", Image: "docker.io/x/x:1" + pin, Exposure: "remote",
			Quadlet: "[Container]\nVolume={{ .Volumes.data }}:/data\n", Volumes: []catalog.Volume{v}}
	}
	good := entry(catalog.Volume{Name: "data", Path: "/data", Scratch: catalog.ScratchTemporary})
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]catalog.Volume{
		"an unknown kind":         {Name: "data", Path: "/data", Scratch: "true"},
		"a shared scratch volume": {Name: "data", Path: "/data", Scratch: catalog.ScratchCache, Shared: true},
	} {
		if bad := entry(v); bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Issue #87: an entry that uses a field older code would misread says so
// with requires:, and code that does not know that format leaves it out.
func TestAnEntryRequiringANewerFormatIsAProblem(t *testing.T) {
	dir := t.TempDir()
	pin := "@sha256:" + repeat("a", 64)
	write := func(id, extra string) {
		os.MkdirAll(filepath.Join(dir, id), 0o755)
		os.WriteFile(filepath.Join(dir, id, "manifest.yaml"), []byte("id: "+id+"\nname: N\nsummary: s\nexposure: private\nimage: docker.io/x/x:1"+pin+"\n"+extra), 0o644)
		os.WriteFile(filepath.Join(dir, id, id+".container"), []byte("[Container]\n"), 0o644)
	}
	write("known", fmt.Sprintf("requires: %d\n", catalog.ManifestFormat))
	write("future", fmt.Sprintf("requires: %d\nsomething_new: [a]\nvolumes: {now: a map}\n", catalog.ManifestFormat+1))
	idx, problems, err := catalog.LoadDirLenient(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Entries) != 1 || idx.Entries[0].ID != "known" || idx.Entries[0].Requires != catalog.ManifestFormat {
		t.Fatalf("entries %v", idx.Entries)
	}
	if len(problems) != 1 || problems[0].Entry != "future" || !strings.Contains(problems[0].Error, "needs a newer Maître Desktop") {
		t.Fatalf("problems %v", problems)
	}
	if _, err := catalog.LoadDir(dir); err == nil || !strings.Contains(err.Error(), "needs a newer Maître Desktop") {
		t.Fatalf("LoadDir: %v", err)
	}
}
