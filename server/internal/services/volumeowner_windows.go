package services

import "io/fs"

// ownedBy: Windows files have no uid; Services run on Linux only.
func ownedBy(fs.FileInfo, int, int) bool { return false }
