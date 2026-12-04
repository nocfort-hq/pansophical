// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package forwarder

import (
	"errors"
	"net"
	"os"
)

// listenerFiles is not used on Windows: children bind the ports themselves.
func listenerFiles([]net.Listener) ([]*os.File, error) {
	return nil, errors.New("forwarder: sockets cannot be passed on Windows")
}

// Listeners binds the configured ports (decision 0007).
func Listeners(cfg Config) ([]net.Listener, error) {
	if cfg.Inherited {
		return nil, errors.New("forward: inherited sockets are not supported on Windows")
	}
	return BindListeners(cfg)
}
