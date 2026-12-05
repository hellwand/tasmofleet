//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package datalock

import (
	"errors"
	"os"
	"syscall"
)

// flock is a seam for the tests (a file system without lock support).
var flock = syscall.Flock

func tryLock(f *os.File) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	if err := rc.Control(func(fd uintptr) { lockErr = flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB) }); err != nil {
		return err
	}
	switch {
	case lockErr == nil:
		return nil
	case errors.Is(lockErr, syscall.EWOULDBLOCK):
		return errWouldBlock
	case errors.Is(lockErr, syscall.ENOLCK), errors.Is(lockErr, syscall.EOPNOTSUPP), errors.Is(lockErr, syscall.ENOSYS):
		return errUnsupported
	}
	return lockErr
}
