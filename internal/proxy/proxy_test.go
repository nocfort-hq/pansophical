// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// secret is a fixed path secret for tests (the real one is random).
var secret = strings.Repeat("ab", 16)

type sink struct {
	mu  sync.Mutex
	got []*Exchange
	ch  chan *Exchange
}

func newSink() *sink { return &sink{ch: make(chan *Exchange, 16)} }

func (s *sink) add(ex *Exchange) {
	s.mu.Lock()
	s.got = append(s.got, ex)
	s.mu.Unlock()
	s.ch <- ex
}

func (s *sink) next(t *testing.T) *Exchange {
	t.Helper()
	select {
	case ex := <-s.ch:
		return ex
	case <-time.After(5 * time.Second):
		t.Fatal("no exchange recorded")
		return nil
	}
}

func setup(t *testing.T, upstream http.Handler, opts Options) (*httptest.Server, *sink, *httptest.Server) {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	u, err := url.Parse(up.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	s := newSink()
	opts.Sink = s.add
	if opts.Single == nil {
		opts.Secret = secret
		opts.Routes = map[string]Route{"openai": {Provider: "openai", Upstream: u}}
	} else {
		opts.Single.Upstream = u
	}
	h, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(h)
	t.Cleanup(px.Close)
	return px, s, up
}

// do sends a request and fails the test on transport errors. hdr is name, value pairs.
func do(t *testing.T, method, target string, body io.Reader, hdr ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestTransparentNonStream(t *testing.T) {
	reqBody := []byte(`{"model":"m","messages":[{"role":"user","content":"hi é"}]}`)
	respBody := []byte("{\"id\":\"x\",\n \"choices\":[]}  ")
	var gotPath, gotAuth, gotHost, gotXFF string
	var gotBody []byte
	px, s, up := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotHost, gotXFF = r.URL.RequestURI(), r.Header.Get("Authorization"), r.Host, r.Header.Get("X-Forwarded-For")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("X-Request-Id", "req_1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}), Options{})

	resp := do(t, http.MethodPost, px.URL+"/"+secret+"/openai/chat/completions?x=1", bytes.NewReader(reqBody),
		"Authorization", "Bearer sk-test-not-a-real-key-000000000")
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if !bytes.Equal(body, respBody) {
		t.Errorf("agent got %q, want %q", body, respBody)
	}
	if resp.Header.Get("X-Request-Id") != "req_1" {
		t.Errorf("response header lost")
	}
	if gotPath != "/v1/chat/completions?x=1" {
		t.Errorf("upstream path = %q", gotPath)
	}
	if !bytes.Equal(gotBody, reqBody) {
		t.Errorf("upstream got %q", gotBody)
	}
	if gotAuth != "Bearer sk-test-not-a-real-key-000000000" {
		t.Errorf("Authorization not forwarded unchanged: %q", gotAuth)
	}
	if gotHost != strings.TrimPrefix(up.URL, "http://") {
		t.Errorf("Host = %q", gotHost)
	}
	if gotXFF != "" {
		t.Errorf("proxy added X-Forwarded-For %q", gotXFF)
	}
	ex := s.next(t)
	if ex.Provider != "openai" || ex.Path != "/chat/completions?x=1" || ex.Status != 200 || ex.Err != "" {
		t.Errorf("exchange = %+v", ex)
	}
	if !bytes.Equal(ex.ReqBody, reqBody) || !bytes.Equal(ex.RespBody, respBody) {
		t.Errorf("captured bodies differ")
	}
}

func TestStreamReachesAgentBeforeUpstreamFinishes(t *testing.T) {
	release := make(chan struct{})
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}), Options{})

	resp := do(t, http.MethodPost, px.URL+"/"+secret+"/openai/chat/completions", strings.NewReader(`{"stream":true}`))
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("first line = %q, %v", line, err)
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if string(rest) != "\ndata: second\n\n" {
		t.Errorf("rest = %q", rest)
	}
	ex := s.next(t)
	if string(ex.RespBody) != "data: first\n\ndata: second\n\n" {
		t.Errorf("captured %q", ex.RespBody)
	}
}

func TestErrorsPassThrough(t *testing.T) {
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/limited") {
			w.Header().Set("Retry-After", "7")
			http.Error(w, `{"error":"rate"}`, http.StatusTooManyRequests)
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}), Options{})
	for path, want := range map[string]int{"/limited": 429, "/broken": 500} {
		resp := do(t, http.MethodGet, px.URL+"/"+secret+"/openai"+path, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, resp.StatusCode, want)
		}
		if want == 429 && resp.Header.Get("Retry-After") != "7" {
			t.Errorf("Retry-After lost")
		}
		if ex := s.next(t); ex.Status != want {
			t.Errorf("recorded status %d", ex.Status)
		}
	}
}

func TestUpstreamDown(t *testing.T) {
	s := newSink()
	dead, _ := url.Parse("http://127.0.0.1:1")
	h, err := New(Options{Secret: secret, Routes: map[string]Route{"openai": {Provider: "openai", Upstream: dead}}, Sink: s.add})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(h)
	defer px.Close()
	resp := do(t, http.MethodGet, px.URL+"/"+secret+"/openai/models", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if ex := s.next(t); ex.Err == "" || ex.Status != 0 {
		t.Errorf("exchange = %+v", ex)
	}
}

func TestSecretRequired(t *testing.T) {
	px, s, _ := setup(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("upstream reached without the secret")
	}), Options{})
	for _, p := range []string{"/openai/models", "/wrong/openai/models", "/" + secret + "x/openai/models", "/" + secret + "/other/x", "/"} {
		resp := do(t, http.MethodGet, px.URL+p, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", p, resp.StatusCode)
		}
	}
	if len(s.got) != 0 {
		t.Errorf("recorded %d exchanges for rejected requests", len(s.got))
	}
}

func TestSingleRouteForOllama(t *testing.T) {
	var gotPath string
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = io.WriteString(w, `{"done":true}`)
	}), Options{Single: &Route{Provider: "ollama"}})
	resp := do(t, http.MethodPost, px.URL+"/api/chat", strings.NewReader(`{}`))
	_ = resp.Body.Close()
	if gotPath != "/v1/api/chat" {
		t.Errorf("upstream path %q", gotPath)
	}
	if ex := s.next(t); ex.Provider != "ollama" || ex.Path != "/api/chat" {
		t.Errorf("exchange = %+v", ex)
	}
}

// A client that uses the proxy's own URL as the endpoint (the MCP proxy
// hands out exactly that) must reach the upstream's URL as written, with no
// trailing slash added. Servers such as FastMCP serve /mcp only, and answer
// /mcp/ with a redirect that sends the client around the recorder.
func TestSecretOnlyPathReachesUpstreamAsWritten(t *testing.T) {
	var gotPath, gotQuery string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(up.Close)
	u, err := url.Parse(up.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	s := newSink()
	h, err := New(Options{Secret: secret, Single: &Route{Provider: "mcp", Upstream: u}, Sink: s.add})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(h)
	t.Cleanup(px.Close)
	for _, c := range []struct{ suffix, wantPath, wantQuery string }{
		{"", "/mcp", ""},
		{"?a=1", "/mcp", "a=1"},
		{"/", "/mcp/", ""},
		{"/sub", "/mcp/sub", ""},
	} {
		resp := do(t, http.MethodPost, px.URL+"/"+secret+c.suffix, strings.NewReader(`{}`))
		_ = resp.Body.Close()
		if gotPath != c.wantPath || gotQuery != c.wantQuery {
			t.Errorf("client path %q: upstream got %q?%q, want %q?%q", c.suffix, gotPath, gotQuery, c.wantPath, c.wantQuery)
		}
		s.next(t)
	}
}

func TestCaptureIsCappedButForwardingIsNot(t *testing.T) {
	big := bytes.Repeat([]byte("a"), 1000)
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write(big)
	}), Options{CaptureBytes: 100})
	resp := do(t, http.MethodPost, px.URL+"/"+secret+"/openai/x", bytes.NewReader(big))
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(body, big) {
		t.Errorf("agent got %d bytes, want %d", len(body), len(big))
	}
	ex := s.next(t)
	if len(ex.RespBody) != 100 || !ex.RespTrunc || len(ex.ReqBody) != 100 || !ex.ReqTrunc {
		t.Errorf("capture: req %d %v, resp %d %v", len(ex.ReqBody), ex.ReqTrunc, len(ex.RespBody), ex.RespTrunc)
	}
}

func TestClientCancel(t *testing.T) {
	started := make(chan struct{})
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: a\n\n")
		w.(http.Flusher).Flush()
		close(started)
		for {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
				_, _ = io.WriteString(w, "data: tick\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}), Options{})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, px.URL+"/"+secret+"/openai/chat/completions", strings.NewReader("{}"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	_ = resp.Body.Close()
	ex := s.next(t)
	if !strings.Contains(ex.Err, "client") {
		t.Errorf("cancel not recorded as the client's doing: %q", ex.Err)
	}
}

// A provider that drops the connection half way through a stream is not
// the agent's doing, and the record must not say so (decision note 0018).
func TestProviderCutsStreamOff(t *testing.T) {
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: a\n\n")
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}), Options{})
	resp, err := http.Post(px.URL+"/"+secret+"/openai/chat/completions", "application/json", strings.NewReader("{}")) //nolint:noctx // local test server
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr == nil {
		t.Error("the agent was not told the stream broke")
	}
	ex := s.next(t)
	if ex.Err == "" || strings.Contains(ex.Err, "client") {
		t.Errorf("error = %q, want the provider's read error", ex.Err)
	}
	if string(ex.RespBody) != "data: a\n\n" {
		t.Errorf("captured %q", ex.RespBody)
	}
}

// BenchmarkAddedLatency measures time to the first streamed byte through the
// proxy against a local upstream. Compare with BenchmarkDirect.
func BenchmarkAddedLatency(b *testing.B) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: x\n\n")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	h, _ := New(Options{Secret: secret, Routes: map[string]Route{"openai": {Provider: "openai", Upstream: u}}, Sink: func(*Exchange) {}})
	px := httptest.NewServer(h)
	defer px.Close()
	benchFirstByte(b, px.URL+"/"+secret+"/openai/chat/completions")
}

func BenchmarkDirect(b *testing.B) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: x\n\n")
	}))
	defer up.Close()
	benchFirstByte(b, up.URL+"/chat/completions")
}

func benchFirstByte(b *testing.B, target string) {
	b.Helper()
	body := []byte(`{"model":"m","stream":true}`)
	for b.Loop() {
		req, err := http.NewRequestWithContext(b.Context(), http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		var one [1]byte
		if _, err := resp.Body.Read(one[:]); err != nil {
			b.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

// A closed gate refuses the call before it reaches the upstream
// (--require-record, decision note 0010).
func TestGateRefuses(t *testing.T) {
	var hits atomic.Int64
	var open atomic.Bool
	refused := newSink()
	px, s, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}), Options{Gate: open.Load, Refused: refused.add})
	resp := do(t, http.MethodPost, px.URL+"/"+secret+"/openai/chat/completions?key=x", strings.NewReader(`{"model":"m"}`))
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != RefusedStatus || resp.Header.Get("Retry-After") != "1" || string(b) != RefusedBody || hits.Load() != 0 {
		t.Fatalf("refused reply = %d %q %s, upstream hits %d", resp.StatusCode, resp.Header.Get("Retry-After"), b, hits.Load())
	}
	ex := refused.next(t)
	if ex.Path != "/chat/completions" || ex.Method != http.MethodPost || ex.Provider != "openai" || ex.ReqBody != nil {
		t.Errorf("refused exchange = %+v", ex)
	}
	open.Store(true)
	resp = do(t, http.MethodPost, px.URL+"/"+secret+"/openai/chat/completions", strings.NewReader(`{}`))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("open gate = %d, hits %d", resp.StatusCode, hits.Load())
	}
	_ = s.next(t)
}

// An upstream may answer before it has read the whole request; the rest of
// the body must still reach it. Go's server would otherwise close the
// request body once the reply starts, which also cut off streamed replies
// on reused connections under load.
func TestFullDuplex(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: start\n\n")
		w.(http.Flusher).Flush()
		body, err := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "data: got %d bytes, err %v\n\n", len(body), err)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	h, err := New(Options{Single: &Route{Provider: "anthropic", Upstream: u}, Sink: func(*Exchange) {}})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(h)
	defer px.Close()

	pr, pw := io.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, px.URL+"/v1/messages", pr)
	req.ContentLength = 10
	started := make(chan struct{})
	go func() {
		_, _ = pw.Write([]byte("01234"))
		select {
		case <-started: // the second half goes only after the reply has begun
			_, _ = pw.Write([]byte("56789"))
			_ = pw.Close()
		case <-ctx.Done():
			_ = pw.CloseWithError(ctx.Err())
		}
	}()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		up.CloseClientConnections()
		px.CloseClientConnections()
		t.Fatalf("no reply while the request body was still being sent: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	close(started)
	body, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(body), "got 10 bytes, err <nil>") {
		t.Errorf("reply = %q, %v", body, err)
	}
}
