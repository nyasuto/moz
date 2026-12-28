//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package kvstore

import (
	"errors"
	"os"
	"syscall"
)

// copyOwner gives file the owner and group in info. It is best effort, because
// usually only root may do that.
func copyOwner(file *os.File, info os.FileInfo) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = file.Chown(int(stat.Uid), int(stat.Gid))
	}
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
