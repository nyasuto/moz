//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package kvstore

import "os"

// copyOwner does nothing here: the owner is not a user and group number.
func copyOwner(*os.File, os.FileInfo) {}

// tryLock does nothing here: this system has no flock, so the operator must
// make sure that only one process opens the file.
func tryLock(*os.File) error {
	return nil
}
