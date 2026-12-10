package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/Onfire7/maitre-de-serveur/server/internal/owner"
)

// chunk is how much of each copy the check reads at a time.
const chunk = 4 << 20

// verifyEach, when set by a test, runs before each piece the check reads.
var verifyEach func()

// recopyLimit is how many files the check copies again before it gives up:
// more than a few files differing says the Drive or its cable is failing.
const recopyLimit = 8

// mismatch is a file whose copy is not the original.
type mismatch struct {
	rel, why string
}

func (e *mismatch) Error() string { return fmt.Sprintf("the copy of %s %s", e.rel, e.why) }

// verify checks a copy against its original (decision 331): every file,
// folder and link arrived, files with the same size and the same bytes.
// The copy is flushed and dropped from memory before it is read, so the
// check reads what is on the Drive, not what was just written. A file that
// differs is copied once more and checked again; a second difference fails
// the move, keeping the original. It runs as as, the owner rsync wrote as,
// in the group of from, the source Space's owner, as rsync read (decision
// 333): a source file just given its owner is 0660 at least, and the
// destination's owner is another user.
func (m *Manager) verify(ctx context.Context, j *job, src, dst string, as, from uint32) error {
	var files, done uint64
	recopied := map[string]bool{}
	progress := func(b uint64) { j.advance(phaseVerifying, files, b) }
	return owner.AsGroup(as, from, func() error {
		check := func(p string, d fs.DirEntry) error {
			rel := relTo(src, p)
			to := dst
			if p != src {
				to = filepath.Join(dst, rel)
			}
			got, err := os.Lstat(to)
			if err != nil {
				return &mismatch{rel, "is missing"}
			}
			want, err := d.Info()
			if err != nil {
				return nil // vanished from the source: nothing to check
			}
			switch {
			case want.IsDir():
				if !got.IsDir() {
					return &mismatch{rel, "is not a folder"}
				}
				return nil
			case want.Mode()&fs.ModeSymlink != 0:
				a, _ := os.Readlink(p)
				b, err := os.Readlink(to)
				if err != nil || a != b {
					return &mismatch{rel, "links elsewhere"}
				}
			case want.Mode().IsRegular():
				err := m.sameFile(ctx, j, p, to, rel, want.Size(), got, &done, progress)
				var mm *mismatch
				if errors.As(err, &mm) && !recopied[rel] && len(recopied) < recopyLimit {
					recopied[rel] = true
					m.log.Warn("copy differs; copying it again", "file", rel, "why", mm.why)
					if err := m.recopy(ctx, p, to, as, from); err != nil {
						return fmt.Errorf("copy %s again: %w", rel, err)
					}
					err = m.sameFile(ctx, j, p, to, rel, want.Size(), nil, &done, progress)
				}
				if err != nil {
					return err
				}
			}
			files++
			j.advance(phaseVerifying, files, done)
			return nil
		}
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return check(src, fs.FileInfoToDirEntry(info))
		}
		return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return check(p, d)
		})
	})
}

// sameFile compares two files' bytes, reading both at once (they are
// usually on different Drives), and counts the bytes into done. got is the
// copy's info when already read, to compare sizes before any reading.
func (m *Manager) sameFile(ctx context.Context, j *job, a, b, rel string, size int64, got fs.FileInfo, done *uint64, progress func(bytes uint64)) error {
	if got == nil {
		var err error
		if got, err = os.Lstat(b); err != nil {
			return &mismatch{rel, "is missing"}
		}
	}
	if !got.Mode().IsRegular() {
		return &mismatch{rel, "is not a file"}
	}
	if got.Size() != size {
		return &mismatch{rel, fmt.Sprintf("is %d bytes, not %d", got.Size(), size)}
	}
	fa, err := os.Open(a)
	if err != nil {
		return err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return err
	}
	defer fb.Close()
	dropCache(fb)
	j.mu.Lock()
	j.pb.Current = rel
	j.mu.Unlock()
	ba, bb := make([]byte, chunk), make([]byte, chunk)
	start := *done
	for {
		if verifyEach != nil {
			verifyEach()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		type res struct {
			n   int
			err error
		}
		other := make(chan res, 1)
		go func() {
			n, err := io.ReadFull(fb, bb)
			other <- res{n, err}
		}()
		na, ea := io.ReadFull(fa, ba)
		rb := <-other
		if ea != nil && ea != io.EOF && ea != io.ErrUnexpectedEOF {
			return ea
		}
		if rb.err != nil && rb.err != io.EOF && rb.err != io.ErrUnexpectedEOF {
			return fmt.Errorf("read the copy of %s: %w", rel, rb.err)
		}
		if na != rb.n || !bytes.Equal(ba[:na], bb[:rb.n]) {
			*done = start // checked again from the top if it is copied again
			return &mismatch{rel, "has different contents"}
		}
		*done += uint64(na)
		progress(*done)
		if na < chunk {
			return nil
		}
	}
}

// recopy copies one file again, as rsync would have.
func (m *Manager) recopy(ctx context.Context, src, dst string, as, from uint32) error {
	cmd := exec.CommandContext(ctx, m.Rsync, "-a", src, dst)
	cmd.SysProcAttr = sysProcAttr(as, from)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// removeOriginal deletes the original after a move, counting the files as they
// go. It runs to the end even when the move is cancelled: the copy is
// checked by now, and an original half removed is worse than one removed.
func (m *Manager) removeOriginal(j *job, src string, as uint32) error {
	j.begin(phaseRemoving)
	defer j.finish(phaseRemoving)
	return owner.As(as, func() error {
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return os.Remove(src)
		}
		var dirs []string
		var files, size uint64
		last := time.Now()
		_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // what is left goes with RemoveAll below
			}
			if d.IsDir() {
				dirs = append(dirs, p)
				return nil
			}
			if info, err := d.Info(); err == nil && os.Remove(p) == nil {
				files++
				size += uint64(info.Size())
				if time.Since(last) > 100*time.Millisecond {
					j.advance(phaseRemoving, files, size)
					last = time.Now()
				}
			}
			return nil
		})
		j.advance(phaseRemoving, files, size)
		for i := len(dirs) - 1; i >= 0; i-- {
			_ = os.Remove(dirs[i])
		}
		// Anything the walk could not remove: through a Pool, every
		// branch's copy goes.
		return os.RemoveAll(src)
	})
}
