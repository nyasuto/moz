//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package kvstore

import (
	"errors"
	"os"
	"syscall"
)

// copyOwner gives file the owner and group in info, or only the group, because
// usually only root may change the owner. It reports whether the group is right.
func copyOwner(file *os.File, info os.FileInfo) bool {
	want, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	gid := int(want.Gid)
	return file.Chown(int(want.Uid), gid) == nil || file.Chown(-1, gid) == nil
}

// tryLock takes an exclusive lock that lasts until the file is closed or the
// process ends. It returns ErrInUse if another open file holds the lock.
func tryLock(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) // #nosec G115 - file descriptors are small
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrInUse
	}
	return err
}
