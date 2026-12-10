package files

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Onfire7/maitre-de-serveur/server/internal/layout"
	"github.com/Onfire7/maitre-de-serveur/server/internal/owner"
)

// Decision 333: a file job acts as the Space's owner (189) and fails where
// a file in a shared folder is not the owner's: a container running as
// root made it, or an old system left it on a Drive. The Space's shared
// files are meant to be the owner's (173), so the Node gives them the
// owner, as root and without following links, and runs the job once
// more. A Service's own folders (.Services) keep their container's
// owners (182) and are left alone.

// restorer makes a job's restore: the folder at, which the job writes in,
// gets the owner itself, and the trees it reads or removes get it
// throughout; all under base, with the owner id of the Space the files
// are in, or the one a Drive's own files are joining. Nil when there is
// no owner to give or nothing but a Service's own folders (.Services at
// a Space's top, or under a Space's folder on a Drive).
// The owner given shows as the job's owning step (decision 331), paced by
// md, the storage the files are on; the run that follows plans its own.
func (m *Manager) restorer(md media, id uint32, base, at string, trees ...string) func(j *job) error {
	if id == 0 {
		return nil
	}
	own := func(p string) bool {
		r, err := filepath.Rel(base, p)
		if err != nil || strings.HasPrefix(r, "..") {
			return false
		}
		return !slices.Contains(strings.Split(r, "/"), layout.ServicesDir)
	}
	var kept []string
	for _, t := range trees {
		if own(t) {
			kept = append(kept, t)
		}
	}
	if at != "" && !own(at) {
		at = ""
	}
	if len(kept) == 0 && at == "" {
		return nil
	}
	return func(j *job) error {
		j.planPhases(md, phaseOwning)
		j.begin(phaseOwning)
		var first error
		if at != "" {
			first = owner.Apply(at, id)
		}
		var done uint64
		for _, t := range kept {
			err := owner.TreeProgress(t, id, func(n int) {
				j.note("Giving the Space's owner", 0, done+uint64(n), false)
				j.advance(phaseOwning, done+uint64(n), 0)
			})
			if err != nil && first == nil {
				first = err
			}
			j.mu.Lock()
			if p := j.phases.find(phaseOwning); p != nil {
				done = p.FilesDone
			}
			j.mu.Unlock()
		}
		j.finish(phaseOwning)
		j.note("", 0, 0, true)
		return first
	}
}

// permError marks an error from a helper or a peer as a refusal of the
// Space's owner, so a job tries again with the owner given.
type permError struct{ err error }

func (e *permError) Error() string        { return e.err.Error() }
func (e *permError) Unwrap() error        { return e.err }
func (e *permError) Is(target error) bool { return target == fs.ErrPermission }

// tail keeps the last of what a helper wrote to stderr, for its error.
type tail struct{ buf []byte }

const tailMax = 4096

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailMax {
		t.buf = t.buf[len(t.buf)-tailMax:]
	}
	return len(p), nil
}

// explain is rsync's exit error with what rsync said: its first lines of
// complaint (not the closing summary that repeats the code), and marked
// a permission error when one was "Permission denied".
func (t *tail) explain(err error) error {
	var said []string
	perm := false
	for _, line := range strings.Split(string(t.buf), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "rsync error:") {
			continue
		}
		if strings.Contains(line, "Permission denied") {
			perm = true
		}
		line = strings.TrimPrefix(line, "rsync: ")
		if i := strings.Index(line, "] "); strings.HasPrefix(line, "[") && i > 0 {
			line = line[i+2:] // "[sender] "
		}
		if len(said) < 3 {
			said = append(said, line)
		}
	}
	out := fmt.Errorf("rsync: %w", err)
	if len(said) > 0 {
		out = fmt.Errorf("rsync: %w: %s", err, strings.Join(said, "; "))
	}
	if perm {
		return &permError{out}
	}
	return out
}
