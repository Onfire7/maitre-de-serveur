package files

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/Onfire7/maitre-de-serveur/server/internal/owner"
)

// allPaths asks mergerfs which branches hold an entry (xattr
// user.mergerfs.allpaths, NUL-separated).
func allPaths(p string) []string {
	v := getxattr(p, "user.mergerfs.allpaths")
	if v == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(v, "\x00"), "\x00")
}

// branchList asks a Pool for its branches (xattr user.mergerfs.branches on
// its control file, colon-separated, a mode after "=").
func branchList(pool string) []string {
	v := getxattr(filepath.Join(pool, ".mergerfs"), "user.mergerfs.branches")
	if v == "" {
		return nil
	}
	var out []string
	for _, b := range strings.Split(v, ":") {
		if b, _, _ = strings.Cut(b, "="); b != "" {
			out = append(out, b)
		}
	}
	return out
}

func getxattr(p, name string) string {
	buf := make([]byte, 64*1024)
	n, err := unix.Lgetxattr(p, name, buf)
	if err != nil || n <= 0 {
		return ""
	}
	return string(buf[:n])
}

// sysProcAttr starts a helper in its own process group, as the owner as,
// in the group of the owner from when that is another (decision 334: a
// copy reads the source Space's files as their owner's group).
func sysProcAttr(as, from uint32) *syscall.SysProcAttr {
	cred := owner.Credential(as)
	if cred != nil && from != 0 {
		cred.Gid = from
	}
	return &syscall.SysProcAttr{Setpgid: true, Credential: cred}
}

// dropCache writes a copy's pages out and drops them from memory, so
// reading it back reads the Drive (decision 331).
func dropCache(f *os.File) {
	fd := int(f.Fd())
	_ = unix.Fdatasync(fd)
	_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
}
