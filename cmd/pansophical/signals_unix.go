// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// forwardSignals passes SIGTERM, SIGHUP and SIGQUIT on to the child. SIGINT
// is only swallowed: Ctrl-C in a terminal already reaches the child through
// the process group, and sending it twice would interrupt the agent twice.
func forwardSignals(p *os.Process) (stop func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-ch:
				if s != syscall.SIGINT {
					_ = p.Signal(s)
				}
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

// exitStatus returns the code to exit with: the child's own, or 128+signal
// when it was killed by a signal, as shells do.
func exitStatus(ps *os.ProcessState, waitErr error) (int, string) {
	if ps == nil {
		if waitErr != nil {
			return 1, waitErr.Error()
		}
		return 1, ""
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), fmt.Sprintf("killed by signal %s", ws.Signal())
	}
	return ps.ExitCode(), ""
}

// interrupt asks a process to stop, as Ctrl-C would (doctor, decision
// note 0011).
func interrupt(p *os.Process) error {
	return p.Signal(os.Interrupt) //nolint:wrapcheck // the caller kills on failure
}
