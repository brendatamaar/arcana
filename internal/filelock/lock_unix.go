//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package filelock

import (
	"errors"
	"os"
	"syscall"
)

// lock never blocks. Closing the file releases it, as unlock does.
func lock(file *os.File, exclusive bool) error {
	if exclusive {
		return flock(file, syscall.LOCK_EX)
	}
	return flock(file, syscall.LOCK_SH)
}

func unlock(file *os.File) error { return flock(file, syscall.LOCK_UN) }

func flock(file *os.File, how int) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var result error
	if err = raw.Control(func(fd uintptr) {
		for {
			if result = syscall.Flock(int(fd), how|syscall.LOCK_NB); !errors.Is(result, syscall.EINTR) { // #nosec G115 -- a file descriptor fits in int.
				return
			}
		}
	}); err != nil {
		return err
	}
	if errors.Is(result, syscall.EWOULDBLOCK) {
		return ErrHeld
	}
	return result
}
