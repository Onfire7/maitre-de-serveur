//go:build !windows

package services

import (
	"io/fs"
	"syscall"
)

// ownedBy says whether a file's owner and group are uid and gid.
func ownedBy(fi fs.FileInfo, uid, gid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid && int(st.Gid) == gid
}
