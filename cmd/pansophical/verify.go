// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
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
	Blobs       int    `json:"blobs"`
	Encrypted   string `json:"encrypted_to,omitzero"`
}

const decryptKeyHelp = "recording private key, PEM, for encrypted recordings; repeat for rotated keys (default $PANSOPHICAL_DECRYPT_KEY, a list, or ~/.pansophical/keys/recording.key and recording-*.key if present)"

// decryptionKeys loads the recording private keys: the paths given, else
// $PANSOPHICAL_DECRYPT_KEY (a list, separated like PATH), else
// recording.key and the rotated recording-<id>.key files in the keys
// folder, if any (decision note 0012, G4). It returns none when none is
// set up.
func decryptionKeys(paths []string) ([]*vault.PrivateKey, error) {
	if len(paths) == 0 {
		for p := range strings.SplitSeq(os.Getenv("PANSOPHICAL_DECRYPT_KEY"), string(os.PathListSeparator)) {
			if p = strings.TrimSpace(p); p != "" {
				paths = append(paths, p)
			}
		}
	}
	if len(paths) == 0 {
		priv, _, err := session.DefaultRecordingKeyPaths()
		if err != nil {
			return nil, nil //nolint:nilerr // no home folder: no default key
		}
		if _, err := os.Stat(priv); err == nil {
			paths = append(paths, priv)
		}
		rotated, _ := filepath.Glob(filepath.Join(filepath.Dir(priv), "recording-*.key"))
		slices.Sort(rotated)
		paths = append(paths, rotated...)
	}
	var keys []*vault.PrivateKey
	for _, p := range paths {
		k, err := vault.ReadPrivateKeyFile(p)
		if err != nil {
			return nil, fmt.Errorf("recording key: %w", err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// decryptionKeyFor returns the key for the recording in dir: the one it
// names, else the first key found (opening then names the key needed),
// else nil.
func decryptionKeyFor(paths []string, dir string) (*vault.PrivateKey, error) {
	keys, err := decryptionKeys(paths)
	if err != nil {
		return nil, err
	}
	id, _, _ := session.IsEncrypted(dir)
	return vault.Pick(keys, id), nil
}

// openForReading opens a recording, decrypting it if it is encrypted.
func openForReading(dir string, keyPaths []string) (*session.Recording, error) {
	var priv *vault.PrivateKey
	if _, enc, err := session.IsEncrypted(dir); err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	} else if enc {
		if priv, err = decryptionKeyFor(keyPaths, dir); err != nil {
			return nil, err
		}
	}
	return session.Open(dir, priv) //nolint:wrapcheck // descriptive
}

func verify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keyPath := fs.String("key", "", "trusted public key, PEM (default ~/.pansophical/keys/default.pub)")
	var decryptKey listFlag
	fs.Var(&decryptKey, "decrypt-key", decryptKeyHelp)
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
	rec, err := openForReading(dir, decryptKey)
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	trusted, err := trustedKeys(*keyPath)
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	rep, blobs, err := rec.Verify(adr.VerifyOptions{TrustedKeys: trusted})
	if err != nil {
		errorf(stderr, "verify: %v", err)
		return exitUsage
	}
	res := verifyResult{Session: dir, Report: rep, Blobs: blobs, Encrypted: rec.KeyID}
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

func trustedKeys(path string) (map[string]adr.PublicKey, error) {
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
	return map[string]adr.PublicKey{pub.KeyID(): pub}, nil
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
	if r.Encrypted != "" {
		fmt.Fprintf(&b, "  encrypted to recording key %s\n", r.Encrypted)
	}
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
	var decryptKey listFlag
	fs.Var(&decryptKey, "decrypt-key", decryptKeyHelp)
	index := fs.Bool("index", false, "also write index.html in the recordings folder, an offline page linking every report")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	dir, err := outDir(*out)
	if err != nil {
		errorf(stderr, "sessions: %v", err)
		return exitUsage
	}
	if *index {
		path, err := buildIndex(dir, decryptKey, time.Now())
		if err != nil {
			errorf(stderr, "sessions: %v", err)
			return exitUsage
		}
		_, err = fmt.Fprintln(stdout, indexSummary(path))
		return boolCode(err == nil)
	}
	keys, err := decryptionKeys(decryptKey)
	if err != nil {
		errorf(stderr, "sessions: %v", err)
		return exitUsage
	}
	infos, err := session.List(dir, keys...)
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
			if in.EndReason == adr.EndEndedUnexpectedly {
				sealed = "yes (ended unexpectedly)"
			}
		}
		cmd := in.Command
		switch {
		case in.Locked:
			cmd = "(encrypted; pass --decrypt-key to see more)"
			sealed = "?"
		case in.Problem != "":
			cmd = "(" + in.Problem + ")"
		}
		if in.Abandoned {
			sealed = "ended unexpectedly (not sealed)"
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

// decryptCommand writes a plain copy of an encrypted recording.
func decryptCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("decrypt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	to := fs.String("to", "", "new folder for the plain copy (required)")
	var decryptKey listFlag
	fs.Var(&decryptKey, "decrypt-key", decryptKeyHelp)
	out := fs.String("out", "", "folder for recordings, used when SESSION is a name")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 || *to == "" {
		errorf(stderr, "decrypt: give one recording and --to FOLDER\n%s", usage)
		return exitUsage
	}
	dir, err := sessionDir(fs.Arg(0), *out)
	if err != nil {
		errorf(stderr, "decrypt: %v", err)
		return exitUsage
	}
	rec, err := openForReading(dir, decryptKey)
	if err != nil {
		errorf(stderr, "decrypt: %v", err)
		return exitUsage
	}
	if !rec.Encrypted() {
		errorf(stderr, "decrypt: %s is not encrypted", dir)
		return exitUsage
	}
	problems, err := rec.Decrypt(*to)
	for _, p := range problems {
		errorf(stderr, "decrypt: problem: %s", p)
	}
	if err != nil {
		errorf(stderr, "decrypt: %v", err)
		return exitInvalid
	}
	errorf(stderr, "warning: %s holds the recording unencrypted; protect or delete it when done", *to)
	if _, err := fmt.Fprintf(stdout, "wrote a plain copy of %s to %s\n", filepath.Base(dir), *to); err != nil {
		return exitInvalid
	}
	if len(problems) > 0 {
		return exitInvalid
	}
	return exitOK
}
