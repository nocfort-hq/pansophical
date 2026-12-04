// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
)

// keygenCommand makes a recording key pair (decision note 0008). Signing
// keys are made on first use, or with `nocfort-adr keygen`.
func keygenCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	recording := fs.Bool("recording", false, "make a recording (encryption) key pair")
	dir := fs.String("dir", "", "folder for recording.key and recording.pub (default ~/.pansophical/keys)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if !*recording || fs.NArg() != 0 {
		errorf(stderr, "keygen: only --recording is supported; signing keys are made on first use or with `nocfort-adr keygen`")
		return exitUsage
	}
	privPath, pubPath, err := session.DefaultRecordingKeyPaths()
	if *dir != "" {
		privPath, pubPath, err = filepath.Join(*dir, "recording.key"), filepath.Join(*dir, "recording.pub"), nil
	}
	if err != nil {
		errorf(stderr, "keygen: %v", err)
		return exitUsage
	}
	if err := os.MkdirAll(filepath.Dir(privPath), 0o700); err != nil {
		errorf(stderr, "keygen: %v", err)
		return exitUsage
	}
	k, err := vault.Generate()
	if err == nil {
		err = vault.WriteKeyPair(privPath, pubPath, k)
	}
	if err != nil {
		errorf(stderr, "keygen: %v", err)
		return exitInvalid
	}
	_, err = fmt.Fprintf(stdout, "recording key %s\n  private (decrypts, keep it safe and backed up): %s\n  public (encrypts, safe to copy to recording machines): %s\n",
		k.Public().KeyID(), privPath, pubPath)
	return boolCode(err == nil)
}
