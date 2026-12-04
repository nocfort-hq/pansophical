// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

// LockFile is the file a live session holds an operating-system lock on
// (decision note 0010). The kernel drops the lock when the process dies,
// however it dies, so a LockFile nobody holds marks a session whose writer
// is gone.
const LockFile = "session.lock"

// ErrLive means another process holds the session's lock: it is still
// recording, or another process is sealing it.
var ErrLive = errors.New("session is still being written")

// errLockHeld is what tryLock returns when another handle holds the lock.
var errLockHeld = errors.New("lock held")

// sessionLock is a held lock on a session's LockFile.
type sessionLock struct {
	root *os.Root
	f    *os.File
}

// createLock creates dir's LockFile, locks it and writes the process ID
// and version into it.
func createLock(dir, version string) (*sessionLock, error) {
	return lockIn(dir, func(root *os.Root) (*os.File, error) {
		return root.OpenFile(LockFile, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	}, strconv.Itoa(os.Getpid())+" "+version+"\n")
}

// openLock takes the lock of an existing LockFile without waiting. It
// returns ErrLive when another handle holds it and an error wrapping
// os.ErrNotExist when there is no LockFile.
func openLock(dir string) (*sessionLock, error) {
	return lockIn(dir, func(root *os.Root) (*os.File, error) {
		return root.OpenFile(LockFile, os.O_RDWR, 0)
	}, "")
}

func lockIn(dir string, open func(*os.Root) (*os.File, error), line string) (*sessionLock, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open session %s: %w", dir, err)
	}
	f, err := open(root)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", LockFile, err), root.Close())
	}
	l := &sessionLock{root: root, f: f}
	if err := tryLock(f); err != nil {
		if errors.Is(err, errLockHeld) {
			err = ErrLive
		} else {
			err = fmt.Errorf("lock %s: %w", LockFile, err)
		}
		return nil, errors.Join(err, l.release(false))
	}
	if line != "" {
		if _, err := f.WriteString(line); err != nil {
			return nil, errors.Join(fmt.Errorf("write %s: %w", LockFile, err), l.release(true))
		}
	}
	return l, nil
}

// release drops the lock and, when remove is set, deletes the LockFile.
// The file is closed first because Windows cannot delete an open file.
func (l *sessionLock) release(remove bool) error {
	if l == nil {
		return nil
	}
	err := l.f.Close() // closing drops the lock
	if remove {
		if rerr := l.root.Remove(LockFile); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	err = errors.Join(err, l.root.Close())
	if err != nil {
		return fmt.Errorf("release %s: %w", LockFile, err)
	}
	return nil
}

// abandoned reports whether dir has a LockFile that nobody holds: its
// writer died before sealing the chain.
func abandoned(dir string) bool {
	l, err := openLock(dir)
	if err != nil {
		return false
	}
	_ = l.release(false)
	return true
}

// CheckLocking reports whether session locks work in out (some network
// file systems refuse them): it takes and drops a lock in a scratch folder
// there. `pansophical doctor` uses it (decision note 0011).
func CheckLocking(out string) error {
	dir, err := os.MkdirTemp(out, ".lock-check-*")
	if err != nil {
		return fmt.Errorf("recordings folder %s: %w", out, err)
	}
	l, lockErr := createLock(dir, "check")
	return errors.Join(lockErr, l.release(true), os.Remove(dir))
}
