// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/recorder"
)

// The overhead budget (decision note 0010, section 7). CI runs it on every
// pull request with PANSOPHICAL_BENCH=1 and fails above 20 ms p99 added or
// 256 MiB peak memory; scripts/bench.sh runs it on a quiet machine against
// the plan's real target (5 ms p99).

const benchKinds = "chat stream"

// benchAgent is what `record` runs in the benchmark: it times each call
// made directly to the upstream and through record's forwarder, in turn,
// and writes the times to PANSOPHICAL_BENCH_OUT.
func benchAgent() int {
	n, _ := strconv.Atoi(os.Getenv("PANSOPHICAL_BENCH_N"))
	up := os.Getenv("PANSOPHICAL_BENCH_DIRECT")
	urls := map[string][2]string{
		"chat":   {up + "/v1/chat/completions", os.Getenv("OPENAI_BASE_URL") + "/chat/completions"},
		"stream": {up + "/v1/messages", os.Getenv("ANTHROPIC_BASE_URL") + "/v1/messages"},
	}
	bodies := map[string]string{
		"chat":   `{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`,
		"stream": `{"model":"claude-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 4}}
	call := func(url, body string) (time.Duration, error) {
		start := time.Now()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
		if err != nil {
			return 0, err //nolint:wrapcheck // test
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return 0, err //nolint:wrapcheck // test
		}
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err == nil && resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("%s: status %d", url, resp.StatusCode)
		}
		return time.Since(start), err
	}
	times := map[string][]int64{}
	for i := -benchWarmup; i < n; i++ {
		for _, kind := range strings.Fields(benchKinds) {
			order := []int{0, 1}
			if i%2 != 0 {
				order = []int{1, 0}
			}
			for _, via := range order {
				d, err := call(urls[kind][via], bodies[kind])
				if err != nil {
					fmt.Fprintf(os.Stderr, "bench agent: call %d, %s via %d: %v\n", i, kind, via, err)
					return 9
				}
				if i >= 0 {
					key := kind + []string{"_direct", "_through"}[via]
					times[key] = append(times[key], int64(d))
				}
			}
		}
	}
	data, err := json.Marshal(times)
	if err == nil {
		err = writeIn(os.Getenv("PANSOPHICAL_BENCH_OUT"), benchFile, data)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench agent:", err)
		return 9
	}
	return 0
}

// benchFile is where benchAgent writes its times, in PANSOPHICAL_BENCH_OUT.
const benchFile = "bench.json"

// benchWarmup is how many calls of each kind benchAgent makes, each way,
// before it starts timing.
const benchWarmup = 20

func writeIn(dir, name string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err //nolint:wrapcheck // test
	}
	defer func() { _ = root.Close() }()
	return root.WriteFile(name, data, 0o600) //nolint:wrapcheck // test
}

func percentile(ns []int64, p float64) time.Duration {
	s := slices.Clone(ns)
	slices.Sort(s)
	return time.Duration(s[max(0, int(math.Ceil(p*float64(len(s))))-1)])
}

// normalDiskQueue is a queue that holds every call benchAgent sends through
// record (its warm-up calls included), so on a normal disk none is dropped.
func normalDiskQueue(calls int) int {
	return max(recorder.DefaultQueueSize, len(strings.Fields(benchKinds))*(calls+benchWarmup)+64)
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

// peakMemory samples this process's memory (the supervisor runs here)
// until stop is closed and returns the largest value seen.
func peakMemory(stop <-chan struct{}) <-chan uint64 {
	peak := make(chan uint64, 1)
	go func() {
		samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
		var most uint64
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			metrics.Read(samples)
			most = max(most, samples[0].Value.Uint64()-samples[1].Value.Uint64())
			select {
			case <-stop:
				peak <- most
				return
			case <-tick.C:
			}
		}
	}()
	return peak
}

type benchRun struct {
	times  map[string][]int64
	peak   uint64
	stderr string
}

// runBench runs `record` around benchAgent. With a slow disk, every part
// write takes 200 ms until the agent is done, so the recorder's queue is
// held full for most of the run. On a normal disk the queue is made big
// enough for every call the agent makes: the agent sends calls back to back,
// faster than the recorder signs and writes them (about 2,000 a second, against
// about 1,300 on the maintainer's Mac), so with the default queue the burst alone
// would overflow it. The copies then wait and are written before record
// exits, and a gap on a normal disk means a call was really lost.
func runBench(t *testing.T, calls int, slow bool) benchRun {
	t.Helper()
	home := t.TempDir()
	up := mockUpstream(t)
	result := filepath.Join(home, benchFile)
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_OUT", "")
	t.Setenv("OPENAI_BASE_URL", up.URL+"/v1")
	t.Setenv("ANTHROPIC_BASE_URL", up.URL)
	t.Setenv("PANSOPHICAL_TEST_AGENT", "bench")
	t.Setenv("PANSOPHICAL_BENCH_N", strconv.Itoa(calls))
	t.Setenv("PANSOPHICAL_BENCH_DIRECT", up.URL)
	t.Setenv("PANSOPHICAL_BENCH_OUT", home)

	var agentDone atomic.Bool
	if slow {
		disk := useTestDisk(t)
		disk.delay.Store(int64(200 * time.Millisecond))
		if 2*calls <= recorder.DefaultQueueSize { // a short run must still fill the queue
			testHooks.queueSize = calls / 2
		}
		go func() { // the disk speeds up once the agent is done, so closing is quick
			for !agentDone.Load() {
				if _, err := os.Stat(result); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			disk.delay.Store(0)
		}()
	}
	stop := make(chan struct{})
	peak := peakMemory(stop)
	var stderr bytes.Buffer
	args := []string{"record", "--out", filepath.Join(home, "sessions"), "--no-report", "--no-otel"}
	if !slow {
		args = append(args, "--queue-size", strconv.Itoa(normalDiskQueue(calls)))
	}
	code := run(append(args, "--", os.Args[0]), io.Discard, &stderr)
	agentDone.Store(true)
	close(stop)
	if code != 0 {
		t.Fatalf("record exit %d:\n%s", code, stderr.String())
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(benchFile)
	if err != nil {
		t.Fatal(err)
	}
	run := benchRun{times: map[string][]int64{}, peak: <-peak, stderr: stderr.String()}
	if err := json.Unmarshal(data, &run.times); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestOverheadBudget(t *testing.T) {
	if os.Getenv("PANSOPHICAL_BENCH") != "1" {
		t.Skip("set PANSOPHICAL_BENCH=1 (CI job overhead, scripts/bench.sh)")
	}
	calls := envInt("PANSOPHICAL_BENCH_N", 1000)
	p99Limit := time.Duration(envInt("PANSOPHICAL_BENCH_P99_MS", 20)) * time.Millisecond
	memLimitMB := float64(envInt("PANSOPHICAL_BENCH_MEM_MB", 256))

	for _, tc := range []struct {
		name string
		slow bool
	}{{"normal disk", false}, {"slow disk, queue full", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := runBench(t, calls, tc.slow)
			for _, kind := range strings.Fields(benchKinds) {
				d, th := r.times[kind+"_direct"], r.times[kind+"_through"]
				if len(d) != calls || len(th) != calls {
					t.Fatalf("%s: %d direct and %d through times, want %d", kind, len(d), len(th), calls)
				}
				var added [3]time.Duration
				for i, p := range []float64{0.50, 0.95, 0.99} {
					added[i] = percentile(th, p) - percentile(d, p)
				}
				t.Logf("%-6s %d calls: added p50 %v, p95 %v, p99 %v (direct p99 %v)", kind, calls,
					added[0].Round(time.Microsecond), added[1].Round(time.Microsecond), added[2].Round(time.Microsecond),
					percentile(d, 0.99).Round(time.Microsecond))
				if added[2] > p99Limit {
					t.Errorf("%s: p99 added %v, budget %v", kind, added[2], p99Limit)
				}
			}
			peakMB := float64(r.peak) / (1 << 20)
			t.Logf("peak memory %.1f MiB", peakMB)
			for line := range strings.Lines(r.stderr) {
				if strings.Contains(line, "could not be recorded") {
					t.Logf("%s", strings.TrimSpace(line)) // the recorder fell behind: by design, a gap
				}
			}
			if peakMB > memLimitMB {
				t.Errorf("peak memory %.1f MiB, budget %.0f MiB", peakMB, memLimitMB)
			}
			if tc.slow && !strings.Contains(r.stderr, "could not be recorded") {
				t.Errorf("the queue never filled on the slow disk:\n%s", r.stderr)
			}
			if !tc.slow && strings.Contains(r.stderr, "could not be recorded") {
				t.Errorf("calls were lost on a normal disk with a queue big enough for all of them; every call must be recorded:\n%s", r.stderr)
			}
		})
	}
}
