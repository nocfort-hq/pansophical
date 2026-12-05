// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Command pansophical records what an AI agent really did.
//
//	pansophical record [flags] -- CMD [ARGS]   run CMD and record its model calls
//	pansophical mcp -- SERVER [ARGS]           record a stdio MCP server's messages
//	pansophical mcp --http URL                 record an HTTP MCP server's messages
//	pansophical verify [--key FILE] SESSION    check a recording has not been changed
//	pansophical report [--redact] SESSION      write the HTML report of a recording
//	pansophical sessions [--out DIR]           list recordings
//	pansophical sessions prune --older-than DUR
//	pansophical seal SESSION                   close a recording that ended unexpectedly
//	pansophical init                           make keys and check the recordings folder
//	pansophical status                         list what is recording on this machine now
//	pansophical doctor -- CMD [ARGS]           check that CMD's model calls can be recorded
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
  pansophical init [--out DIR] [--no-encrypt] [-- CMD [ARGS]]
                                     get this machine ready: make the signing and recording keys
                                     that are missing, check the recordings folder, and with CMD
                                     run doctor on it
  pansophical record [--out DIR] [--key FILE] [--rotate DUR] [--rotate-size SIZE] [--keep DUR]
                     [--encrypt-to FILE | --no-encrypt] [--no-report] [--no-otel] [--identity-header NAME]...
                     [--queue-size N] [--queue-memory SIZE] [--require-record] [--require-durable-out] -- CMD [ARGS]
                                     run CMD with its model calls and OpenTelemetry traces recorded;
                                     exits with CMD's exit code
  pansophical doctor [--out DIR] [--timeout DUR] [--keep-running] [--json] -- CMD [ARGS]
                                     run CMD as record would, record nothing, and say whether its
                                     model calls can be recorded and what one change makes it so
  pansophical proxy --upstream [NAME=]URL... [--provider P] [--listen ADDR] [--otlp ADDR] [--agent NAME]
                    [--identity-header NAME]... [--out DIR] [--key FILE] [--rotate DUR] [--rotate-size SIZE] [--keep DUR]
                    [--encrypt-to FILE | --no-encrypt] [--no-report]
                    [--queue-size N] [--queue-memory SIZE] [--require-record] [--require-durable-out]
                                     run the model proxy on its own, for sidecars and services;
                                     prints its URL and runs until stopped; with several NAME=URL
                                     upstreams each provider is served under /NAME
  pansophical env [--format sh|dotenv|powershell] [--provider P] [--otlp URL] URL...
                                     print the variables that point an agent at running proxies
  pansophical mcp [--out DIR] [--key FILE] [--encrypt-to FILE | --no-encrypt] [--no-report]
                  [--queue-size N] [--require-record] -- SERVER [ARGS]
                                     run a stdio MCP server and record its messages;
                                     use it in your MCP client in place of SERVER
  pansophical mcp --http URL [--listen ADDR] [--out DIR] [--key FILE] [--encrypt-to FILE | --no-encrypt] [--no-report]
                  [--queue-size N] [--require-record] [--require-durable-out]
                                     proxy an HTTP MCP server; prints the local URL to use
  pansophical verify [--key FILE] [--decrypt-key FILE] [--out DIR] [--json] SESSION
                                     check a recording's signatures, chain and stored bodies
  pansophical report [--redact] [--to FILE] [--key FILE] [--decrypt-key FILE] [--out DIR] [--open] SESSION
                                     write a recording's HTML report; --redact makes a copy to share
  pansophical sessions [--out DIR] [--decrypt-key FILE] [--index]
                                     list recordings, newest first; --index writes index.html,
                                     an offline page that links every report
  pansophical status [--out DIR] [--json | --watch]
                                     list what is recording on this machine now, with counts
  pansophical seal [--out DIR] [--key FILE] [--decrypt-key FILE] [--force] [--no-report] SESSION
                                     close a recording that ended unexpectedly (killed or crashed);
                                     record, proxy and mcp do this on their own when they start
  pansophical decrypt [--decrypt-key FILE] [--out DIR] --to DIR SESSION
                                     write a plain copy of an encrypted recording
  pansophical keygen --recording [--rotate] [--dir DIR]
                                     make a recording key pair (recording.key, recording.pub);
                                     --rotate keeps the old pair as recording-<id>.key/.pub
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
	case "mcp":
		return mcpCommand(args[1:], stdout, stderr)
	case "proxy":
		return proxyCommand(args[1:], stdout, stderr)
	case "env":
		return envCommand(args[1:], stdout, stderr)
	case "forward": // internal: started by record (decision 0007)
		return forwardCommand(os.Stdin, stdout, stderr)
	case "verify":
		return verify(args[1:], stdout, stderr)
	case "report":
		return reportCommand(args[1:], stdout, stderr)
	case "sessions":
		return sessions(args[1:], stdout, stderr)
	case "seal":
		return sealCommand(args[1:], stdout, stderr)
	case "doctor":
		return doctorCommand(args[1:], stdout, stderr)
	case "init":
		return initCommand(args[1:], stdout, stderr)
	case "status":
		return statusCommand(args[1:], stdout, stderr)
	case "decrypt":
		return decryptCommand(args[1:], stdout, stderr)
	case "keygen":
		return keygenCommand(args[1:], stdout, stderr)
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
