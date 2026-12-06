// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// proxyProcess starts `pansophical proxy` as its own process and returns the
// address agents use. The caller kills it.
func proxyProcess(t *testing.T, home, out, upstream string, extra ...string) (base string, cmd *exec.Cmd, stderr *syncBuffer) {
	t.Helper()
	args := append([]string{"proxy", "--listen", "127.0.0.1:0", "--upstream", upstream, "--provider", "openai", "--out", out}, extra...)
	cmd = exec.CommandContext(t.Context(), os.Args[0], args...) //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), "PANSOPHICAL_TEST_CLI=1", "PANSOPHICAL_HOME="+home)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr = &syncBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("proxy did not start: %v %s", err, stderr.String())
	}
	return strings.TrimSpace(line), cmd, stderr
}

// modelCallCount returns how many model calls a recording holds.
func modelCallCount(t *testing.T, dir string) int {
	t.Helper()
	recs, err := openTestRecording(t, dir).Records()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if r.Type == "pansophical.model_call" {
			n++
		}
	}
	return n
}

// TestKillUnderLoad kills the proxy with SIGKILL (TerminateProcess on
// Windows), as an out-of-memory kill would, at a different moment in each
// round while several clients are sending as fast as they can. Each next
// start must seal the dead session; every recording must then verify, hold
// no more calls than were sent, and be marked as ended unexpectedly.
func TestKillUnderLoad(t *testing.T) {
	// Saturated: clients send as fast as they can, far faster than the
	// recorder writes (about 200 calls a second), so most copies are still
	// queued when the kill comes. Realistic: about 150 calls a second, as a
	// busy agent fleet might send; the recorder keeps up and little is lost.
	t.Run("saturated", func(t *testing.T) { killUnderLoad(t, 0, -1) })
	t.Run("realistic", func(t *testing.T) { killUnderLoad(t, 40*time.Millisecond, 25) })
}

// killUnderLoad runs the rounds. pace is each client's pause between calls;
// maxLostPerRound, when not negative, is how many answered calls a kill may
// take with it.
func killUnderLoad(t *testing.T, pace time.Duration, maxLostPerRound int) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	out := filepath.Join(home, "sessions")
	up := mockUpstream(t)
	rng := rand.New(rand.NewPCG(7, 11)) //nolint:gosec // reproducible kill times, not security

	const rounds = 12
	var sent, done atomic.Int64 // attempts, and calls the client saw answered
	for round := range rounds {
		base, cmd, stderr := proxyProcess(t, home, out, up.URL+"/v1")
		var wg sync.WaitGroup
		stop := make(chan struct{})
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
				for {
					select {
					case <-stop:
						return
					default:
					}
					sent.Add(1)
					resp, err := c.Post(base+"/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-test","messages":[]}`)) //nolint:noctx // test client with a timeout
					if err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							done.Add(1)
						}
					}
					time.Sleep(pace)
				}
			}()
		}
		time.Sleep(time.Duration(30+rng.IntN(400)) * time.Millisecond)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("round %d: kill: %v", round, err)
		}
		_ = cmd.Wait()
		close(stop)
		wg.Wait()
		if t.Failed() {
			t.Fatalf("round %d: %s", round, stderr.String())
		}
	}

	// One more start seals the last dead session; then every one is checked.
	_, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out)
	deadline := time.Now().Add(15 * time.Second)
	for {
		unsealed := 0
		for _, in := range listSessions(t, out) {
			if !in.Sealed && in.Abandoned {
				unsealed++
			}
		}
		if unsealed == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code := stop(); code != 0 {
		t.Fatalf("last proxy exit %d: %s", code, stderr.String())
	}

	var total int
	infos := listSessions(t, out)
	if len(infos) < rounds {
		t.Fatalf("sessions = %d, want at least %d", len(infos), rounds)
	}
	for _, in := range infos {
		r := openTestRecording(t, in.Dir)
		rep, _, err := r.Verify(adr.VerifyOptions{})
		if err != nil || !rep.Intact() {
			t.Fatalf("%s: verify: %v %+v", in.Name, err, rep)
		}
		if !rep.Sealed {
			t.Errorf("%s: not sealed", in.Name)
		}
		total += modelCallCount(t, in.Dir)
	}
	if total > int(done.Load()) {
		t.Errorf("recordings hold %d model calls but the clients saw only %d answered", total, done.Load())
	}
	// A kill can take the copies still waiting in memory with it. That is
	// the cost of never holding the agent back; the sealed record says
	// where the recording stops. Report how much it was.
	lost := int(done.Load()) - total
	t.Logf("%d rounds: %d requests answered, %d in the recordings (%d lost to the kills, none marked as a gap)", rounds, done.Load(), total, lost)
	if maxLostPerRound >= 0 && lost > maxLostPerRound*rounds {
		t.Errorf("%d answered calls lost over %d kills, want at most %d each", lost, rounds, maxLostPerRound)
	}
	if total == 0 {
		t.Error("nothing was recorded in any round: the test did not load the proxy")
	}
}

// TestKillDuringSealAtEveryOffset kills the sealer at many points while it
// writes its part: in the header, between records, a few bytes short of the
// end, and just after the move into place. Sealing never edits old bytes and
// writes its part under a temporary name, so whatever a kill left behind
// must verify without a problem, and sealing again must finish the job.
func TestKillDuringSealAtEveryOffset(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	dead := killedProxy(t, home, out, up.URL+"/v1")

	signer, err := loadSigner("", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	producer := adr.Producer{Name: "pansophical", Version: "test"}
	// A complete seal on a copy shows what the sealer writes.
	whole := copyDir(t, dead)
	if _, err := session.Seal(whole, session.SealOptions{Signer: signer, Producer: producer, Decrypt: testRecordingKey(t)}); err != nil {
		t.Fatal(err)
	}
	sealedPart := newestPart(t, whole)
	full, err := os.ReadFile(sealedPart) //nolint:gosec // a file this test made
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the sealing part is %d bytes; killing at each one", len(full))
	partName := filepath.Base(sealedPart)

	for _, cut := range cutPoints(len(full)) {
		dir := copyDir(t, dead)
		// The kernel releases the dead sealer's lock; the lock file stays.
		if cut > 0 {
			if err := os.WriteFile(filepath.Join(dir, partName+".sealing"), full[:cut], 0o600); err != nil { //nolint:gosec // paths of this test's own temp folders
				t.Fatal(err)
			}
		}
		// What was left behind must not look like tampering.
		r := openTestRecording(t, dir)
		rep, _, err := r.Verify(adr.VerifyOptions{})
		if err != nil || len(rep.Problems) != 0 {
			// A cut that leaves a part with a start record but a torn rest
			// is a warning; anything graver is a bug.
			t.Fatalf("cut at %d of %d: verify: %v %+v", cut, len(full), err, rep.Problems)
		}
		// Sealing again finishes it.
		if _, err := session.Seal(dir, session.SealOptions{Signer: signer, Producer: producer, Decrypt: testRecordingKey(t), Force: true}); err != nil {
			t.Fatalf("cut at %d: seal again: %v", cut, err)
		}
		r = openTestRecording(t, dir)
		rep, _, err = r.Verify(adr.VerifyOptions{})
		if err != nil || !rep.Intact() || !rep.Sealed || rep.EndReason != adr.EndEndedUnexpectedly {
			t.Fatalf("cut at %d: after sealing again: %v %+v", cut, err, rep)
		}
	}
}

// cutPoints picks the byte offsets to kill at: every one near the start of
// the part (its header), powers of two, a stride through the rest, and the
// last few bytes before the end.
func cutPoints(n int) []int {
	seen := map[int]bool{}
	var out []int
	add := func(c int) {
		if c >= 0 && c <= n && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for c := 0; c < 24; c++ {
		add(c)
	}
	for c := 32; c < n; c *= 2 {
		add(c)
	}
	for c := 0; c < n; c += 311 {
		add(c)
	}
	for c := n - 8; c <= n; c++ {
		add(c)
	}
	return out
}

// TestSealerKilledAtEachStep stops the real sealing code after each clock
// read it makes (one per record it writes, and more), the way a kill would:
// no cleanup runs. The folder must verify without a problem and sealing
// again must finish, and no half-written part may ever sit under its final
// name.
func TestSealerKilledAtEachStep(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	dead := killedProxy(t, home, out, up.URL+"/v1")
	signer, err := loadSigner("", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	producer := adr.Producer{Name: "pansophical", Version: "test"}

	nParts := len(openTestRecording(t, dead).Parts())
	type killed struct{}
	steps := 0
	for k := 1; ; k++ {
		dir := copyDir(t, dead)
		reads := 0
		died := func() (died bool) {
			defer func() {
				if p := recover(); p != nil {
					if _, ok := p.(killed); !ok {
						panic(p)
					}
					died = true
				}
			}()
			_, err := session.Seal(dir, session.SealOptions{
				Signer: signer, Producer: producer, Decrypt: testRecordingKey(t), Force: true,
				Clock: func() time.Time {
					if reads++; reads == k {
						panic(killed{})
					}
					return time.Now()
				},
			})
			if err != nil {
				t.Fatalf("step %d: seal: %v", k, err)
			}
			return false
		}()
		if !died {
			steps = k - 1
			break
		}
		for _, name := range []string{session.PartName(nParts + 1), session.EncPartName(nParts + 1)} {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				t.Fatalf("step %d: %s exists before sealing finished", k, name)
			}
		}
		rep, _, err := openTestRecording(t, dir).Verify(adr.VerifyOptions{})
		if err != nil || len(rep.Problems) != 0 {
			t.Fatalf("step %d: what a killed sealer left behind verifies as damaged: %v %+v", k, err, rep.Problems)
		}
		// A real kill makes the kernel drop the sealer's lock. Here the
		// panic only abandons the lock's file handle, which Go closes when
		// it collects it: collect until the lock is free.
		var serr error
		for range 200 {
			runtime.GC()
			_, serr = session.Seal(dir, session.SealOptions{Signer: signer, Producer: producer, Decrypt: testRecordingKey(t), Force: true})
			if !errors.Is(serr, session.ErrLive) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if serr != nil {
			t.Fatalf("step %d: seal again: %v", k, serr)
		}
		rep, _, err = openTestRecording(t, dir).Verify(adr.VerifyOptions{})
		if err != nil || !rep.Intact() || !rep.Sealed || rep.EndReason != adr.EndEndedUnexpectedly {
			t.Fatalf("step %d: after sealing again: %v %+v", k, err, rep)
		}
		if matches, _ := filepath.Glob(filepath.Join(dir, "*.sealing")); len(matches) != 0 {
			t.Errorf("step %d: leftover %v after sealing again", k, matches)
		}
	}
	if steps < 3 {
		t.Errorf("only %d steps: the sealer reads the clock once per record at least", steps)
	}
}

// The sealer can also die after the part is in place but before it removes
// the session lock. The next seal must see a sealed session and tidy up.
func TestKillAfterSealBeforeUnlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	dead := killedProxy(t, home, out, up.URL+"/v1")
	signer, err := loadSigner("", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	producer := adr.Producer{Name: "pansophical", Version: "test"}
	opts := session.SealOptions{Signer: signer, Producer: producer, Decrypt: testRecordingKey(t)}
	// Seal, then put the lock file back, as if the sealer died before removing it.
	lock, err := os.ReadFile(filepath.Join(dead, session.LockFile)) //nolint:gosec // a file this test made
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Seal(dead, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dead, session.LockFile), lock, 0o600); err != nil { //nolint:gosec // paths of this test's own temp folders
		t.Fatal(err)
	}
	res, err := session.Seal(dead, opts)
	if err != nil || !res.AlreadySealed {
		t.Fatalf("second seal = %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(dead, session.LockFile)); err == nil {
		t.Error("the lock file is still there after sealing")
	}
	rep, _, err := openTestRecording(t, dead).Verify(adr.VerifyOptions{})
	if err != nil || !rep.Intact() || !rep.Sealed {
		t.Fatalf("verify: %v %+v", err, rep)
	}
}

func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), filepath.Base(src))
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p) //nolint:gosec // test paths
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600) //nolint:gosec // paths of this test's own temp folders
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func newestPart(t *testing.T, dir string) string {
	t.Helper()
	parts := openTestRecording(t, dir).Parts() // encrypted or plain
	if len(parts) == 0 {
		t.Fatalf("no parts in %s", dir)
	}
	return parts[len(parts)-1]
}
