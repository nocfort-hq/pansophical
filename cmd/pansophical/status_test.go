// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
)

func TestInitMakesKeysOnceAndNeverReplacesThem(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_OUT", "")
	out := filepath.Join(home, "rec")

	var stdout bytes.Buffer
	if code := run([]string{"init", "--out", out}, &stdout, io.Discard); code != exitOK {
		t.Fatalf("init exit %d:\n%s", code, stdout.String())
	}
	first := stdout.String()
	for _, want := range []string{"made    signing key hybrid:", "made    recording key mlkem1024p384:", "BACK UP recording.key", "ok      recordings folder " + out, "pansophical doctor --", "nocfort.com/pansophical/docs/quickstart/"} {
		if !strings.Contains(first, want) {
			t.Errorf("first init lacks %q:\n%s", want, first)
		}
	}
	priv, rpriv := keyFiles(t)
	before := [2][]byte{readTestFile(t, priv), readTestFile(t, rpriv)}

	stdout.Reset()
	if code := run([]string{"init", "--out", out}, &stdout, io.Discard); code != exitOK {
		t.Fatalf("second init exit %d", code)
	}
	if strings.Contains(stdout.String(), "made ") || !strings.Contains(stdout.String(), "ok      signing key") || !strings.Contains(stdout.String(), "ok      recording key") {
		t.Errorf("second init:\n%s", stdout.String())
	}
	if !bytes.Equal(before[0], readTestFile(t, priv)) || !bytes.Equal(before[1], readTestFile(t, rpriv)) {
		t.Error("init changed an existing key")
	}
}

func TestInitNoEncryptAndBadFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	var stdout bytes.Buffer
	if code := run([]string{"init", "--no-encrypt", "--out", filepath.Join(home, "rec")}, &stdout, io.Discard); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "skipped recording key") {
		t.Errorf("output:\n%s", stdout.String())
	}
	if _, rpriv := keyFiles(t); fileExists(rpriv) {
		t.Error("--no-encrypt made a recording key")
	}
	file := filepath.Join(home, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if code := run([]string{"init", "--no-encrypt", "--out", file}, &stdout, io.Discard); code != exitUsage || !strings.Contains(stdout.String(), "FAIL    recordings folder") {
		t.Errorf("init on a file: exit %d\n%s", code, stdout.String())
	}
}

func TestInitRunsDoctorWithCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_TEST_QUIET_CHILD", "1")
	var stdout bytes.Buffer
	run([]string{"init", "--no-encrypt", "--out", filepath.Join(home, "rec"), "--", os.Args[0]}, &stdout, io.Discard)
	t.Setenv("PANSOPHICAL_TEST_QUIET_CHILD", "")
	if !strings.Contains(stdout.String(), "Checking your app with doctor") {
		t.Errorf("doctor did not run:\n%s", stdout.String())
	}
}

func TestStatusShowsStoppedSession(t *testing.T) {
	out := t.TempDir()
	dir := filepath.Join(out, "20261201-101500-deadbeef")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A lock file nobody holds: the writer died before sealing.
	if err := os.WriteFile(filepath.Join(dir, "session.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st := session.Status{
		Version: session.StatusVersion, Mode: "proxy", Agent: "support-bot", PID: 4242, Listen: "127.0.0.1:8080",
		Started: time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC), Updated: time.Date(2026, 12, 1, 10, 20, 0, 0, time.UTC),
		Records: 12, Bytes: 3 << 20, QueueUsed: 3, QueueLimit: 1024, Encrypted: true,
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, session.StatusFile), b, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	if code := run([]string{"status", "--out", out}, &stdout, io.Discard); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"20261201-101500-deadbeef", "stopped, not sealed", "proxy", "support-bot", "4242", "3.0 MiB", "3/1024", "yes", "pansophical seal 20261201-101500-deadbeef"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	if code := run([]string{"status", "--out", out, "--json"}, &stdout, io.Discard); code != exitOK {
		t.Fatalf("--json exit %d", code)
	}
	var got struct {
		Status     int         `json:"status"`
		Recordings []statusRow `json:"recordings"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != session.StatusVersion || len(got.Recordings) != 1 || got.Recordings[0].State != "stopped, not sealed" || got.Recordings[0].Records != 12 || got.Recordings[0].Stale {
		t.Errorf("--json = %+v", got)
	}

	if code := run([]string{"status", "--json", "--watch", "--out", out}, io.Discard, io.Discard); code != exitUsage {
		t.Errorf("--json --watch exit %d, want %d", code, exitUsage)
	}
}

func TestStatusEmpty(t *testing.T) {
	out := filepath.Join(t.TempDir(), "none")
	var stdout bytes.Buffer
	if code := run([]string{"status", "--out", out}, &stdout, io.Discard); code != exitOK || !strings.Contains(stdout.String(), "nothing is recording") {
		t.Errorf("exit %d: %s", code, stdout.String())
	}
}

func TestSessionsIndex(t *testing.T) {
	home := t.TempDir()
	out := filepath.Join(home, "rec")
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_OUT", "")
	t.Setenv("PANSOPHICAL_TEST_QUIET_CHILD", "1")
	record := func(args ...string) {
		t.Helper()
		var stderr bytes.Buffer
		if code := run(append([]string{"record", "--out", out}, args...), io.Discard, &stderr); code != 0 {
			t.Fatalf("record exit %d:\n%s", code, stderr.String())
		}
		time.Sleep(1100 * time.Millisecond) // session names have one-second resolution
	}
	record("--no-encrypt", "--", os.Args[0], "<b>bold</b>")
	record("--no-encrypt", "--", os.Args[0], "second")
	record("--", os.Args[0], "encrypted")
	t.Setenv("PANSOPHICAL_TEST_QUIET_CHILD", "")

	infos := listSessions(t, out)
	if len(infos) != 3 {
		t.Fatalf("sessions: %+v", infos)
	}
	// Change one byte in the middle recording so its check fails.
	broken := infos[1]
	parts, err := session.PartFiles(broken.Dir)
	if err != nil {
		t.Fatal(err)
	}
	data := readTestFile(t, parts[0])
	i := bytes.Index(data, []byte("second"))
	if i < 0 {
		t.Fatal("argument not found in the part file")
	}
	data[i] = 'S'
	if err := os.WriteFile(parts[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
	// A machine without the recording key.
	t.Setenv("PANSOPHICAL_HOME", t.TempDir())

	var stdout bytes.Buffer
	if code := run([]string{"sessions", "--out", out, "--index"}, &stdout, io.Discard); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	page := string(readTestFile(t, filepath.Join(out, indexFile)))
	for _, want := range []string{
		"&lt;b&gt;bold&lt;/b&gt;",
		"broken: changed or damaged",
		"encrypted; key not on this machine",
		infos[0].Name + "/summary.html",
		infos[2].Name + "/report.html",
		strings.ReplaceAll(indexCSP, "'", "&#39;"),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index lacks %q", want)
		}
	}
	if strings.Contains(page, "<b>bold</b>") || strings.Contains(page, "<script") {
		t.Error("index is not escaped or runs script")
	}
	if !strings.Contains(stdout.String(), "wrote "+filepath.Join(out, indexFile)) {
		t.Errorf("output: %s", stdout.String())
	}
}

func keyFiles(t *testing.T) (signing, recording string) {
	t.Helper()
	priv, _, err := session.DefaultKeyPaths()
	if err != nil {
		t.Fatal(err)
	}
	rpriv, _, err := session.DefaultRecordingKeyPaths()
	if err != nil {
		t.Fatal(err)
	}
	return priv, rpriv
}

// readTestFile reads a file the test made, through its folder's root.
func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// TestWriteIndexBrowserFixture writes index.html for the browser check in
// test/browser, with names that try to inject markup. It runs only when
// PANSOPHICAL_BROWSER_FIXTURES names a folder.
func TestWriteIndexBrowserFixture(t *testing.T) {
	dir := os.Getenv("PANSOPHICAL_BROWSER_FIXTURES")
	if dir == "" {
		t.Skip("PANSOPHICAL_BROWSER_FIXTURES not set")
	}
	evil := `"><img src=x onerror="window.__injected=true"><script>window.__injected=true</script>`
	rows := []indexRow{
		{Name: "20261205-101500-1a2b3c4d", Started: "2026-12-05 10:15:00", Agent: "support-bot", Command: "python agent.py " + evil, Records: 42, Size: "1.2 MiB", State: "intact and sealed", Class: "ok", Link: "20261205-101500-1a2b3c4d/report.html", LinkText: "report"},
		{Name: "20261205-091500-5e6f7a8b", Started: "2026-12-05 09:15:00", Agent: evil, Records: 7, Size: "88.0 KiB", State: "broken: changed or damaged", Class: "bad", Link: "javascript:window.__injected=true", LinkText: "summary"},
		{Name: "20261205-081500-9c0d1e2f", Started: "2026-12-05 08:15:00", Agent: "-", Records: 0, Size: "4.0 KiB", State: "encrypted; key not on this machine", Class: "muted", LinkText: "pansophical report 20261205-081500-9c0d1e2f"},
	}
	var buf bytes.Buffer
	if err := indexTmpl.Execute(&buf, indexData{CSP: indexCSP, Out: "/home/test/.pansophical/sessions" + evil, Generated: "2026-12-05 10:20:00", Version: "test", Rows: rows}); err != nil {
		t.Fatal(err)
	}
	if err := writeIndex(dir, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
}
