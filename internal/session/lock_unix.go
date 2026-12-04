// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package session

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// tryLock takes an exclusive flock on f without waiting. flock locks
// belong to the open file, so a second open of the same file in this
// process cannot take it either.
func tryLock(f *os.File) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	var lockErr error
	if err := conn.Control(func(fd uintptr) {
		for {
			lockErr = unix.Flock(int(fd), unix.LOCK_EX|unix.LOCK_NB)
			if !errors.Is(lockErr, unix.EINTR) {
				return
			}
		}
	}); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	switch {
	case lockErr == nil:
		return nil
	case errors.Is(lockErr, unix.EWOULDBLOCK):
		return errLockHeld
	default:
		return fmt.Errorf("flock: %w", lockErr)
	}
}
