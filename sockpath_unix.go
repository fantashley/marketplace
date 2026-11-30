//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// lockPath takes an exclusive, non-blocking flock on path (creating it) and
// returns a function that releases it. The kernel drops the lock if the
// process dies, so a crash never leaves the admin socket path locked. The
// lock file itself is left in place: removing it would race with the next
// process locking it.
func lockPath(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s is in use by another process (locked)", path)
		}
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	return func() { f.Close() }, nil
}
