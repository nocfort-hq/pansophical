// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Command scripted-server serves the scripted model of the conformance suite
// (decision 0014) on a local address, for checks that run outside Go tests, such
// as the container image end-to-end test in the release check (decision 0017).
// It is not a model: it replays a fixed script of tool calls forever.
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/nocfort-hq/pansophical/conformance/scripted"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:18099", "address to listen on")
	flag.Parse()
	srv := &http.Server{
		Addr:              *addr,
		Handler:           scripted.NewCycling(scripted.Standard),
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Fprintln(os.Stderr, "scripted-server: listening on", *addr)
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, "scripted-server:", err)
		os.Exit(1)
	}
}
