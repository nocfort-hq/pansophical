// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestAutomaticReports(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", "")
	t.Setenv("PANSOPHICAL_DECRYPT_KEY", "")
	out := filepath.Join(home, "sessions")

	// An encrypted recording of an agent that makes calls gets summary.html,
	// never report.html, and the summary holds no credential or content.
	up := mockUpstream(t)
	t.Setenv("OPENAI_BASE_URL", up.URL+"/v1")
	t.Setenv("ANTHROPIC_BASE_URL", up.URL)
	t.Setenv("OLLAMA_HOST", strings.TrimPrefix(up.URL, "http://"))
	t.Setenv("PANSOPHICAL_TEST_AGENT", "1")
	var stderr bytes.Buffer
	if code := run([]string{"record", "--out", out, "--", os.Args[0], "--api-key", fakeOpenAIKey}, io.Discard, &stderr); code != 7 { // the test agent exits 7
		t.Fatalf("record = %d:\n%s", code, stderr.String())
	}
	t.Setenv("PANSOPHICAL_TEST_AGENT", "")
	dir := listSessions(t, out)[0].Dir
	if !exists(filepath.Join(dir, summaryReportFile)) || exists(filepath.Join(dir, fullReportFile)) {
		t.Errorf("encrypted recording: want summary.html only\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "summary: ") {
		t.Errorf("no summary notice:\n%s", stderr.String())
	}
	assertNoSecret(t, dir, fakeOpenAIKey)
	summary, _ := os.ReadFile(filepath.Join(dir, summaryReportFile)) //nolint:gosec // test
	if !bytes.Contains(summary, []byte("Summary: the timeline")) || bytes.Contains(summary, []byte("masked (")) {
		t.Error("summary.html is not a summary")
	}
	recs, err := openTestRecording(t, dir).Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		for _, b := range r.Blobs {
			if bytes.Contains(summary, []byte(b.Hash)) {
				t.Errorf("summary.html holds the content hash %s", b.Hash)
			}
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, summaryReportFile)); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("summary.html mode: %v %v", fi, err)
	}

	// A plain recording gets the full report.
	plain, _ := recordQuiet(t, out, "--no-encrypt")
	if !exists(filepath.Join(plain, fullReportFile)) || exists(filepath.Join(plain, summaryReportFile)) {
		t.Error("plain recording: want report.html only")
	}

	// --no-report writes neither.
	none, _ := recordQuiet(t, out, "--no-report")
	if exists(filepath.Join(none, fullReportFile)) || exists(filepath.Join(none, summaryReportFile)) {
		t.Error("--no-report wrote a report")
	}

	// A machine with only the public key writes no summary, and says why.
	keys := filepath.Join(home, "team-keys")
	if code := run([]string{"keygen", "--recording", "--dir", keys}, io.Discard, io.Discard); code != exitOK {
		t.Fatal("keygen failed")
	}
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", filepath.Join(keys, "recording.pub"))
	team, stderrTeam := recordQuiet(t, out)
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", "")
	if exists(filepath.Join(team, summaryReportFile)) || !strings.Contains(stderrTeam, "no summary: recording key") {
		t.Errorf("public-key-only recording:\n%s", stderrTeam)
	}

	// The full report of an encrypted recording needs its key and is written
	// to the current folder, not the session folder.
	cwd := t.TempDir()
	t.Chdir(cwd)
	var e bytes.Buffer
	if code := run([]string{"report", team}, io.Discard, &e); code != exitUsage {
		t.Errorf("report without the key = %d:\n%s", code, e.String())
	}
	e.Reset()
	if code := run([]string{"report", "--decrypt-key", filepath.Join(keys, "recording.key"), team}, io.Discard, &e); code != exitOK {
		t.Fatalf("report with the key = %d:\n%s", code, e.String())
	}
	name := filepath.Base(team)
	if !exists(filepath.Join(cwd, name+"-report.html")) || exists(filepath.Join(team, fullReportFile)) {
		t.Error("encrypted full report not in the current folder")
	}
	if !strings.Contains(e.String(), "unencrypted") {
		t.Errorf("no warning about the unencrypted copy:\n%s", e.String())
	}
	e.Reset()
	if code := run([]string{"report", "--redact", "--decrypt-key", filepath.Join(keys, "recording.key"), team}, io.Discard, &e); code != exitOK {
		t.Fatalf("report --redact = %d:\n%s", code, e.String())
	}
	if !exists(filepath.Join(cwd, name+"-report-redacted.html")) {
		t.Error("redacted report not in the current folder")
	}

	// --to writes where asked; a damaged recording exits 1 and still reports.
	to := filepath.Join(cwd, "x.html")
	if code := run([]string{"report", "--to", to, plain}, io.Discard, &e); code != exitOK || !exists(to) {
		t.Errorf("report --to = %d", code)
	}
	parts, _ := filepath.Glob(filepath.Join(plain, "*.jsonl*"))
	if len(parts) == 0 {
		t.Fatal("no part files")
	}
	if err := os.WriteFile(parts[len(parts)-1], []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Reset()
	if code := run([]string{"report", "--to", to, plain}, io.Discard, &e); code != exitInvalid {
		t.Errorf("damaged recording = %d:\n%s", code, e.String())
	}

	// Usage errors.
	for _, args := range [][]string{{"report"}, {"report", "a", "b"}, {"report", filepath.Join(home, "nope")}} {
		if code := run(args, io.Discard, io.Discard); code != exitUsage {
			t.Errorf("%v = %d", args, code)
		}
	}
}

func TestBrowserCommand(t *testing.T) {
	odd := `/tmp/a b; rm -rf ~ $(x).html`
	for _, goos := range []string{"darwin", "windows", "linux"} {
		argv, err := browserCommand(goos, odd)
		if err != nil || argv[len(argv)-1] != odd {
			t.Errorf("%s: %v %v", goos, argv, err)
		}
	}
	if _, err := browserCommand("plan9", odd); err == nil {
		t.Error("plan9 accepted")
	}
}
