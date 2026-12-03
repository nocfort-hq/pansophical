// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package forwarder

import (
	"errors"
	"fmt"
	"net"
	"os"
)

// listenerFiles duplicates the listening sockets for a child (decision 0007).
func listenerFiles(ls []net.Listener) ([]*os.File, error) {
	var files []*os.File
	for _, l := range ls {
		tl, ok := l.(*net.TCPListener)
		if !ok {
			return nil, errors.New("forwarder: not a TCP listener")
		}
		f, err := tl.File()
		if err != nil {
			for _, f := range files {
				_ = f.Close()
			}
			return nil, fmt.Errorf("forwarder: pass socket: %w", err)
		}
		files = append(files, f)
	}
	return files, nil
}

// Listeners returns the child's listeners: inherited sockets (file
// descriptors 3 and 4) or, with Inherited false, newly bound ports.
func Listeners(cfg Config) ([]net.Listener, error) {
	if !cfg.Inherited {
		return BindListeners(cfg)
	}
	var ls []net.Listener
	for i := range 2 {
		f := os.NewFile(uintptr(3+i), "listener")
		if f == nil {
			closeAll(ls)
			return nil, errors.New("forward: listening socket not inherited")
		}
		l, err := net.FileListener(f)
		_ = f.Close()
		if err != nil {
			closeAll(ls)
			return nil, fmt.Errorf("forward: inherited socket: %w", err)
		}
		ls = append(ls, l)
	}
	return ls, nil
}
