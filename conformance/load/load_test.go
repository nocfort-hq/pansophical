// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package load checks that Pansophical keeps up and keeps its promises under
// load: many sessions at once, a very large session, and a soak of hours.
// Every run ends the same way as the conformance suite (decision 0014): the
// recording must hold exactly the calls the client made, and verify must say
// intact and sealed. Timing and memory are measured and reported; the gates
// are the recording's correctness, bounded memory and no growth over time
// (decision 0016).
package load

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/conformance/scripted"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

const clientEnv = "PANSOPHICAL_LOAD_CLIENT"

var binary string

func TestMain(m *testing.M) {
	// The load client is this test binary run again by `pansophical record`.
	if os.Getenv(clientEnv) == "1" {
		os.Exit(client())
	}
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "pansophical-load-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		defer func() { _ = os.RemoveAll(dir) }()
		binary = filepath.Join(dir, "pansophical")
		if runtime.GOOS == "windows" {
			binary += ".exe"
		}
		build := exec.Command("go", "build", "-o", binary, "../../cmd/pansophical") //nolint:gosec,noctx // fixed arguments in a test
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "build pansophical:", err)
			return 2
		}
		return m.Run()
	}())
}

// ---- the client: what an agent does, as fast or as steadily as asked ----

// script is one turn: the model asks for a tool, then answers. It cycles.
var script = []scripted.Step{
	{Calls: []scripted.Call{{Name: "add", Arguments: `{"a":1,"b":2}`}}},
	{Text: "3"},
}

type clientResult struct {
	Calls      int       `json:"calls"` // calls made through the proxy
	Errors     int       `json:"errors"`
	DirectMS   []float64 `json:"direct_ms"`  // p50, p99 of calls made straight to the model
	ProxiedMS  []float64 `json:"proxied_ms"` // p50, p99 of the same calls through Pansophical
	FirstTenth float64   `json:"proxied_p99_first_tenth_ms"`
	LastTenth  float64   `json:"proxied_p99_last_tenth_ms"`
}

var callID = regexp.MustCompile(`"id":"(call_[0-9]+)"`)

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// client runs turns against LOAD_DIRECT first (the baseline), then against
// OPENAI_BASE_URL (through Pansophical), and writes LOAD_RESULT.
func client() int {
	turns := envInt("LOAD_TURNS", 10)
	bodyBytes := envInt("LOAD_BODY", 2048)
	rate, _ := strconv.ParseFloat(os.Getenv("LOAD_RATE"), 64)
	var deadline time.Time
	if v := os.Getenv("LOAD_DEADLINE"); v != "" {
		deadline, _ = time.Parse(time.RFC3339Nano, v)
	}
	hc := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: 4}}
	filler := make([]byte, bodyBytes*3/4+3)
	if _, err := rand.Read(filler); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	base := base64.StdEncoding.EncodeToString(filler)[:bodyBytes]
	var seq int
	nextFiller := func() string { // unique per call, so no two blobs are the same
		seq++
		return fmt.Sprintf("%016d", seq) + base[min(16, len(base)):]
	}

	var res clientResult
	// Baseline: straight to the model, a fixed small number of turns.
	var direct []time.Duration
	baseline := 50
	if turns > 0 {
		baseline = min(turns, 50)
	}
	for range baseline {
		d, err := turn(hc, os.Getenv("LOAD_DIRECT"), seq%2 == 1, nextFiller)
		if err != nil {
			fmt.Fprintln(os.Stderr, "direct:", err)
			res.Errors++
		}
		direct = append(direct, d...)
	}

	var proxied []time.Duration
	start := time.Now()
	for n := 0; ; n++ {
		if deadline.IsZero() && n >= turns || !deadline.IsZero() && !time.Now().Before(deadline) {
			break
		}
		if rate > 0 { // steady pace, not as fast as possible
			if at := start.Add(time.Duration(float64(n) / rate * float64(time.Second))); time.Now().Before(at) {
				time.Sleep(time.Until(at))
			}
		}
		d, err := turn(hc, os.Getenv("OPENAI_BASE_URL"), n%2 == 1, nextFiller)
		if err != nil {
			fmt.Fprintln(os.Stderr, "proxied:", err)
			res.Errors++
		}
		proxied = append(proxied, d...)
		res.Calls += len(d)
		if p := os.Getenv("LOAD_PROGRESS"); p != "" && n%20 == 0 {
			_ = os.WriteFile(p, []byte(fmt.Sprintf(`{"calls":%d,"errors":%d}`, res.Calls, res.Errors)), 0o600) //nolint:gosec // a path the test harness gave this client
		}
	}
	res.DirectMS = []float64{ms(percentile(direct, 0.5)), ms(percentile(direct, 0.99))}
	res.ProxiedMS = []float64{ms(percentile(proxied, 0.5)), ms(percentile(proxied, 0.99))}
	if k := len(proxied) / 10; k > 0 {
		res.FirstTenth, res.LastTenth = ms(percentile(proxied[:k], 0.99)), ms(percentile(proxied[len(proxied)-k:], 0.99))
	}
	b, _ := json.Marshal(res)
	if err := os.WriteFile(os.Getenv("LOAD_RESULT"), b, 0o600); err != nil { //nolint:gosec // a path the test harness gave this client
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if res.Errors > 0 {
		return 1
	}
	return 0
}

// turn is two calls: the model asks for a tool, the client answers it, the
// model gives its final answer. Streamed or not. It returns each call's time.
func turn(hc *http.Client, base string, stream bool, filler func() string) ([]time.Duration, error) {
	var times []time.Duration
	call := func(msgs []map[string]any) (string, error) {
		body, _ := json.Marshal(map[string]any{"model": "scripted", "stream": stream, "messages": msgs})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/chat/completions", bytes.NewReader(body)) //nolint:gosec // an address the test harness gave this client
		if err != nil {
			return "", fmt.Errorf("request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-load-test")
		t0 := time.Now()
		resp, err := hc.Do(req) //nolint:gosec // an address the test harness gave this client
		if err != nil {
			return "", fmt.Errorf("call: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		times = append(times, time.Since(t0))
		if err != nil {
			return "", fmt.Errorf("read: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("status %d: %.200s", resp.StatusCode, out)
		}
		return string(out), nil
	}
	user := map[string]any{"role": "user", "content": filler()}
	first, err := call([]map[string]any{user})
	if err != nil {
		return times, err
	}
	m := callID.FindStringSubmatch(first)
	if m == nil {
		return times, errors.New("the model did not ask for a tool")
	}
	_, err = call([]map[string]any{user,
		{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": m[1], "type": "function",
			"function": map[string]string{"name": "add", "arguments": `{"a":1,"b":2}`}}}},
		{"role": "tool", "tool_call_id": m[1], "content": "3"}})
	return times, err
}

func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	return s[min(int(float64(len(s))*p), len(s)-1)]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// ---- the harness ----

type config struct {
	turns    int
	body     int
	rate     float64
	duration time.Duration // soak: run this long instead of a number of turns
	sample   func(sample)  // called for each measurement while the session runs
	every    time.Duration // measurement interval
	progress string        // soak: file the client writes its running totals to
}

type sample struct {
	elapsed time.Duration
	rssKiB  int64 // pansophical processes, summed; 0 when not measured on this OS
	fds     int   // open file descriptors of those processes; 0 when not measured
	bytes   int64 // size of the recording so far
}

type outcome struct {
	client     clientResult
	modelCalls int
	toolCalls  int
	results    int
	peakKiB    int64
	bytes      int64 // size of the finished recording
	name       string
	home, out  string // PANSOPHICAL_HOME and the recordings folder of the run
}

// runSession records one client with `pansophical record` against its own
// scripted model, and checks the recording afterwards.
func runSession(t *testing.T, c config) (outcome, error) {
	t.Helper()
	home := t.TempDir()
	out := filepath.Join(home, "sessions")
	proxied := httptest.NewServer(scripted.NewCycling(script))
	defer proxied.Close()
	direct := httptest.NewServer(scripted.NewCycling(script))
	defer direct.Close()
	resultPath := filepath.Join(home, "result.json")

	exe, err := os.Executable()
	if err != nil {
		return outcome{}, fmt.Errorf("executable: %w", err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "record", "--out", out, "--no-otel", "--", exe) //nolint:gosec // the binary was built by this test
	cmd.Env = append(os.Environ(),
		"PANSOPHICAL_HOME="+home,
		"PANSOPHICAL_OUT=",
		"OPENAI_BASE_URL="+proxied.URL+"/v1",
		"LOAD_DIRECT="+direct.URL+"/v1",
		clientEnv+"=1",
		"LOAD_TURNS="+strconv.Itoa(c.turns),
		"LOAD_BODY="+strconv.Itoa(c.body),
		"LOAD_RATE="+strconv.FormatFloat(c.rate, 'f', -1, 64),
		"LOAD_RESULT="+resultPath,
		"LOAD_PROGRESS="+c.progress,
	)
	if c.duration > 0 {
		cmd.Env = append(cmd.Env, "LOAD_DEADLINE="+time.Now().Add(c.duration).Format(time.RFC3339Nano))
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Start(); err != nil {
		return outcome{}, fmt.Errorf("start record: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	o := outcome{home: home, out: out}
	started := time.Now()
	tick := time.NewTicker(cmp(c.every, 200*time.Millisecond))
	defer tick.Stop()
loop:
	for {
		select {
		case err = <-done:
			break loop
		case <-tick.C:
			rss, fds := processTree(cmd.Process.Pid)
			o.peakKiB = max(o.peakKiB, rss)
			if c.sample != nil {
				c.sample(sample{elapsed: time.Since(started), rssKiB: rss, fds: fds, bytes: dirSize(out)})
			}
		}
	}
	if err != nil {
		return o, fmt.Errorf("record failed: %w\n%s", err, tail(buf.String()))
	}
	b, err := os.ReadFile(resultPath) //nolint:gosec // a file this test made
	if err != nil {
		return o, fmt.Errorf("the client wrote no result: %w\n%s", err, tail(buf.String()))
	}
	if err := json.Unmarshal(b, &o.client); err != nil {
		return o, fmt.Errorf("result: %w", err)
	}
	o.bytes = dirSize(out)
	return o, check(home, out, &o)
}

func cmp(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func tail(s string) string {
	if len(s) > 1500 {
		return "..." + s[len(s)-1500:]
	}
	return s
}

// check opens the recording and compares it with what the client did.
func check(home, out string, o *outcome) error {
	entries, err := os.ReadDir(out)
	if err != nil {
		return fmt.Errorf("read %s: %w", out, err)
	}
	if len(entries) != 1 {
		return fmt.Errorf("want exactly one session in %s, got %d", out, len(entries))
	}
	o.name = entries[0].Name()
	var key *vault.PrivateKey
	if k, err := vault.ReadPrivateKeyFile(filepath.Join(home, "keys", "recording.key")); err == nil {
		key = k
	}
	rec, err := session.Open(filepath.Join(out, o.name), key)
	if err != nil {
		return fmt.Errorf("open recording: %w", err)
	}
	records, err := rec.Records()
	if err != nil {
		return fmt.Errorf("read recording: %w", err)
	}
	for _, r := range records {
		switch r.Type {
		case "pansophical.model_call":
			o.modelCalls++
		case "pansophical.tool_requested":
			o.toolCalls++
		case "pansophical.tool_result":
			o.results++
		}
	}
	var problems []string
	if o.client.Errors > 0 {
		problems = append(problems, fmt.Sprintf("the client saw %d errors", o.client.Errors))
	}
	if o.modelCalls != o.client.Calls {
		problems = append(problems, fmt.Sprintf("the client made %d model calls but the recording holds %d (if fewer, the recorder fell behind and dropped copies as gaps: see --queue-memory)", o.client.Calls, o.modelCalls))
	}
	if want := o.client.Calls / 2; o.toolCalls != want || o.results != want {
		problems = append(problems, fmt.Sprintf("want %d tool calls and results, recording holds %d and %d", want, o.toolCalls, o.results))
	}
	rep, _, err := rec.Verify(adr.VerifyOptions{})
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if !rep.Intact() || !rep.Sealed {
		problems = append(problems, fmt.Sprintf("verify: intact=%v sealed=%v problems=%v", rep.Intact(), rep.Sealed, rep.Problems))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// processTree sums the memory (KiB) and open files of the pansophical
// processes started by root, itself included. It reads `ps` (macOS, Linux), `lsof` (macOS)
// and /proc (Linux); on Windows it measures nothing and returns zeros.
func processTree(root int) (rssKiB int64, fds int) {
	if runtime.GOOS == "windows" {
		return 0, 0
	}
	b, err := exec.Command("ps", "-axo", "pid=,ppid=,rss=,comm=").Output() //nolint:noctx // fixed arguments in a test
	if err != nil {
		return 0, 0
	}
	type proc struct {
		pid, ppid int
		rss       int64
		comm      string
	}
	var all []proc
	children := map[int][]proc{}
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		rss, _ := strconv.ParseInt(f[2], 10, 64)
		p := proc{pid, ppid, rss, filepath.Base(strings.Join(f[3:], " "))}
		all = append(all, p)
		children[ppid] = append(children[ppid], p)
	}
	var walk func(pid int)
	walk = func(pid int) {
		for _, c := range children[pid] {
			if strings.HasPrefix(c.comm, "pansophical") {
				rssKiB += c.rss
				fds += openFiles(c.pid)
			}
			walk(c.pid)
		}
	}
	for _, p := range all {
		if p.pid == root {
			rssKiB += p.rss
			fds += openFiles(p.pid)
		}
	}
	walk(root)
	return rssKiB, fds
}

func openFiles(pid int) int {
	switch runtime.GOOS {
	case "linux":
	case "darwin":
		// macOS has no /proc: ask lsof for every pansophical process's files
		// (fixed arguments) and count the ones that belong to pid. The count
		// includes the working folder and the binary, which never change, so
		// growth is still what shows. No lsof reads 0.
		out, err := exec.Command("lsof", "-nP", "-F", "pf", "-c", "pansophical").Output() //nolint:noctx // fixed arguments in a test
		if err != nil && len(out) == 0 {
			return 0
		}
		return countLsof(string(out), pid)
	default:
		return 0
	}
	entries, err := os.ReadDir("/proc/" + strconv.Itoa(pid) + "/fd")
	if err != nil {
		return 0
	}
	return len(entries)
}

// countLsof counts the open files of pid in `lsof -F pf` output: "p<pid>"
// starts a process and each "f<fd>" line after it is one open file.
func countLsof(out string, pid int) int {
	n, mine := 0, false
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			mine = line == "p"+strconv.Itoa(pid)
		case strings.HasPrefix(line, "f") && mine:
			n++
		}
	}
	return n
}

func intEnv(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s=%q is not a number", name, v)
	}
	return n
}

// report prints lines to the test log and, when PANSOPHICAL_LOAD_OUT names a
// folder, appends them to summary.txt there (the weekly job uploads it).
func report(t *testing.T, lines ...string) {
	t.Helper()
	for _, l := range lines {
		t.Log(l)
	}
	if dir := os.Getenv("PANSOPHICAL_LOAD_OUT"); dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:gosec // a folder the caller named
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(dir, "summary.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // a folder the caller named
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		_, _ = io.WriteString(f, strings.Join(lines, "\n")+"\n")
	}
}

// ---- the tests ----

// TestLoad runs many sessions at once. The pull request job runs a few
// (PANSOPHICAL_LOAD_SESSIONS=8 by default); the weekly job runs 50.
func TestLoad(t *testing.T) {
	sessions := intEnv(t, "PANSOPHICAL_LOAD_SESSIONS", 8)
	turns := intEnv(t, "PANSOPHICAL_LOAD_TURNS", 25)
	memMiB := intEnv(t, "PANSOPHICAL_LOAD_MEM_MB", 256)
	p99MS := intEnv(t, "PANSOPHICAL_LOAD_P99_MS", 2000)

	outcomes := make([]outcome, sessions)
	errs := make([]error, sessions)
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := range sessions {
		wg.Go(func() { outcomes[i], errs[i] = runSession(t, config{turns: turns, body: 2048}) })
	}
	wg.Wait()
	elapsed := time.Since(t0)

	var calls int
	var worstP99, peak float64
	var peakKiB int64
	for i, o := range outcomes {
		if errs[i] != nil {
			t.Errorf("session %d: %v", i, errs[i])
			continue
		}
		calls += o.client.Calls
		worstP99 = max(worstP99, o.client.ProxiedMS[1])
		peakKiB = max(peakKiB, o.peakKiB)
	}
	peak = float64(peakKiB) / 1024
	report(t, fmt.Sprintf("load: %d sessions at once, %d calls each, %d calls in %s; worst session p99 %.1f ms; peak memory of one session %.0f MiB (budget %d); %s",
		sessions, turns*2, calls, elapsed.Round(time.Millisecond), worstP99, peak, memMiB, runtime.GOOS))
	if peak > float64(memMiB) {
		t.Errorf("one session used %.0f MiB, over the %d MiB budget", peak, memMiB)
	}
	if worstP99 > float64(p99MS) {
		t.Errorf("worst p99 %.1f ms is over the %d ms ceiling", worstP99, p99MS)
	}
}

// TestCheckCatchesALostCall checks the check: if the client says it made one
// more call than the recording holds, the comparison must fail.
func TestCheckCatchesALostCall(t *testing.T) {
	o, err := runSession(t, config{turns: 3, body: 256})
	if err != nil {
		t.Fatal(err)
	}
	lie := outcome{client: o.client}
	lie.client.Calls++
	if err := check(o.home, o.out, &lie); err == nil || !strings.Contains(err.Error(), "holds") {
		t.Errorf("a missing call was not found: %v", err)
	}
}

// TestLifecycle runs every step a user takes with a recording, with the
// installed binary, on every operating system the suite runs on: record
// (encrypted, signed), report, verify, the offline index, and decrypt.
func TestLifecycle(t *testing.T) {
	o, err := runSession(t, config{turns: 5, body: 512})
	if err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(o.home, "keys")
	run := func(args ...string) string {
		t.Helper()
		c := exec.CommandContext(t.Context(), binary, args...) //nolint:gosec // the binary was built by this test
		c.Env = append(os.Environ(), "PANSOPHICAL_HOME="+o.home)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("pansophical %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	dec := "--decrypt-key=" + filepath.Join(keys, "recording.key")
	pub := "--key=" + filepath.Join(keys, "default.pub")

	run("verify", "--out", o.out, pub, dec, o.name)

	report := filepath.Join(o.home, "full.html")
	run("report", "--out", o.out, pub, dec, "--to", report, o.name)
	redacted := filepath.Join(o.home, "redacted.html")
	run("report", "--out", o.out, pub, dec, "--redact", "--to", redacted, o.name)
	full, err := os.ReadFile(report) //nolint:gosec // a file this test made
	if err != nil {
		t.Fatal(err)
	}
	red, err := os.ReadFile(redacted) //nolint:gosec // a file this test made
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(full, []byte("add")) || len(red) == 0 {
		t.Errorf("the reports look empty: full %d bytes, redacted %d bytes", len(full), len(red))
	}

	run("sessions", "--out", o.out, dec, "--index")
	if _, err := os.Stat(filepath.Join(o.out, "index.html")); err != nil {
		t.Errorf("sessions --index wrote no index: %v", err)
	}

	plain := filepath.Join(o.home, "plain")
	run("decrypt", "--out", o.out, dec, "--to", plain, o.name)
	if _, err := os.Stat(filepath.Join(plain, "part-0001.jsonl")); err != nil {
		t.Errorf("decrypt wrote no readable part: %v", err)
	}
}

// TestBigSession records one session that moves PANSOPHICAL_LOAD_BYTES
// (for example 1073741824) of request bodies, and checks memory stays bounded.
func TestBigSession(t *testing.T) {
	total := intEnv(t, "PANSOPHICAL_LOAD_BYTES", 0)
	if total <= 0 {
		t.Skip("set PANSOPHICAL_LOAD_BYTES, for example 1073741824")
	}
	memMiB := intEnv(t, "PANSOPHICAL_LOAD_MEM_MB", 256)
	const body = 2 << 20 // a call carries 2 MiB of prompt; a turn is two calls
	turns := max(1, total/(2*body))
	// Paced: the recorder never blocks the agent, so a sender faster than the
	// recorder (a test loop with no thinking time) makes copies wait, up to
	// --queue-memory, and then drops them as gaps. A real agent pauses between calls.
	rate := float64(intEnv(t, "PANSOPHICAL_LOAD_RATE", 2)) // turns a second
	o, err := runSession(t, config{turns: turns, body: body, rate: rate})
	if err != nil {
		t.Fatal(err)
	}
	peak := float64(o.peakKiB) / 1024
	report(t, fmt.Sprintf("big session: %d calls carrying about %d MiB of request bodies; p99 %.1f ms (model direct %.1f ms); peak memory %.0f MiB (budget %d); %s",
		o.client.Calls, turns*2*body>>20, o.client.ProxiedMS[1], o.client.DirectMS[1], peak, memMiB, runtime.GOOS))
	if peak > float64(memMiB) {
		t.Errorf("the session used %.0f MiB, over the %d MiB budget", peak, memMiB)
	}
}

// TestSoak runs one session for PANSOPHICAL_SOAK (for example 5h, 24h) at a
// steady rate, sampling memory, open files and recording size. At the end the
// recording must be complete and verify, memory must not have grown, and no
// files may have leaked. Samples go to soak.csv in PANSOPHICAL_LOAD_OUT.
func TestSoak(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("PANSOPHICAL_SOAK"))
	if err != nil || d <= 0 {
		t.Skip("set PANSOPHICAL_SOAK, for example 30s locally, 5h in the weekly job, 24h on the Mac")
	}
	rate := float64(intEnv(t, "PANSOPHICAL_SOAK_RATE", 5)) // turns a second; two calls each
	every := time.Duration(intEnv(t, "PANSOPHICAL_SOAK_SAMPLE_S", 30)) * time.Second
	every = min(every, max(d/20, time.Second)) // a short run still gets enough samples
	dir := os.Getenv("PANSOPHICAL_LOAD_OUT")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:gosec // a folder the caller named
		t.Fatal(err)
	}
	csv, err := os.Create(filepath.Join(dir, "soak.csv")) //nolint:gosec // a folder the caller named
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = csv.Close() }()
	_, _ = io.WriteString(csv, "elapsed_s,rss_kib,open_files,recording_bytes\n")

	var samples []sample
	o, err := runSession(t, config{body: 2048, rate: rate, duration: d, every: every,
		progress: filepath.Join(dir, "progress.json"),
		sample: func(s sample) {
			samples = append(samples, s)
			_, _ = fmt.Fprintf(csv, "%d,%d,%d,%d\n", int(s.elapsed.Seconds()), s.rssKiB, s.fds, s.bytes)
		}})
	if err != nil {
		t.Fatal(err)
	}
	peak := "not measured on " + runtime.GOOS
	if o.peakKiB > 0 {
		peak = fmt.Sprintf("%.0f MiB", float64(o.peakKiB)/1024)
	}
	lines := []string{fmt.Sprintf("soak %s at %.0f turns/s: %d model calls, %d tool calls, all in the recording; p99 %.1f ms (first tenth %.1f, last tenth %.1f; model direct %.1f); recording %d MiB (%d bytes a call); peak memory %s; %s",
		d, rate, o.client.Calls, o.toolCalls, o.client.ProxiedMS[1], o.client.FirstTenth, o.client.LastTenth, o.client.DirectMS[1],
		o.bytes>>20, o.bytes/int64(max(o.client.Calls, 1)), peak, runtime.GOOS)}

	more, problems := plateau(samples)
	lines = append(lines, more...)
	for _, p := range problems {
		t.Error(p)
	}
	report(t, lines...)
}

// plateau says whether memory and open files stopped growing: it compares a
// window early in the run with the last tenth. A short run has too few samples
// to tell, and a platform that measures nothing has none.
func plateau(samples []sample) (lines, problems []string) {
	n := len(samples)
	if n < 20 || samples[0].rssKiB == 0 {
		return nil, nil
	}
	early, late := samples[n/10:n/5], samples[n-n/10:]
	er, lr := median(early, func(s sample) int64 { return s.rssKiB }), median(late, func(s sample) int64 { return s.rssKiB })
	lines = append(lines, fmt.Sprintf("soak memory: median %d MiB early, %d MiB in the last tenth", er>>10, lr>>10))
	if lr > er+er/2+20<<10 {
		problems = append(problems, fmt.Sprintf("memory grew over the run: median %d MiB early, %d MiB at the end", er>>10, lr>>10))
	}
	ef, lf := maxOf(early, func(s sample) int64 { return int64(s.fds) }), maxOf(late, func(s sample) int64 { return int64(s.fds) })
	if lf > ef+5 {
		problems = append(problems, fmt.Sprintf("open files grew over the run: at most %d early, %d at the end", ef, lf))
	}
	return lines, problems
}

// TestCountLsof checks the macOS open-file count on sample lsof output, so
// the part of the soak that only runs on a Mac cannot silently read zero.
func TestCountLsof(t *testing.T) {
	out := "p42\nfcwd\nftxt\nf3\np43\nf4\nf5\n"
	if got := countLsof(out, 42); got != 3 {
		t.Errorf("countLsof(42) = %d, want 3", got)
	}
	if got := countLsof(out, 43); got != 2 {
		t.Errorf("countLsof(43) = %d, want 2", got)
	}
	if got := countLsof("", 42); got != 0 {
		t.Errorf("countLsof(empty) = %d, want 0", got)
	}
}

// TestPlateauCatchesGrowth checks the check: steady memory passes; a slow
// leak of memory and of open files is found.
func TestPlateauCatchesGrowth(t *testing.T) {
	series := func(rss func(i int) int64, fds func(i int) int) []sample {
		var out []sample
		for i := range 100 {
			out = append(out, sample{elapsed: time.Duration(i) * time.Second, rssKiB: rss(i), fds: fds(i)})
		}
		return out
	}
	if _, p := plateau(series(func(i int) int64 { return 45<<10 + int64(i%7)<<10 }, func(int) int { return 27 })); len(p) != 0 {
		t.Errorf("steady run flagged: %v", p)
	}
	if _, p := plateau(series(func(i int) int64 { return 45<<10 + int64(i)*3<<10 }, func(int) int { return 27 })); len(p) != 1 {
		t.Errorf("a memory leak (45 MiB to 340 MiB) was not found: %v", p)
	}
	if _, p := plateau(series(func(int) int64 { return 45 << 10 }, func(i int) int { return 27 + i/4 })); len(p) != 1 {
		t.Errorf("an open-file leak was not found: %v", p)
	}
	if _, p := plateau(series(func(int) int64 { return 0 }, func(int) int { return 0 })); len(p) != 0 {
		t.Errorf("an unmeasured run was judged: %v", p)
	}
}

func median(s []sample, f func(sample) int64) int64 {
	v := make([]int64, len(s))
	for i := range s {
		v[i] = f(s[i])
	}
	slices.Sort(v)
	if len(v) == 0 {
		return 0
	}
	return v[len(v)/2]
}

func maxOf(s []sample, f func(sample) int64) int64 {
	var m int64
	for _, x := range s {
		m = max(m, f(x))
	}
	return m
}
