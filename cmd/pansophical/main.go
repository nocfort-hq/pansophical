// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Command pansophical records what an AI agent really did.
//
// This is the repository skeleton: only the version command exists so far.
// The record, mcp, report, verify, doctor, proxy, env and sessions commands arrive in
// later pull requests, each with its own design note in docs/decisions.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time by GoReleaser (-X main.version=...).
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the CLI and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		if _, err := fmt.Fprintf(stdout, "pansophical %s\n", version); err != nil {
			return 1
		}
		return 0
	}
	// Usage goes to stderr; if stderr is unwritable there is nothing better to do.
	_, _ = fmt.Fprintln(stderr, "usage: pansophical version")
	_, _ = fmt.Fprintln(stderr, "pansophical is in early development; see https://github.com/nocfort-hq/pansophical")
	return 2
}
