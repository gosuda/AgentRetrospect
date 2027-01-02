//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package core

import (
	"os"
	"syscall"
)

func tryFileLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, ErrLockBusy
		}
		return nil, err
	}
	return f, nil
}
