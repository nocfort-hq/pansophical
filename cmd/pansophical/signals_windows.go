// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package main

import (
	"os"
	"os/signal"
)

// forwardSignals keeps Ctrl-C from stopping Pansophical before the child:
// the console already delivers it to the child, which then exits and lets
// the recording be sealed.
func forwardSignals(_ *os.Process) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt)
	return func() { signal.Stop(ch) }
}

func exitStatus(ps *os.ProcessState, waitErr error) (int, string) {
	if ps == nil {
		if waitErr != nil {
			return 1, waitErr.Error()
		}
		return 1, ""
	}
	return ps.ExitCode(), ""
}

// interrupt stops a process. Windows cannot send Ctrl-C to one process
// alone, so it is killed (doctor, decision note 0011).
func interrupt(p *os.Process) error {
	return p.Kill() //nolint:wrapcheck // the caller reports nothing
}
