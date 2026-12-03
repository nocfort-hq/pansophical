// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/nocfort-hq/pansophical/internal/forwarder"
)

// forwardCommand is the internal `pansophical forward`, the model proxy
// process that record supervises (decision 0007). Its stdin carries the
// configuration and stays open until record wants it to stop; its stdout is
// the pipe for copies.
func forwardCommand(stdin io.Reader, stdout, stderr io.Writer) int {
	// Ctrl-C reaches the whole process group; the agent decides, and this
	// process keeps serving until record closes stdin.
	signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	cfg, rest, err := forwarder.ReadConfig(stdin)
	if err != nil {
		errorf(stderr, "%v", err)
		return exitUsage
	}
	stop := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, rest)
		close(stop)
	}()
	if err := forwarder.Serve(cfg, forwarder.Listeners, stdout, stop); err != nil {
		errorf(stderr, "%v", err)
		return exitUsage
	}
	return exitOK
}
