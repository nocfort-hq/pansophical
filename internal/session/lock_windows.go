// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package session

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// tryLock takes an exclusive lock on the first byte of f without waiting.
// Windows locks belong to the handle, so a second handle to the same file
// in this process cannot take it either.
func tryLock(f *os.File) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	var lockErr error
	if err := conn.Control(func(h uintptr) {
		var ol windows.Overlapped
		lockErr = windows.LockFileEx(windows.Handle(h), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	}); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	switch {
	case lockErr == nil:
		return nil
	case errors.Is(lockErr, windows.ERROR_LOCK_VIOLATION), errors.Is(lockErr, windows.ERROR_IO_PENDING):
		return errLockHeld
	default:
		return fmt.Errorf("LockFileEx: %w", lockErr)
	}
}
