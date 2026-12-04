// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// testDisk stands in for the disk under the part files (decision note
// 0010, section 6): it can be full, or slow.
type testDisk struct {
	full     atomic.Bool
	delay    atomic.Int64 // per write, in nanoseconds
	writes   atomic.Int64 // whole writes taken
	failures atomic.Int64 // writes refused while full
}

var errTestDiskFull = errors.New("no space left on device (test disk)")

type testDiskWriter struct {
	d *testDisk
	w io.Writer
}

func (w testDiskWriter) Write(p []byte) (int, error) {
	if d := w.d.delay.Load(); d > 0 {
		time.Sleep(time.Duration(d))
	}
	if w.d.full.Load() {
		// A full disk can take part of a write before it fails.
		n, _ := w.w.Write(p[:len(p)/2])
		w.d.failures.Add(1)
		return n, errTestDiskFull
	}
	w.d.writes.Add(1)
	return w.w.Write(p) //nolint:wrapcheck // test
}

// useTestDisk puts every part file of recordings opened from now on in
// this test on a test disk.
func useTestDisk(t *testing.T) *testDisk {
	t.Helper()
	d := &testDisk{}
	testHooks.wrapPart = func(w io.Writer) io.Writer { return testDiskWriter{d: d, w: w} }
	t.Cleanup(func() { testHooks.wrapPart, testHooks.queueSize = nil, 0 })
	return d
}

func healthOf(t *testing.T, base string) healthReply {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var h healthReply
	if err := json.UnmarshalRead(resp.Body, &h); err != nil {
		t.Fatal(err)
	}
	return h
}

func waitRecording(t *testing.T, base, state string) {
	t.Helper()
	waitFor(t, func() []bool {
		if healthOf(t, base).Recording == state {
			return []bool{true}
		}
		return nil
	})
}

// waitWrites waits until the test disk has taken n more whole writes.
func waitWrites(t *testing.T, d *testDisk, from, n int64) {
	t.Helper()
	waitFor(t, func() []bool {
		if d.writes.Load() >= from+n {
			return []bool{true}
		}
		return nil
	})
}

// waitFailures waits until the test disk has refused n writes: each copy
// the recorder tries to write while the disk is full fails at least once.
func waitFailures(t *testing.T, d *testDisk, n int64) {
	t.Helper()
	waitFor(t, func() []bool {
		if d.failures.Load() >= n {
			return []bool{true}
		}
		return nil
	})
}

const chatBody = `{"model":"gpt-test","messages":[]}`

// verifyOnly opens the one session in out and checks that it is intact and
// sealed, with no warning but gaps and torn ends of retired parts.
func verifyOnly(t *testing.T, out string) (*adr.Report, []adr.Record) {
	t.Helper()
	infos := listSessions(t, out)
	if len(infos) != 1 {
		t.Fatalf("sessions: %+v", infos)
	}
	r := openTestRecording(t, infos[0].Dir)
	rep, _, err := r.Verify(adr.VerifyOptions{})
	if err != nil || !rep.Intact() || !rep.Sealed {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	for _, w := range rep.Warnings {
		if !slices.Contains([]string{adr.WarnGap, adr.WarnTornLine, adr.WarnKeysFromFile, session.CodeTornFrame}, w.Code) {
			t.Errorf("warning %s: %s", w.Code, w.Message)
		}
	}
	recs, err := r.Records()
	if err != nil {
		t.Fatal(err)
	}
	return rep, recs
}

func countType(recs []adr.Record, typ string) int {
	n := 0
	for _, r := range recs {
		if r.Type == typ {
			n++
		}
	}
	return n
}

// A full disk never fails the agent's calls: they are forwarded, and the
// lost copies become one gap once there is room again.
func TestDiskFull(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{{"encrypted", nil}, {"plain", []string{"--no-encrypt"}}} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("PANSOPHICAL_HOME", home)
			up := mockUpstream(t)
			out := filepath.Join(home, "sessions")
			disk := useTestDisk(t)
			base, stop, stderr := startProxy(t, append([]string{"--upstream", up.URL + "/v1", "--provider", "openai", "--out", out, "--no-report"}, tc.args...)...)

			before := disk.writes.Load()
			if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
				t.Fatalf("call before the disk filled: %d", status)
			}
			waitWrites(t, disk, before, 1)
			disk.full.Store(true)
			for i := range 5 {
				if status, body := post(t, base+"/chat/completions", chatBody, nil); status != 200 || !strings.Contains(body, `"content":"ok"`) {
					t.Fatalf("call %d on a full disk: %d %s", i, status, body)
				}
			}
			waitFailures(t, disk, 5)
			waitRecording(t, base, "degraded")
			disk.full.Store(false)
			waitRecording(t, base, "ok") // the gap is written without waiting for a call
			if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
				t.Fatalf("call after space returned: %d", status)
			}
			if code := stop(); code != 0 {
				t.Fatalf("proxy exit %d: %s", code, stderr.String())
			}
			rep, recs := verifyOnly(t, out)
			if len(rep.Gaps) != 1 || rep.Gaps[0].Dropped != 5 || !strings.Contains(rep.Gaps[0].Reason, "no space left") {
				t.Errorf("gaps = %+v", rep.Gaps)
			}
			if n := countType(recs, "pansophical.model_call"); n != 2 {
				t.Errorf("model calls recorded = %d, want 2", n)
			}
			if !strings.Contains(stderr.String(), "5 model call(s) or span(s) could not be recorded") {
				t.Errorf("no warning about the lost copies:\n%s", stderr.String())
			}
		})
	}
}

// With --require-record a full disk stops new calls with a 503 instead,
// and calls go through again once there is room.
func TestDiskFullRequireRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	disk := useTestDisk(t)
	base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out, "--no-report", "--require-record")

	before := disk.writes.Load()
	if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
		t.Fatalf("first call: %d", status)
	}
	waitWrites(t, disk, before, 1)
	disk.full.Store(true)
	// Forwarded: nothing showed yet that recording was broken.
	if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
		t.Fatalf("call as the disk filled: %d", status)
	}
	waitRecording(t, base, "degraded")
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/chat/completions", strings.NewReader(chatBody))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" ||
		resp.Header.Get("X-Pansophical-Refused") != "require-record" || !strings.Contains(string(body), "--require-record") {
		t.Fatalf("call on a full disk = %d %v %s", resp.StatusCode, resp.Header, body)
	}
	waitFailures(t, disk, 2) // the forwarded call's copy and the refusal record
	disk.full.Store(false)
	waitRecording(t, base, "ok")
	if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
		t.Fatalf("call after space returned: %d", status)
	}
	if code := stop(); code != 0 {
		t.Fatalf("proxy exit %d: %s", code, stderr.String())
	}
	rep, recs := verifyOnly(t, out)
	// The forwarded call's copy and the refusal record were both lost.
	if len(rep.Gaps) != 1 || rep.Gaps[0].Dropped != 2 {
		t.Errorf("gaps = %+v", rep.Gaps)
	}
	if n := countType(recs, "pansophical.model_call"); n != 2 {
		t.Errorf("model calls recorded = %d, want 2", n)
	}
}

// A slow disk does not slow the agent's calls: when the recorder's queue
// is full, copies are dropped and counted instead.
func TestSlowDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	disk := useTestDisk(t)
	testHooks.queueSize = 4
	base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out, "--no-report", "--no-encrypt")

	const writeDelay, calls = 200 * time.Millisecond, 20
	disk.delay.Store(int64(writeDelay))
	var slowest time.Duration
	for range calls {
		start := time.Now()
		if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
			t.Fatalf("call on a slow disk: %d", status)
		}
		slowest = max(slowest, time.Since(start))
	}
	// A call that waited for even one write would take writeDelay.
	if slowest >= writeDelay*3/4 {
		t.Errorf("slowest call took %v on a disk that takes %v per write", slowest, writeDelay)
	}
	waitRecording(t, base, "degraded")
	disk.delay.Store(0)
	if code := stop(); code != 0 {
		t.Fatalf("proxy exit %d: %s", code, stderr.String())
	}
	rep, recs := verifyOnly(t, out)
	var dropped int64
	for _, g := range rep.Gaps {
		dropped += g.Dropped
		if !strings.Contains(g.Reason, "queue full") {
			t.Errorf("gap reason %q", g.Reason)
		}
	}
	got := countType(recs, "pansophical.model_call")
	if dropped == 0 || int64(got)+dropped != calls {
		t.Errorf("recorded %d and dropped %d of %d calls", got, dropped, calls)
	}
	if !strings.Contains(stderr.String(), "could not be recorded") {
		t.Errorf("no warning about dropped copies:\n%s", stderr.String())
	}
}

// TestDiskFullTmpfs fills a real file system: CI mounts a 4 MiB tmpfs and
// names it in PANSOPHICAL_TMPFS (Linux job "disk-full"). It is skipped
// elsewhere.
func TestDiskFullTmpfs(t *testing.T) {
	mnt := os.Getenv("PANSOPHICAL_TMPFS")
	if mnt == "" {
		t.Skip("set PANSOPHICAL_TMPFS to an empty, small tmpfs mount")
	}
	home := t.TempDir() // keys stay on the normal disk
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	root, err := os.OpenRoot(mnt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.RemoveAll("sessions"); _ = root.Close() })
	out := filepath.Join(mnt, "sessions")
	base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out, "--no-report")
	if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
		t.Fatalf("first call: %d", status)
	}
	waitFor(t, func() []bool {
		if in := listSessions(t, out); len(in) == 1 && in[0].Records >= 3 {
			return []bool{true}
		}
		return nil
	})

	fillDisk(t, root, "filler")
	for i := range 20 {
		if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
			t.Fatalf("call %d on a full disk: %d", i, status)
		}
	}
	waitRecording(t, base, "degraded")
	if err := root.Remove("filler"); err != nil {
		t.Fatal(err)
	}
	waitRecording(t, base, "ok")
	if status, _ := post(t, base+"/chat/completions", chatBody, nil); status != 200 {
		t.Fatalf("call after space returned: %d", status)
	}
	if code := stop(); code != 0 {
		t.Fatalf("proxy exit %d: %s", code, stderr.String())
	}
	rep, recs := verifyOnly(t, out)
	var dropped int64
	for _, g := range rep.Gaps {
		dropped += g.Dropped
	}
	got := countType(recs, "pansophical.model_call")
	if dropped == 0 || int64(got)+dropped != 22 {
		t.Errorf("recorded %d and lost %d of 22 calls; gaps %+v", got, dropped, rep.Gaps)
	}
}

// fillDisk writes name in root until the file system is full.
func fillDisk(t *testing.T, root *os.Root, name string) {
	t.Helper()
	f, err := root.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	chunk := make([]byte, 64<<10)
	for {
		if _, err := f.Write(chunk); err != nil {
			break
		}
	}
	for { // the last bytes
		if _, err := f.Write(chunk[:1]); err != nil {
			return
		}
	}
}
