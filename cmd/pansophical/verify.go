// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/ed25519"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// sessionDir resolves a session given as a path or as a name inside out.
func sessionDir(arg, out string) (string, error) {
	if st, err := os.Stat(arg); err == nil && st.IsDir() {
		return arg, nil
	}
	if out == "" {
		var err error
		if out, err = session.DefaultOut(); err != nil {
			return "", err //nolint:wrapcheck // descriptive
		}
	}
	dir := filepath.Join(out, filepath.Base(arg))
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir, nil
	}
	return "", fmt.Errorf("no recording %q (looked for a folder, and in %s)", arg, out)
}

type verifyResult struct {
	Session     string `json:"session"`
	*adr.Report `json:",inline"`
	Blobs       int `json:"blobs"`
}

func verify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keyPath := fs.String("key", "", "trusted public key, PEM (default ~/.pansophical/keys/default.pub)")
	out := fs.String("out", "", "folder for recordings, used when SESSION is a name")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		errorf(stderr, "verify: give one recording (folder or name)\n%s", usage)
		return exitUsage
	}
	dir, err := sessionDir(fs.Arg(0), *out)
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	parts, err := session.PartFiles(dir)
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	trusted, err := trustedKeys(*keyPath)
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	rep, err := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: trusted})
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	refs, err := session.BlobRefs(parts)
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	for _, h := range refs {
		if _, err := session.ReadBlob(dir, h); err != nil {
			rep.Problems = append(rep.Problems, adr.Finding{Code: "bad_blob", File: filepath.Join(dir, "blobs"), Message: err.Error()})
		}
	}
	res := verifyResult{Session: dir, Report: rep, Blobs: len(refs)}
	if *asJSON {
		b, err := json.Marshal(res, json.Deterministic(true))
		if err == nil {
			_, err = fmt.Fprintf(stdout, "%s\n", b)
		}
		if err != nil {
			return exitUsage
		}
	} else if printVerify(stdout, res) != nil {
		return exitUsage
	}
	switch {
	case !rep.Intact():
		return exitInvalid
	case !rep.Clean():
		return exitWarnings
	}
	return exitOK
}

func trustedKeys(path string) (map[string]ed25519.PublicKey, error) {
	if path == "" {
		_, pub, err := session.DefaultKeyPaths()
		if err != nil {
			return nil, nil //nolint:nilerr // no home folder: verify with keys from the file and warn
		}
		if _, err := os.Stat(pub); err != nil {
			return nil, nil //nolint:nilerr // no default key yet: same as above
		}
		path = pub
	}
	pub, err := adr.ReadPublicKeyFile(path)
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	return map[string]ed25519.PublicKey{adr.KeyID(pub): pub}, nil
}

func printVerify(w io.Writer, r verifyResult) error {
	var b strings.Builder
	status := "OK"
	switch {
	case !r.Intact():
		status = "CHANGED OR DAMAGED"
	case !r.Clean():
		status = "OK, with warnings"
	}
	fmt.Fprintf(&b, "%s: %s\n", r.Session, status)
	fmt.Fprintf(&b, "  records %d in %d part(s), %d stored bodies, sealed %v\n", r.Records, r.Parts, r.Blobs, r.Sealed)
	for _, f := range r.Problems {
		fmt.Fprintf(&b, "  problem: %s\n", f)
	}
	for _, f := range r.Warnings {
		fmt.Fprintf(&b, "  warning: %s\n", f)
	}
	_, err := io.WriteString(w, b.String())
	return err //nolint:wrapcheck // stdout
}

func sessions(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "prune" {
		return prune(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "folder for recordings (default $PANSOPHICAL_OUT or ~/.pansophical/sessions)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	dir, err := outDir(*out)
	if err != nil {
		errorf(stderr, "sessions: %v", err)
		return exitUsage
	}
	infos, err := session.List(dir)
	if err != nil {
		errorf(stderr, "sessions: %v", err)
		return exitUsage
	}
	if len(infos) == 0 {
		_, err = fmt.Fprintf(stdout, "no recordings in %s\n", dir)
		return boolCode(err == nil)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tSTARTED (UTC)\tRECORDS\tSEALED\tEXIT\tCOMMAND")
	for _, in := range infos {
		started, exit, sealed := "-", "-", "no"
		if !in.Started.IsZero() {
			started = in.Started.Format(time.DateTime)
		}
		if in.ExitCode != nil {
			exit = fmt.Sprint(*in.ExitCode)
		}
		if in.Sealed {
			sealed = "yes"
		}
		cmd := in.Command
		if in.Problem != "" {
			cmd = "(" + in.Problem + ")"
		}
		if len(cmd) > 60 {
			cmd = cmd[:57] + "..."
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", in.Name, started, in.Records, sealed, exit, cmd)
	}
	return boolCode(tw.Flush() == nil)
}

func prune(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sessions prune", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "folder for recordings")
	older := fs.String("older-than", "", "delete recordings that started longer ago than this, for example 14d")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	age, err := parseAge(*older)
	if err == nil && age == 0 {
		err = errors.New("--older-than is required, for example --older-than 14d")
	}
	if err != nil {
		errorf(stderr, "sessions prune: %v", err)
		return exitUsage
	}
	dir, err := outDir(*out)
	if err != nil {
		errorf(stderr, "sessions prune: %v", err)
		return exitUsage
	}
	removed, err := session.Prune(dir, age, time.Now())
	for _, name := range removed {
		_, _ = fmt.Fprintf(stdout, "deleted %s\n", name)
	}
	if err != nil {
		errorf(stderr, "sessions prune: %v", err)
		return exitInvalid
	}
	_, err = fmt.Fprintf(stdout, "%d recording(s) deleted\n", len(removed))
	return boolCode(err == nil)
}

func outDir(out string) (string, error) {
	if out != "" {
		return out, nil
	}
	return session.DefaultOut() //nolint:wrapcheck // descriptive
}

func boolCode(ok bool) int {
	if ok {
		return exitOK
	}
	return exitInvalid
}
