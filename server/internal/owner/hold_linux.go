package owner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// hold opens path without following a final symbolic link and gives a
// path that names the opened entry itself (/proc/self/fd/N), for a mode
// change that must land on it and nowhere else. The entry must still be
// what info said it was (a folder, a file): a link swapped in since is
// refused.
func hold(path string, info fs.FileInfo) (string, func(), error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != typeOf(info) {
		unix.Close(fd)
		return "", nil, &fs.PathError{Op: "open", Path: path, Err: errors.New("changed while being given its owner")}
	}
	return fmt.Sprintf("/proc/self/fd/%d", fd), func() { unix.Close(fd) }, nil
}

// holdFile is hold for a child process: the entry as an *os.File to pass
// on, which the child reaches as /proc/self/fd/3.
func holdFile(path string, info fs.FileInfo) (*os.File, func(), error) {
	held, done, err := hold(path, info)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(held)
	if err != nil {
		done()
		return nil, nil, err
	}
	return f, func() { f.Close(); done() }, nil
}

func typeOf(info fs.FileInfo) uint32 {
	switch {
	case info.IsDir():
		return unix.S_IFDIR
	case info.Mode().IsRegular():
		return unix.S_IFREG
	case info.Mode()&fs.ModeSymlink != 0:
		return unix.S_IFLNK
	}
	return 0
}

// ids is an entry's owner and group, from what Lstat saw.
func ids(info fs.FileInfo) (uid, gid uint32, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return st.Uid, st.Gid, true
}
