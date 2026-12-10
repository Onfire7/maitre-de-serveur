// Package owner gives a Storage Space's shared folders their Space's owner
// (decisions 173, 182): one id as user and group, folders setgid 2775 with
// a default ACL giving the group rwx, so whatever umask a container uses,
// the other containers in the group can still write.
package owner

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Marker records in a shared folder which owner it was last given, so a
// folder mounted again is not walked again.
const Marker = ".maitre-owner"

// Chown and ACL are swapped in tests; ACL runs setfacl with its arguments,
// the path last.
var (
	Chown = os.Lchown
	ACL   = setfacl
)

// Apply gives one file or folder the owner id; 0 does nothing. An entry
// that already carries the owner and the modes is left alone, so a tree
// given its owner again walks fast. The mode and ACL changes hold the
// entry open and do not follow a symbolic link, so a container swapping
// an entry of a shared folder for a link while root walks the tree
// changes nothing outside it (decision 333).
func Apply(path string, id uint32) error {
	if id == 0 {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if owned(info, id) {
		return nil
	}
	if err := Chown(path, int(id), int(id)); err != nil {
		return err
	}
	switch {
	case info.IsDir():
		held, done, err := hold(path, info)
		if err != nil {
			return err
		}
		defer done()
		if err := os.Chmod(held, 0o775|fs.ModeSetgid); err != nil {
			return err
		}
		// Default ACL: new entries get group rwX whatever the umask.
		return ACL("-d", "-m", "g::rwX,m::rwX", path)
	case info.Mode().IsRegular():
		held, done, err := hold(path, info)
		if err != nil {
			return err
		}
		defer done()
		// The owner reads and writes its own files, and so does the group.
		return os.Chmod(held, info.Mode().Perm()|0o660)
	}
	return nil
}

// owned reports whether an entry already carries the owner and the modes
// Apply gives: a folder's setgid and group bits, a file's owner and group
// read and write.
func owned(info fs.FileInfo, id uint32) bool {
	uid, gid, ok := ids(info)
	if !ok || uid != id || gid != id {
		return false
	}
	switch {
	case info.IsDir():
		return info.Mode()&fs.ModeSetgid != 0 && info.Mode().Perm()&0o070 == 0o070
	case info.Mode().IsRegular():
		return info.Mode().Perm()&0o660 == 0o660
	}
	return true
}

// setfacl runs setfacl on the path last in args, held open so a link
// swapped in for it is not followed.
func setfacl(args ...string) error {
	path := args[len(args)-1]
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	f, done, err := holdFile(path, info)
	if err != nil {
		return err
	}
	defer done()
	if f == nil {
		return exec.Command("setfacl", args...).Run()
	}
	cmd := exec.Command("setfacl", append(append([]string{}, args[:len(args)-1]...), "/proc/self/fd/3")...)
	cmd.ExtraFiles = []*os.File{f}
	return cmd.Run()
}

// Admit lets the Space's owner into a Service's own folder (decision 216):
// an ACL entry, and a default one so folders made in it later carry it too,
// so the file manager, which acts as that owner (decision 189), can move and
// upload files into it. Owner and mode stay as the container has them; 0
// does nothing. Only the folder itself: walking a tree the container writes
// to as root could be led out of it by a symlink.
func Admit(dir string, id uint32) error {
	if id == 0 {
		return nil
	}
	return ACL("-m", fmt.Sprintf("u:%d:rwX,d:u:%d:rwX", id, id), dir)
}

// Tree applies the owner to root and everything under it, skipping
// Maître's own hidden files.
func Tree(root string, id uint32) error {
	return TreeProgress(root, id, nil)
}

// TreeProgress is Tree telling done how many entries it has given the owner
// so far, so a long tree (a moved-in Docker folder of a million files) can
// be reported on as it goes. It runs to the end whatever happens: a tree
// half owned is worse than one owned late, so an entry that refuses is
// passed over and the first such error returned at the end. Links are not
// followed.
func TreeProgress(root string, id uint32, done func(n int)) error {
	if id == 0 {
		return nil
	}
	n := 0
	var first error
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // vanished or unreadable: carry on
		}
		if p != root && strings.HasPrefix(d.Name(), ".maitre") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		n++
		if done != nil {
			done(n)
		}
		if err := Apply(p, id); err != nil && first == nil {
			first = err
		}
		return nil
	})
	return first
}

var (
	mu      sync.Mutex
	running = map[string]bool{}
)

// Share makes sure dir exists and belongs to id, for a folder picked for a
// Service (170, 171). Missing folders are made at once; an existing tree
// not yet given this owner is walked in the background (a large media
// library takes a while) and marked when done. done, if set, runs then.
func Share(ctx context.Context, dir string, id uint32, done func(error)) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if err := makeAll(dir, id); err != nil {
			return err
		}
	}
	if id == 0 {
		return nil
	}
	want := strconv.FormatUint(uint64(id), 10)
	if b, err := os.ReadFile(filepath.Join(dir, Marker)); err == nil && strings.TrimSpace(string(b)) == want {
		return nil
	}
	mu.Lock()
	if running[dir] {
		mu.Unlock()
		return nil
	}
	running[dir] = true
	mu.Unlock()
	go func() {
		err := Tree(dir, id)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, Marker), []byte(want+"\n"), 0o644)
		}
		mu.Lock()
		delete(running, dir)
		mu.Unlock()
		if done != nil {
			done(err)
		}
	}()
	return nil
}

// makeAll is MkdirAll that gives each folder it makes the owner.
func makeAll(dir string, id uint32) error {
	parent := filepath.Dir(dir)
	if _, err := os.Stat(parent); os.IsNotExist(err) && parent != dir {
		if err := makeAll(parent, id); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o775); err != nil && !os.IsExist(err) {
		return err
	}
	return Apply(dir, id)
}
