//go:build !linux

package files

import (
	"os"
	"syscall"
)

// The file manager only runs on a Node (Linux); these keep the helper
// cross-compiling.
func allPaths(string) []string { return nil }

func branchList(string) []string { return nil }

func sysProcAttr(uint32, uint32) *syscall.SysProcAttr { return &syscall.SysProcAttr{} }

func dropCache(*os.File) {}
