//go:build !linux

package owner

import (
	"io/fs"
	"os"
)

// hold is Linux only; elsewhere the path itself is used.
func hold(path string, _ fs.FileInfo) (string, func(), error) { return path, func() {}, nil }

func holdFile(string, fs.FileInfo) (*os.File, func(), error) { return nil, func() {}, nil }

// ids: no owner is read off Linux, so nothing is ever already owned.
func ids(fs.FileInfo) (uint32, uint32, bool) { return 0, 0, false }
