// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
	"github.com/nocfort-hq/pansophical/report"
)

// File names of the reports written into a session folder (decision 0009).
const (
	fullReportFile    = "report.html"
	summaryReportFile = "summary.html"
)

func reportCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "folder for recordings, used when SESSION is a name")
	to := fs.String("to", "", "file to write (default: report.html in the session folder; for an encrypted recording NAME-report.html in the current folder)")
	redact := fs.Bool("redact", false, "write a copy that is safe to share: payloads masked, hashes kept")
	keyPath := fs.String("key", "", "trusted public key, PEM (default ~/.pansophical/keys/default.pub)")
	var decryptKey listFlag
	fs.Var(&decryptKey, "decrypt-key", decryptKeyHelp)
	open := fs.Bool("open", false, "open the report in the system browser")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		errorf(stderr, "report: give one recording (folder or name)\n%s", usage)
		return exitUsage
	}
	dir, err := sessionDir(fs.Arg(0), *out)
	if err != nil {
		errorf(stderr, "report: %v", err)
		return exitUsage
	}
	rec, err := openForReading(dir, decryptKey)
	if err != nil {
		errorf(stderr, "report: %v", err)
		return exitUsage
	}
	trusted, err := trustedKeys(*keyPath)
	if err != nil {
		errorf(stderr, "report: %v", err)
		return exitUsage
	}
	mode := report.Full
	if *redact {
		mode = report.Redacted
	}
	dest := *to
	if dest == "" {
		dest = defaultReportPath(rec, mode)
	}
	rep, err := writeReport(rec, trusted, mode, dest)
	if err != nil {
		errorf(stderr, "report: %v", err)
		return exitUsage
	}
	switch {
	case mode == report.Full && rec.Encrypted():
		errorf(stderr, "wrote %s. It holds the recording unencrypted: protect it, and delete it when you are done", dest)
	case mode == report.Full:
		errorf(stderr, "wrote %s. It holds the agent's prompts and data; share a --redact copy instead", dest)
	default:
		errorf(stderr, "wrote %s (redacted)", dest)
	}
	if !rep.Intact() {
		errorf(stderr, "the recording failed verification; the report lists the problems at the top")
	}
	if *open {
		if err := openInBrowser(dest); err != nil {
			errorf(stderr, "report: could not open a browser: %v", err)
		}
	}
	switch {
	case !rep.Intact():
		return exitInvalid
	case !rep.Clean():
		return exitWarnings
	}
	return exitOK
}

// defaultReportPath puts a plain recording's full report in its folder. An
// encrypted recording's report, or any redacted copy, goes to the current
// folder: never a readable copy inside an encrypted session folder.
func defaultReportPath(rec *session.Recording, mode report.Mode) string {
	name := filepath.Base(rec.Dir)
	switch {
	case mode == report.Redacted:
		return name + "-report-redacted.html"
	case rec.Encrypted():
		return name + "-report.html"
	}
	return filepath.Join(rec.Dir, fullReportFile)
}

// writeReport verifies rec and writes its report to dest, replacing it
// only when the new one is complete.
func writeReport(rec *session.Recording, trusted map[string]adr.PublicKey, mode report.Mode, dest string) (*adr.Report, error) {
	rep, _, err := rec.Verify(adr.VerifyOptions{TrustedKeys: trusted})
	if err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	records, err := rec.Records()
	if err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	in := report.Input{
		Records: records,
		Verify:  rep,
		Meta: report.Meta{
			Name:           filepath.Base(rec.Dir),
			RecordingKeyID: rec.KeyID,
			Generator:      "pansophical " + version,
		},
	}
	if mode == report.Full {
		in.Blob = rec.ReadBlob
	} else {
		in.Meta.FullReportHint = "The full report: pansophical report " + filepath.Base(rec.Dir)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".report-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("write %s: %w", dest, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := report.Render(tmp, in, report.Options{Mode: mode}); err != nil {
		return nil, fmt.Errorf("write %s: %w", dest, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("write %s: %w", dest, err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("write %s: %w", dest, err)
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return nil, fmt.Errorf("write %s: %w", dest, err)
	}
	ok = true
	return rep, nil
}

// autoReport writes the report a session gets when it ends: the full report
// for a plain recording, a summary for an encrypted one (decision 0009). It
// never changes the run's exit code; failures are warnings.
func autoReport(dir string, off bool, stderr io.Writer) {
	if off {
		return
	}
	defer refreshIndex(filepath.Dir(dir), stderr)
	name := filepath.Base(dir)
	keyID, encrypted, err := session.IsEncrypted(dir)
	if err != nil {
		errorf(stderr, "warning: no report: %v", err)
		return
	}
	trusted, _ := trustedKeys("")
	if !encrypted {
		rec, err := session.Open(dir, nil)
		if err == nil {
			_, err = writeReport(rec, trusted, report.Full, filepath.Join(dir, fullReportFile))
		}
		if err != nil {
			errorf(stderr, "warning: could not write the report (%v); try: pansophical report %s", err, name)
			return
		}
		errorf(stderr, "report: %s", filepath.Join(dir, fullReportFile))
		return
	}
	priv, err := decryptionKeyFor(nil, dir)
	if err != nil || priv == nil || priv.Public().KeyID() != keyID {
		errorf(stderr, "no summary: recording key %s is not on this machine. Run pansophical report %s where recording.key is", keyID, name)
		return
	}
	rec, err := session.Open(dir, priv)
	if err == nil {
		_, err = writeReport(rec, trusted, report.Summary, filepath.Join(dir, summaryReportFile))
	}
	if err != nil {
		errorf(stderr, "warning: could not write the summary (%v)", err)
		return
	}
	errorf(stderr, "summary: %s (no prompts, outputs or tool data). Full report: pansophical report %s", filepath.Join(dir, summaryReportFile), name)
}

// browserCommand returns the system command that opens path in the default
// browser. The path is passed as one argument, never through a shell.
func browserCommand(goos, path string) ([]string, error) {
	switch goos {
	case "darwin":
		return []string{"open", path}, nil
	case "windows":
		return []string{"rundll32", "url.dll,FileProtocolHandler", path}, nil
	case "linux", "freebsd", "openbsd", "netbsd":
		return []string{"xdg-open", path}, nil
	}
	return nil, fmt.Errorf("opening a browser is not supported on %s", goos)
}

func openInBrowser(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err //nolint:wrapcheck // descriptive
	}
	argv, err := browserCommand(runtime.GOOS, abs)
	if err != nil {
		return err
	}
	// Scanner exception approved by Vignesh (4 Dec 2026): the command is one
	// of the fixed openers above and the only variable is the report path the
	// user just wrote, passed as a single argument with no shell.
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:gosec // fixed opener, report path as one argument (approved exception)
	return cmd.Start()                                                     //nolint:wrapcheck // descriptive
}
