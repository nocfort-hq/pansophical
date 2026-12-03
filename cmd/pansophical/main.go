// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Command pansophical records what an AI agent really did.
//
//	pansophical record [flags] -- CMD [ARGS]   run CMD and record its model calls
//	pansophical verify [--key FILE] SESSION    check a recording has not been changed
//	pansophical sessions [--out DIR]           list recordings
//	pansophical sessions prune --older-than DUR
//
// The mcp, report, doctor, proxy and env commands arrive in later pull
// requests, each with its own design note in docs/decisions.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time by GoReleaser (-X main.version=...).
var version = "dev"

const (
	exitOK       = 0
	exitInvalid  = 1
	exitUsage    = 2
	exitWarnings = 3
)

const usage = `usage:
  pansophical record [--out DIR] [--key FILE] [--rotate DUR] [--rotate-size SIZE] [--keep DUR] [--no-otel] -- CMD [ARGS]
                                     run CMD with its model calls and OpenTelemetry traces recorded;
                                     exits with CMD's exit code
  pansophical verify [--key FILE] [--out DIR] [--json] SESSION
                                     check a recording's signatures, chain and stored bodies
  pansophical sessions [--out DIR]   list recordings, newest first
  pansophical sessions prune --older-than DUR [--out DIR]
                                     delete recordings older than DUR (for example 14d, 12h)
  pansophical version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the CLI and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "record":
		return record(args[1:], stderr)
	case "verify":
		return verify(args[1:], stdout, stderr)
	case "sessions":
		return sessions(args[1:], stdout, stderr)
	case "version", "--version":
		if len(args) != 1 {
			break
		}
		if _, err := fmt.Fprintf(stdout, "pansophical %s\n", version); err != nil {
			return 1
		}
		return exitOK
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	}
	_, _ = fmt.Fprintf(stderr, "pansophical: unknown command %q\n%s", args[0], usage)
	return exitUsage
}

func errorf(stderr io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(stderr, "pansophical: "+format+"\n", a...)
}
