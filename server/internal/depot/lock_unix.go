//go:build unix

package depot

import (
	"os"
	"path/filepath"
	"syscall"
)

// lockLayout takes an exclusive lock on one image layout, held by Publish
// while podman pushes into it and by Prune while it deletes from it, so a
// prune never removes a blob a push has written but not yet listed.
func lockLayout(dir string) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, ".maitre-lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
