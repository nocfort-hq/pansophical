// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// killedProxy runs `pansophical proxy` as its own process, sends it one
// call, then kills it (SIGKILL on Unix, TerminateProcess on Windows), as an
// out-of-memory kill would. It returns the session the proxy was writing.
func killedProxy(t *testing.T, home, out, upstream string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "proxy", "--listen", "127.0.0.1:0", "--upstream", upstream, "--provider", "openai", "--out", out) //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), "PANSOPHICAL_TEST_CLI=1", "PANSOPHICAL_HOME="+home)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	base, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("proxy did not start: %v %s", err, stderr.String())
	}
	if status, _ := post(t, strings.TrimSpace(base)+"/chat/completions", `{"model":"gpt-test","messages":[]}`, nil); status != 200 {
		t.Fatalf("call through the proxy: %d", status)
	}
	// The recorder writes asynchronously; wait until the call is on disk.
	// Sessions started in the same second sort by their random suffix, so
	// look for the open one rather than the newest.
	infos := waitFor(t, func() []session.Info {
		for _, in := range listSessions(t, out) {
			if !in.Sealed && in.Records >= 3 { // start, process_start, model_call
				return []session.Info{in}
			}
		}
		return nil
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	return infos[0].Dir
}

func waitFor[T any](t *testing.T, f func() []T) []T {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if v := f(); v != nil {
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out")
	return nil
}

func TestKilledProxyIsSealedOnNextStart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	dead := killedProxy(t, home, out, up.URL+"/v1")
	name := filepath.Base(dead)

	infos := listSessions(t, out)
	if !infos[0].Abandoned || infos[0].Sealed {
		t.Fatalf("killed session = %+v", infos[0])
	}
	var list bytes.Buffer
	if code := run([]string{"sessions", "--out", out}, &list, os.Stderr); code != exitOK || !strings.Contains(list.String(), "ended unexpectedly (not sealed)") {
		t.Errorf("sessions = %d:\n%s", code, list.String())
	}

	// The next start seals it in the background and still serves at once.
	_, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out)
	if code := stop(); code != 0 {
		t.Fatalf("second proxy exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "sealed "+name+": ended unexpectedly after record ") {
		t.Fatalf("no sealing message:\n%s", stderr.String())
	}
	r := openTestRecording(t, dead)
	rep, _, err := r.Verify(adr.VerifyOptions{})
	if err != nil || !rep.Intact() || !rep.Sealed || rep.EndReason != adr.EndEndedUnexpectedly {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	recs, _ := r.Records()
	var types []string
	for _, rec := range recs {
		types = append(types, rec.Type)
	}
	if !slices.Contains(types, "pansophical.model_call") || !slices.Contains(types, session.TypeRecovered) {
		t.Errorf("records = %v", types)
	}
	if _, err := os.Stat(filepath.Join(dead, summaryReportFile)); err != nil {
		t.Errorf("no summary for the sealed session: %v", err)
	}
	list.Reset()
	if code := run([]string{"sessions", "--out", out}, &list, os.Stderr); code != exitOK || !strings.Contains(list.String(), "yes (ended unexpectedly)") {
		t.Errorf("sessions after sealing:\n%s", list.String())
	}
}

func TestSealCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	dead := killedProxy(t, home, out, up.URL+"/v1")
	name := filepath.Base(dead)

	// Without the recording private key (a sidecar), the next start cannot
	// seal the encrypted session and says where to do it.
	keys := filepath.Join(home, "keys")
	moved := filepath.Join(t.TempDir(), "recording.key")
	if err := os.Rename(filepath.Join(keys, "recording.key"), moved); err != nil {
		t.Fatal(err)
	}
	_, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out)
	stop()
	if !strings.Contains(stderr.String(), name+" ended unexpectedly; seal it where recording.key is: pansophical seal "+name) {
		t.Fatalf("no notice:\n%s", stderr.String())
	}

	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"seal"}, exitUsage, "usage:"},
		{[]string{"seal", "--out", out, "no-such-session"}, exitUsage, "no recording"},
		{[]string{"seal", "--out", out, name}, exitUsage, "encrypted"},
		{[]string{"seal", "--out", out, "--decrypt-key", moved, "--no-report", name}, exitOK, "sealed " + name + ": ended unexpectedly"},
		{[]string{"seal", "--out", out, "--decrypt-key", moved, name}, exitOK, "already sealed"},
	} {
		var o, e bytes.Buffer
		code := run(tc.args, &o, &e)
		if code != tc.code || !strings.Contains(o.String()+e.String(), tc.want) {
			t.Errorf("%v = %d, want %d with %q:\n%s%s", tc.args, code, tc.code, tc.want, o.String(), e.String())
		}
	}
	var vout bytes.Buffer
	if code := run([]string{"verify", "--decrypt-key", moved, dead}, &vout, os.Stderr); code != exitOK {
		t.Errorf("verify after seal = %d:\n%s", code, vout.String())
	}
}

func TestSealCommandRefusesLiveAndUnlockedSessions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	_, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out, "--no-encrypt")
	live := listSessions(t, out)[0].Name
	var e bytes.Buffer
	if code := run([]string{"seal", "--out", out, live}, os.Stdout, &e); code != exitInvalid || !strings.Contains(e.String(), "still being recorded") {
		t.Errorf("seal live = %d: %s", code, e.String())
	}
	if code := stop(); code != 0 {
		t.Fatalf("proxy exit %d: %s", code, stderr.String())
	}

	// A session from before locks existed, left unsealed.
	dead := killedProxy(t, home, out, up.URL+"/v1")
	if err := os.Remove(filepath.Join(dead, session.LockFile)); err != nil {
		t.Fatal(err)
	}
	e.Reset()
	if code := run([]string{"seal", "--out", out, filepath.Base(dead)}, os.Stdout, &e); code != exitInvalid || !strings.Contains(e.String(), "--force") {
		t.Errorf("seal without lock = %d: %s", code, e.String())
	}
	if code := run([]string{"seal", "--out", out, "--force", "--no-report", filepath.Base(dead)}, os.Stdout, os.Stderr); code != exitOK {
		t.Errorf("seal --force = %d", code)
	}
}
