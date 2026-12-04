// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package forwarder

import (
	"encoding/gob"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/proxy"
)

// secret is built at run time so secret scanners do not flag the fixture.
var secret = strings.Repeat("ab", 16)

// TestMain lets the test binary act as the forwarder child.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "child-") {
		os.Exit(childMain(os.Args[1]))
	}
	os.Exit(m.Run())
}

func childMain(mode string) int {
	cfg, rest, err := ReadConfig(os.Stdin)
	if err != nil {
		return 2
	}
	if mode == "child-controlled" {
		if err := ServeControlled(cfg, Listeners, os.Stdout, rest); err != nil {
			return 2
		}
		return 0
	}
	stop := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, rest)
		close(stop)
	}()
	if mode == "child-crash" {
		go func() {
			time.Sleep(50 * time.Millisecond)
			os.Exit(3)
		}()
	}
	if err := Serve(cfg, Listeners, os.Stdout, stop); err != nil {
		return 2
	}
	return 0
}

type collector struct {
	mu   sync.Mutex
	exs  []*proxy.Exchange
	lost int64
	why  []string
}

func (c *collector) sink(ex *proxy.Exchange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.exs = append(c.exs, ex)
}

func (c *collector) lostFn(_ time.Time, n int64, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lost += n
	c.why = append(c.why, reason)
}

func (c *collector) counts() (int, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.exs), c.lost
}

func upstream(t *testing.T, release <-chan struct{}) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/slow" {
			<-release
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(up.Close)
	return up
}

func start(t *testing.T, mode string, rebind bool, up string, c *collector) *Supervisor {
	t.Helper()
	s, err := Start(Options{
		Command: []string{os.Args[0], mode},
		Config:  Config{Secret: secret, OpenAI: up + "/v1", Anthropic: up, Ollama: up},
		Sink:    c.sink,
		Lost:    c.lostFn,
		Rebind:  rebind,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(addr, path string) error {
	resp, err := http.Post("http://"+addr+"/"+secret+"/openai"+path, "application/json", strings.NewReader(`{"model":"m"}`)) //nolint:noctx // test
	if err != nil {
		return err //nolint:wrapcheck // test
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}

func kill(t *testing.T, pid int) {
	t.Helper()
	p, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRestartAfterKill(t *testing.T) {
	modes := []bool{true}
	if runtime.GOOS != "windows" {
		modes = append(modes, false)
	}
	for _, rebind := range modes {
		name := "inherited"
		if rebind {
			name = "rebind"
		}
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			up := upstream(t, release)
			c := &collector{}
			s := start(t, "child-serve", rebind, up.URL, c)
			if err := call(s.MainAddr(), "/chat/completions"); err != nil {
				t.Fatal(err)
			}
			// A call in progress when the forwarder dies is recorded as lost.
			slowErr := make(chan error, 1)
			go func() { slowErr <- call(s.MainAddr(), "/slow") }()
			time.Sleep(3 * heartbeat) // let the in-flight count reach the parent
			kill(t, s.PID())
			if err := <-slowErr; err == nil {
				t.Error("the cut-off call succeeded")
			}
			close(release)
			if !rebind {
				// The socket stayed open: the next call waits for the new
				// forwarder instead of being refused.
				if err := call(s.MainAddr(), "/chat/completions"); err != nil {
					t.Errorf("call during restart: %v", err)
				}
			} else {
				waitFor(t, "a working forwarder", func() bool { return call(s.MainAddr(), "/chat/completions") == nil })
			}
			if s.Restarts() != 1 {
				t.Errorf("restarts = %d", s.Restarts())
			}
			s.Stop()
			n, lost := c.counts()
			if n < 2 || lost != 1 {
				t.Errorf("exchanges %d lost %d (%v)", n, lost, c.why)
			}
		})
	}
}

func TestCrashLoopBacksOff(t *testing.T) {
	up := upstream(t, nil)
	c := &collector{}
	s := start(t, "child-crash", false || runtime.GOOS == "windows", up.URL, c)
	time.Sleep(1500 * time.Millisecond)
	stopAt := time.Now()
	s.Stop()
	if d := time.Since(stopAt); d > 2*time.Second {
		t.Errorf("Stop took %v during a crash loop", d)
	}
	// Starts at ~0, 0.15, 0.4, 0.85, 1.6 s: delays of 100, 200, 400, 800 ms.
	if r := s.Restarts(); r < 2 || r > 5 {
		t.Errorf("restarts in 1.5 s = %d, want 2-5 with backoff", r)
	}
}

func TestStopWhileHealthy(t *testing.T) {
	up := upstream(t, nil)
	c := &collector{}
	s := start(t, "child-serve", runtime.GOOS == "windows", up.URL, c)
	for range 5 {
		if err := call(s.MainAddr(), "/chat/completions"); err != nil {
			t.Fatal(err)
		}
	}
	s.Stop()
	s.Stop() // idempotent
	if n, lost := c.counts(); n != 5 || lost != 0 || s.Restarts() != 0 {
		t.Errorf("exchanges %d lost %d restarts %d", n, lost, s.Restarts())
	}
}

func TestWriterDropsInsteadOfBlocking(t *testing.T) {
	pr, pw := io.Pipe()
	w := newWriter(pw)
	const sent = 200
	for range sent {
		w.exchange(&proxy.Exchange{Provider: "openai"})
	}
	dropped := w.dropped.Load()
	if dropped == 0 {
		t.Fatal("nothing dropped with a stalled pipe")
	}
	var got, gotDropped atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		dec := gob.NewDecoder(pr)
		for {
			var f Frame
			if dec.Decode(&f) != nil {
				return
			}
			gotDropped.Add(f.Dropped)
			if f.Ex != nil {
				got.Add(1)
			}
		}
	}()
	w.close()
	_ = pw.Close()
	<-done
	if got.Load()+gotDropped.Load() != sent {
		t.Errorf("delivered %d + dropped %d != %d", got.Load(), gotDropped.Load(), sent)
	}
}

func TestReadConfigAndBadConfig(t *testing.T) {
	if _, _, err := ReadConfig(strings.NewReader("")); err == nil {
		t.Error("empty stdin accepted")
	}
	if _, _, err := ReadConfig(strings.NewReader("{nope\n")); err == nil {
		t.Error("bad JSON accepted")
	}
	stop := make(chan struct{})
	close(stop)
	for _, cfg := range []Config{
		{Secret: secret, OpenAI: "ftp://x", Anthropic: "http://a", Ollama: "http://o"},
		{Secret: "short", OpenAI: "http://x", Anthropic: "http://a", Ollama: "http://o"},
		{Secret: secret, OpenAI: "http://x", Anthropic: "http://a", Ollama: "http://o", Addrs: []string{"0.0.0.0:0", "127.0.0.1:0"}},
	} {
		if err := Serve(cfg, BindListeners, io.Discard, stop); err == nil {
			t.Errorf("Serve accepted %+v", cfg)
		}
	}
}

// BenchmarkFrames measures what the forwarder process adds per exchange:
// encoding the copy, the pipe and decoding it in the supervisor.
func BenchmarkFrames(b *testing.B) {
	body := []byte(strings.Repeat("x", 1024))
	ex := &proxy.Exchange{
		Provider: "openai", Method: "POST", Path: "/chat/completions", Upstream: "https://api.openai.com/v1",
		ReqHeader: http.Header{"Content-Type": {"application/json"}}, ReqBody: body,
		Status: 200, RespHeader: http.Header{"Content-Type": {"application/json"}}, RespBody: body,
		Start: time.Now(), Duration: time.Second,
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		dec := gob.NewDecoder(pr)
		for {
			var f Frame
			if dec.Decode(&f) != nil {
				return
			}
		}
	}()
	enc := gob.NewEncoder(pw)
	b.SetBytes(2 * int64(len(body)))
	for b.Loop() {
		if err := enc.Encode(&Frame{Ex: ex}); err != nil {
			b.Fatal(err)
		}
	}
	_ = pw.Close()
	<-done
}

// With RequireRecord, the child refuses new calls while the parent says
// recording is broken, and passes the refusals back.
func TestRequireRecord(t *testing.T) {
	up := upstream(t, nil)
	c := &collector{}
	var healthy atomic.Bool
	healthy.Store(true)
	var mu sync.Mutex
	var refused []*proxy.Exchange
	s, err := Start(Options{
		Command: []string{os.Args[0], "child-controlled"},
		Config:  Config{Secret: secret, OpenAI: up.URL + "/v1", Anthropic: up.URL, Ollama: up.URL, RequireRecord: true},
		Sink:    c.sink,
		Lost:    c.lostFn,
		Healthy: healthy.Load,
		Refused: func(ex *proxy.Exchange) {
			mu.Lock()
			defer mu.Unlock()
			refused = append(refused, ex)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := call(s.MainAddr(), "/chat/completions"); err != nil {
		t.Fatalf("healthy call: %v", err)
	}
	healthy.Store(false)
	waitUntil(t, func() bool { return call(s.MainAddr(), "/chat/completions?k=v") != nil })
	healthy.Store(true)
	waitUntil(t, func() bool { return call(s.MainAddr(), "/chat/completions") == nil })
	s.Stop()
	mu.Lock()
	defer mu.Unlock()
	// Calls made while the child had not yet heard "up" are refused too.
	if len(refused) == 0 {
		t.Fatal("nothing refused")
	}
	for _, ex := range refused {
		if ex.Status != proxy.RefusedStatus || ex.Path != "/chat/completions" || len(ex.ReqBody) != 0 {
			t.Errorf("refused = %+v", ex)
		}
	}
	// Every call forwarded was copied (calls made before the child heard
	// "down" were forwarded and copied too).
	if n, lost := c.counts(); n < 2 || lost != 0 {
		t.Errorf("copies %d lost %d, want at least 2 and 0", n, lost)
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
