package depot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// fakeLayout writes an OCI layout with two images that share one layer:
// "new" is tagged dev, "old" is the manifest dev pointed at before.
type fakeLayout struct {
	l                        Layout
	dir                      string
	shared, oldOnly, newOnly string // layer digests
	oldManifest, newManifest string
	oldConfig                string
}

func writeBlob(t *testing.T, dir string, b []byte) string {
	t.Helper()
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])
	p := filepath.Join(dir, "blobs", "sha256", h)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + h
}

func manifest(t *testing.T, dir, config string, layers ...string) string {
	t.Helper()
	m := map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": config, "size": 2}}
	var ls []map[string]any
	for _, l := range layers {
		ls = append(ls, map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar", "digest": l, "size": 1})
	}
	m["layers"] = ls
	b, _ := json.Marshal(m)
	return writeBlob(t, dir, b)
}

func newFakeLayout(t *testing.T) *fakeLayout {
	t.Helper()
	f := &fakeLayout{l: Layout{Dir: t.TempDir()}}
	f.dir = filepath.Join(f.l.Images(), "maitre-server")
	f.shared = writeBlob(t, f.dir, []byte("shared layer"))
	f.oldOnly = writeBlob(t, f.dir, []byte("old layer"))
	f.newOnly = writeBlob(t, f.dir, []byte("new layer"))
	f.oldConfig = writeBlob(t, f.dir, []byte(`{"old":1}`))
	newConfig := writeBlob(t, f.dir, []byte(`{"new":1}`))
	f.oldManifest = manifest(t, f.dir, f.oldConfig, f.shared, f.oldOnly)
	f.newManifest = manifest(t, f.dir, newConfig, f.shared, f.newOnly)
	idx := map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
		"manifests": []map[string]any{
			{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": f.oldManifest, "size": 1},
			{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": f.newManifest, "size": 1,
				"annotations": map[string]string{refName: "dev"}},
		}}
	b, _ := json.Marshal(idx)
	if err := os.WriteFile(filepath.Join(f.dir, "index.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// age makes every blob look written that long ago.
func (f *fakeLayout) age(t *testing.T, d time.Duration) {
	t.Helper()
	old := time.Now().Add(-d)
	es, _ := os.ReadDir(filepath.Join(f.dir, "blobs", "sha256"))
	for _, e := range es {
		if err := os.Chtimes(filepath.Join(f.dir, "blobs", "sha256", e.Name()), old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fakeLayout) has(digest string) bool {
	_, err := os.Stat(filepath.Join(f.dir, "blobs", "sha256", digest[len("sha256:"):]))
	return err == nil
}

func (f *fakeLayout) index(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPruneWaitsADayAfterATagMoves(t *testing.T) {
	f := newFakeLayout(t)
	f.age(t, 30*24*time.Hour) // published long ago: only the untagging is recent
	now := time.Now()

	r, err := Prune(f.l, PruneOptions{MinAge: 24 * time.Hour, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if r.Manifests != 0 || r.Blobs != 0 || r.Waiting != 1 {
		t.Fatalf("first sight of an untagged manifest removed something: %+v", r)
	}
	if !f.has(f.oldManifest) || !f.has(f.oldOnly) {
		t.Fatal("the old image's blobs went before it had been untagged a day")
	}

	r, err = Prune(f.l, PruneOptions{MinAge: 24 * time.Hour, Now: now.Add(23 * time.Hour)})
	if err != nil || r.Manifests != 0 || r.Waiting != 1 {
		t.Fatalf("at 23h: %+v %v", r, err)
	}

	r, err = Prune(f.l, PruneOptions{MinAge: 24 * time.Hour, Now: now.Add(25 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Manifests != 1 || r.Blobs != 3 || r.Waiting != 0 {
		t.Fatalf("at 25h want the old manifest, its config and its own layer gone: %+v", r)
	}
	for _, d := range []string{f.oldManifest, f.oldConfig, f.oldOnly} {
		if f.has(d) {
			t.Errorf("%s still there", d)
		}
	}
	for _, d := range []string{f.newManifest, f.shared, f.newOnly} {
		if !f.has(d) {
			t.Errorf("%s, used by the tagged image, was deleted", d)
		}
	}
	idx := f.index(t)
	if idx["schemaVersion"] != float64(2) || idx["mediaType"] != "application/vnd.oci.image.index.v1+json" {
		t.Errorf("index.json lost its other fields: %v", idx)
	}
	ms := idx["manifests"].([]any)
	if len(ms) != 1 || ms[0].(map[string]any)["digest"] != f.newManifest {
		t.Errorf("index.json manifests = %v, want only the tagged one", ms)
	}
	imgs, err := (&Registry{Dir: f.l.Images()}).Images()
	if err != nil || len(imgs["maitre-server"]) != 1 || imgs["maitre-server"][0] != "dev" {
		t.Errorf("registry after prune: %v %v", imgs, err)
	}
}

func TestPruneDryRunChangesNothing(t *testing.T) {
	f := newFakeLayout(t)
	f.age(t, 30*24*time.Hour)
	before, _ := os.ReadFile(filepath.Join(f.dir, "index.json"))
	r, err := Prune(f.l, PruneOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Manifests != 1 || r.Blobs != 3 {
		t.Fatalf("dry run with no minimum age should report the old image: %+v", r)
	}
	after, _ := os.ReadFile(filepath.Join(f.dir, "index.json"))
	if string(before) != string(after) || !f.has(f.oldOnly) {
		t.Fatal("dry run changed the layout")
	}
	if _, err := os.Stat(filepath.Join(f.dir, untaggedFile)); err == nil {
		t.Fatal("dry run recorded first-seen times")
	}
}

func TestPruneKeepsAFreshBlobNothingListsYet(t *testing.T) {
	f := newFakeLayout(t)
	f.age(t, 30*24*time.Hour)
	stray := writeBlob(t, f.dir, []byte("a push outside Publish, mid-write")) // written now
	if _, err := Prune(f.l, PruneOptions{MinAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if !f.has(stray) {
		t.Fatal("a blob written a moment ago was deleted")
	}
	if _, err := Prune(f.l, PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.has(stray) {
		t.Fatal("with no minimum age an unused blob should go")
	}
}

// A tagged manifest that cannot be parsed must stop the prune: treating it
// as using nothing would delete the tagged image's config and layers.
func TestPruneRefusesWhenAKeptManifestCannotBeRead(t *testing.T) {
	f := newFakeLayout(t)
	f.age(t, 30*24*time.Hour)
	p := filepath.Join(f.dir, "blobs", "sha256", f.newManifest[len("sha256:"):])
	if err := os.WriteFile(p, []byte("not a manifest"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(f.dir, "index.json"))

	r, err := Prune(f.l, PruneOptions{MinAge: 0})
	if err == nil {
		t.Fatalf("pruned around a tagged manifest it could not read: %+v", r)
	}
	for _, d := range []string{f.shared, f.newOnly, f.oldManifest, f.oldOnly} {
		if !f.has(d) {
			t.Errorf("%s was deleted by a prune that failed", d)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(f.dir, "index.json")); string(after) != string(before) {
		t.Error("index.json changed in a prune that failed")
	}
}

func TestPruneWaitsForAPublish(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no flock")
	}
	f := newFakeLayout(t)
	unlock, err := lockLayout(f.dir) // as Publish holds it during podman push
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = Prune(f.l, PruneOptions{})
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Prune ran while a publish held the layout")
	case <-time.After(200 * time.Millisecond):
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Prune never ran after the publish let go")
	}
}

func TestPruneWithNoDepot(t *testing.T) {
	r, err := Prune(Layout{Dir: filepath.Join(t.TempDir(), "none")}, PruneOptions{})
	if err != nil || r != (PruneResult{}) {
		t.Fatalf("%+v %v", r, err)
	}
}
