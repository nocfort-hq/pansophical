// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/nocfort-hq/pansophical/internal/session"
)

// initCommand gets a machine ready for its first recording (decision note
// 0013): it makes the keys that are missing, never replacing one, checks
// the recordings folder, and with a command runs doctor on it. It asks no
// questions, so it works the same in a terminal or a script.
func initCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "folder for recordings (default $PANSOPHICAL_OUT or ~/.pansophical/sessions)")
	noEncrypt := fs.Bool("no-encrypt", false, "make no recording key (for machines that record with --no-encrypt or --encrypt-to)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	argv := fs.Args()
	dir, err := outDir(*out)
	if err != nil {
		errorf(stderr, "init: %v", err)
		return exitUsage
	}
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(stdout, format+"\n", a...) }
	p("Pansophical %s: getting this machine ready to record\n", version)

	privPath, pubPath, err := session.DefaultKeyPaths()
	if err != nil {
		errorf(stderr, "init: %v", err)
		return exitUsage
	}
	priv, change, err := session.LoadOrCreateKey(privPath, pubPath)
	if err != nil {
		errorf(stderr, "init: %v", err)
		return exitUsage
	}
	kid := priv.Public().KeyID()
	switch change {
	case session.KeyCreated:
		p("  made    signing key %s (%s)", kid, privPath)
	case session.KeyUpgraded:
		p("  updated signing key: added a post-quantum ML-DSA-87 half; new key ID %s", kid)
	default:
		p("  ok      signing key %s (%s)", kid, privPath)
	}
	p("          give %s to anyone who checks your recordings", filepath.Base(pubPath))

	if *noEncrypt {
		p("  skipped recording key (--no-encrypt)")
	} else {
		rpriv, rpub, err := session.DefaultRecordingKeyPaths()
		if err != nil {
			errorf(stderr, "init: %v", err)
			return exitUsage
		}
		pub, created, err := session.LoadOrCreateRecordingKey(rpriv, rpub)
		if err != nil {
			errorf(stderr, "init: %v", err)
			return exitUsage
		}
		if created {
			p("  made    recording key %s (%s)", pub.KeyID(), rpriv)
			p("          BACK UP %s: without it, recordings cannot be read by anyone", filepath.Base(rpriv))
		} else {
			p("  ok      recording key %s", pub.KeyID())
		}
	}

	if err := session.CheckWritable(dir); err != nil {
		p("  FAIL    recordings folder: %v", err)
		return exitUsage
	}
	p("  ok      recordings folder %s", dir)
	if err := session.CheckLocking(dir); err != nil {
		p("  warn    session lock does not work there (%v); crashed recordings must be sealed by hand", err)
	}
	if fsType, ok := session.Ephemeral(dir); ok {
		p("  warn    recordings folder is on %s, which does not outlive this container; mount a volume", fsType)
	}

	if len(argv) == 0 {
		p("\nNext:")
		p("  pansophical doctor -- <your start command>   check your app can be recorded")
		p("  pansophical record -- <your start command>   record a run")
		p("  pansophical status                          see what is recording now")
		p("\nFor a service or sidecar: pansophical proxy --upstream https://api.openai.com/v1, then pansophical env.")
		p("Quickstart: https://nocfort.com/pansophical/docs/quickstart/")
		return exitOK
	}
	p("\nChecking your app with doctor (nothing is recorded):\n")
	doctorArgs := []string{"--out", dir, "--"}
	return doctorCommand(append(doctorArgs, argv...), stdout, stderr)
}
