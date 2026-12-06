// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// A model provider that misbehaves in the ways a real one does: connections
// reset before an answer, streams cut off half way, stalls, slow answers,
// bytes that are not JSON, and errors that clear up on a retry (decision
// note 0018). The agent must see what it would have seen without
// Pansophical, every call must be in the recording (with its error), and
// the next healthy call must work.

// hardClose ends the connection with a reset, the way a crashed server or a
// dropped network path does.
func hardClose(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
}

// providerFault is one way the provider can go wrong.
type providerFault struct {
	name string
	// handler answers each request; n counts requests to this fault, from 1.
	handler func(w http.ResponseWriter, r *http.Request, n int)
	// slow is the least time a healthy-looking answer must take.
	slow time.Duration
	// cancelAfter makes the client give up after this long.
	cancelAfter time.Duration
	// wantErr: the recorded call must carry an error.
	wantErr bool
	// wantStatus is the status the recorder must have seen (0 = none).
	wantStatus int64
}

const okBody = `{"model":"gpt-test","choices":[{"index":0,"finish_reason":"stop","message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`

func providerFaults() []providerFault {
	sse := func(w http.ResponseWriter, events ...string) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
			w.(http.Flusher).Flush()
		}
	}
	chunk := `{"model":"gpt-test","choices":[{"index":0,"delta":{"content":"hel"}}]}`
	return []providerFault{
		{name: "reset before any answer", wantErr: true, handler: func(w http.ResponseWriter, _ *http.Request, _ int) { hardClose(w) }},
		{name: "stream cut off half way", wantErr: true, wantStatus: 200, handler: func(w http.ResponseWriter, _ *http.Request, _ int) {
			sse(w, chunk, chunk)
			hardClose(w)
		}},
		{name: "stream stalls then drops", wantErr: true, wantStatus: 200, handler: func(w http.ResponseWriter, _ *http.Request, _ int) {
			sse(w, chunk)
			time.Sleep(300 * time.Millisecond)
			hardClose(w)
		}},
		{name: "slow provider", slow: 1200 * time.Millisecond, wantStatus: 200, handler: func(w http.ResponseWriter, _ *http.Request, _ int) {
			time.Sleep(1200 * time.Millisecond)
			_, _ = io.WriteString(w, okBody)
		}},
		{name: "client gives up on a stalled provider", cancelAfter: 300 * time.Millisecond, wantErr: true, handler: func(_ http.ResponseWriter, r *http.Request, _ int) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}},
		{name: "answer that is not JSON", wantStatus: 200, handler: func(w http.ResponseWriter, _ *http.Request, _ int) {
			_, _ = w.Write([]byte("\x00\xff<html>bad gateway</html>\x1b[2J"))
		}},
		{name: "error that clears on retry", wantStatus: 503, handler: func(w http.ResponseWriter, _ *http.Request, n int) {
			if n == 1 {
				http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, okBody)
		}},
	}
}

// callOutcome is what a client saw: the status and bytes, or the error.
type callOutcome struct {
	status int
	body   []byte
	err    error
}

func callOnce(t *testing.T, url string, cancelAfter time.Duration) callOutcome {
	t.Helper()
	ctx := t.Context()
	if cancelAfter > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cancelAfter)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"gpt-test","stream":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return callOutcome{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return callOutcome{status: resp.StatusCode, body: b, err: err}
}

func TestProviderFaults(t *testing.T) {
	for _, f := range providerFaults() {
		t.Run(f.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("PANSOPHICAL_HOME", home)
			out := filepath.Join(home, "sessions")

			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				f.handler(w, r, int(hits.Add(1)))
			}))
			defer up.Close()

			// What the agent sees with no Pansophical in the way.
			direct := callOnce(t, up.URL+"/v1/chat/completions", f.cancelAfter)
			hits.Store(0)

			base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out)
			start := time.Now()
			via := callOnce(t, base+"/chat/completions", f.cancelAfter)
			took := time.Since(start)

			// The agent sees the same thing, give or take the 502 the proxy
			// must send when it has no answer to relay.
			switch {
			case direct.err != nil && direct.status == 0:
				if via.err == nil && via.status != http.StatusBadGateway {
					t.Errorf("direct call failed (%v) but the proxied call got status %d", direct.err, via.status)
				}
			default:
				if via.status != direct.status {
					t.Errorf("status via proxy = %d, direct = %d (via err %v)", via.status, direct.status, via.err)
				}
				if (via.err == nil) != (direct.err == nil) {
					t.Errorf("read error via proxy = %v, direct = %v", via.err, direct.err)
				}
				// A TCP reset makes Windows drop bytes the receiver has not
				// read yet, so after a reset what arrives is a prefix of
				// what was sent, and how long a prefix depends on timing.
				// Elsewhere the bytes match exactly.
				switch {
				case bytes.Equal(via.body, direct.body):
				case runtime.GOOS == "windows" && direct.err != nil && bytes.HasPrefix(direct.body, via.body):
				default:
					t.Errorf("bytes via proxy = %q, direct = %q", via.body, direct.body)
				}
			}
			if f.slow > 0 && (took < f.slow || took > f.slow+time.Second) {
				t.Errorf("slow call took %v, want %v plus well under a second", took, f.slow)
			}

			// The next call goes through. (The "error that clears" fault is
			// healthy on its second request.)
			if f.name == "error that clears on retry" {
				if again := callOnce(t, base+"/chat/completions", 0); again.status != 200 {
					t.Errorf("retry status = %d", again.status)
				}
			}

			if code := stop(); code != 0 {
				t.Fatalf("proxy exit %d: %s", code, stderr.String())
			}
			infos := listSessions(t, out)
			if len(infos) != 1 {
				t.Fatalf("sessions = %d", len(infos))
			}
			r := openTestRecording(t, infos[0].Dir)
			rep, _, err := r.Verify(adr.VerifyOptions{})
			if err != nil || !rep.Intact() || !rep.Sealed {
				t.Fatalf("verify: %v %+v", err, rep)
			}
			recs, err := r.Records()
			if err != nil {
				t.Fatal(err)
			}
			var calls []callBody
			for _, rec := range recs {
				if rec.Type != "pansophical.model_call" {
					continue
				}
				var b callBody
				if err := json.Unmarshal(rec.Body, &b); err != nil {
					t.Fatal(err)
				}
				calls = append(calls, b)
			}
			want := 1
			if f.name == "error that clears on retry" {
				want = 2
			}
			if len(calls) != want {
				t.Fatalf("model calls recorded = %d, want %d", len(calls), want)
			}
			first := calls[0]
			if f.wantErr && first.Error == "" {
				t.Errorf("the recorded call has no error: %+v", first)
			}
			if f.wantStatus == 200 && f.wantErr && strings.Contains(first.Error, "client") {
				t.Errorf("a stream the provider cut off is recorded as the client's doing: %q", first.Error)
			}
			if !f.wantErr && first.Error != "" {
				t.Errorf("the recorded call has an unexpected error %q", first.Error)
			}
			if first.Status != f.wantStatus {
				t.Errorf("recorded status = %d, want %d", first.Status, f.wantStatus)
			}
			if f.slow > 0 && time.Duration(first.LatencyMS)*time.Millisecond < f.slow-100*time.Millisecond {
				t.Errorf("recorded latency %d ms, want at least %v", first.LatencyMS, f.slow)
			}
			if want == 2 && calls[1].Error != "" {
				t.Errorf("the retry was recorded with an error: %+v", calls[1])
			}
		})
	}
}

// With nothing listening at the provider's address, the agent gets a clean
// failure and the recording says so.
func TestProviderDown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	out := filepath.Join(home, "sessions")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String() + "/v1"
	_ = l.Close()

	direct := callOnce(t, dead+"/chat/completions", 0)
	if direct.err == nil {
		t.Fatal("a closed port answered")
	}
	base, stop, stderr := startProxy(t, "--upstream", dead, "--provider", "openai", "--out", out)
	via := callOnce(t, base+"/chat/completions", 0)
	if via.err != nil || via.status != http.StatusBadGateway {
		t.Errorf("via proxy = %+v, want a 502", via)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	_, recs := sessionRecords(t, out)
	var found bool
	for _, rec := range recs {
		if rec.Type != "pansophical.model_call" {
			continue
		}
		var b callBody
		if err := json.Unmarshal(rec.Body, &b); err != nil {
			t.Fatal(err)
		}
		found = true
		if b.Error == "" {
			t.Errorf("no error recorded for a provider that is down: %+v", b)
		}
	}
	if !found {
		t.Error("the failed call is not in the recording")
	}
}

// callBody is the part of a model call record these tests read.
type callBody struct {
	Status    int64  `json:"status"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error"`
}
