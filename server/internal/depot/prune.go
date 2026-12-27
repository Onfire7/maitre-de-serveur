package depot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A Depot image layout keeps every manifest a tag ever pointed at: when
// `podman push` moves a tag, the old manifest stays in index.json without a
// tag, and its blobs stay with it (issue 93). Prune drops those.
//
// An untagged manifest goes only once it has been seen untagged for MinAge,
// so a Node that resolved the tag just before a publish moved it can finish
// pulling. When it was first seen untagged is kept beside the layout in
// untaggedFile, because the layout itself does not record when a tag moved.
// A blob goes once no remaining manifest uses it and it is older than
// MinAge, so a push writing into the layout outside Publish's lock keeps its
// fresh blobs.

const untaggedFile = ".maitre-untagged.json"

const refName = "org.opencontainers.image.ref.name"

// PruneOptions says what Prune may remove.
type PruneOptions struct {
	// MinAge is how long a manifest must have been untagged, and a blob
	// unused, before it goes. Zero removes them at once.
	MinAge time.Duration
	// DryRun reports what would go and changes nothing, not even the
	// record of when manifests were first seen untagged.
	DryRun bool
	// Now is the time to measure ages from; zero means time.Now().
	Now time.Time
}

// PruneResult counts what Prune removed, or would remove in a dry run.
type PruneResult struct {
	Manifests int   // untagged manifests dropped from index.json
	Blobs     int   // blob files deleted
	Bytes     int64 // their total size
	Waiting   int   // untagged manifests kept until they are MinAge untagged
}

// Prune removes untagged manifests and unused blobs from every image layout
// in the Depot. It holds each layout's lock, which Publish also takes, so it
// never deletes a blob a publish is about to reference.
func Prune(l Layout, o PruneOptions) (PruneResult, error) {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	var total PruneResult
	entries, err := os.ReadDir(l.Images())
	if errors.Is(err, os.ErrNotExist) {
		return total, nil
	}
	if err != nil {
		return total, err
	}
	for _, e := range entries {
		if !e.IsDir() || !nameRE.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(l.Images(), e.Name())
		if _, err := os.Stat(filepath.Join(dir, "index.json")); err != nil {
			continue
		}
		unlock, err := lockLayout(dir)
		if err != nil {
			return total, err
		}
		r, err := pruneLayout(dir, o)
		unlock()
		if err != nil {
			return total, fmt.Errorf("%s: %w", e.Name(), err)
		}
		total.Manifests += r.Manifests
		total.Blobs += r.Blobs
		total.Bytes += r.Bytes
		total.Waiting += r.Waiting
	}
	return total, nil
}

func pruneLayout(dir string, o PruneOptions) (PruneResult, error) {
	var res PruneResult
	indexPath := filepath.Join(dir, "index.json")
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		return res, err
	}
	// Keep every field of index.json and of each entry as podman wrote it;
	// only the list of entries changes.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return res, fmt.Errorf("index.json: %w", err)
	}
	var entries []json.RawMessage
	if m, ok := top["manifests"]; ok {
		if err := json.Unmarshal(m, &entries); err != nil {
			return res, fmt.Errorf("index.json manifests: %w", err)
		}
	}

	since := map[string]int64{}
	if b, err := os.ReadFile(filepath.Join(dir, untaggedFile)); err == nil {
		_ = json.Unmarshal(b, &since)
	}
	seen := map[string]int64{}
	var kept []json.RawMessage
	var roots []string
	for _, e := range entries {
		var d ociDescriptor
		if err := json.Unmarshal(e, &d); err != nil {
			return res, fmt.Errorf("index.json entry: %w", err)
		}
		if d.Annotations[refName] == "" {
			first, ok := since[d.Digest]
			if !ok {
				first = o.Now.Unix()
			}
			if o.Now.Sub(time.Unix(first, 0)) >= o.MinAge {
				res.Manifests++
				continue
			}
			seen[d.Digest] = first
			res.Waiting++
		}
		kept = append(kept, e)
		roots = append(roots, d.Digest)
	}

	used, err := reachable(dir, roots)
	if err != nil {
		return res, err
	}
	blobDir := filepath.Join(dir, "blobs", "sha256")
	files, err := os.ReadDir(blobDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	var doomed []string
	for _, f := range files {
		if f.IsDir() || used["sha256:"+f.Name()] {
			continue
		}
		info, err := f.Info()
		if err != nil || o.Now.Sub(info.ModTime()) < o.MinAge {
			continue
		}
		res.Blobs++
		res.Bytes += info.Size()
		doomed = append(doomed, filepath.Join(blobDir, f.Name()))
	}
	if o.DryRun {
		return res, nil
	}

	// index.json first, so a reader never finds a manifest whose blobs
	// are gone; then the blobs.
	if res.Manifests > 0 {
		if kept == nil {
			kept = []json.RawMessage{}
		}
		m, err := json.Marshal(kept)
		if err != nil {
			return res, err
		}
		top["manifests"] = m
		out, err := json.Marshal(top)
		if err != nil {
			return res, err
		}
		if err := writeAtomic(indexPath, out); err != nil {
			return res, err
		}
	}
	for _, p := range doomed {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, err
		}
	}
	b, err := json.Marshal(seen)
	if err != nil {
		return res, err
	}
	return res, writeAtomic(filepath.Join(dir, untaggedFile), b)
}

// reachable returns every blob digest the given manifests use: each
// manifest itself, its config and layers, and for an image index the
// manifests it lists, recursively. A manifest that is not there has no
// children. One that is there but cannot be read or parsed is an error:
// carrying on would count its config and layers as unused and delete them.
func reachable(dir string, roots []string) (map[string]bool, error) {
	used := map[string]bool{}
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		if used[d] || !digestRE.MatchString(d) {
			continue
		}
		used[d] = true
		b, err := os.ReadFile(filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(d, "sha256:")))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("manifest %s: %w", d, err)
		}
		var m struct {
			Config    *ociDescriptor  `json:"config"`
			Layers    []ociDescriptor `json:"layers"`
			Manifests []ociDescriptor `json:"manifests"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", d, err)
		}
		if m.Config != nil {
			used[m.Config.Digest] = true
		}
		for _, x := range m.Layers {
			used[x.Digest] = true
		}
		for _, x := range m.Manifests {
			queue = append(queue, x.Digest)
		}
	}
	return used, nil
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// FormatBytes is a short human size for prune's report.
func FormatBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f := float64(n)
	i := 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
