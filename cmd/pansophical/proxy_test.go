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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// syncBuffer is a bytes.Buffer safe to read while the proxy writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p) //nolint:wrapcheck // test
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// startProxy runs `pansophical proxy` in this process and returns its base
// URL, a stop function and its exit code channel.
func startProxy(t *testing.T, args ...string) (base string, stop func() int, stderr *syncBuffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stdout, errOut := &syncBuffer{}, &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- runProxy(ctx, append([]string{"--listen", "127.0.0.1:0"}, args...), stdout, errOut) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if line, _, ok := strings.Cut(stdout.String(), "\n"); ok {
			base = line
			break
		}
		select {
		case code := <-done:
			cancel()
			t.Fatalf("proxy exited with %d: %s", code, errOut.String())
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("proxy did not start: %s", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The URL goes to stdout just before the setup hint goes to stderr; wait
	// for the hint too, or a test reading stderr at once can miss it.
	for !strings.Contains(errOut.String(), "is at the URL above") {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("proxy printed no setup hint: %s", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	var once sync.Once
	code := 0
	return base, func() int {
		once.Do(func() { cancel(); code = <-done })
		return code
	}, errOut
}

func post(t *testing.T, url, body string, header map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func sessionRecords(t *testing.T, out string) (session.Info, []adr.Record) {
	t.Helper()
	infos := listSessions(t, out)
	if len(infos) != 1 {
		t.Fatalf("sessions: %v", infos)
	}
	r := openTestRecording(t, infos[0].Dir)
	rep, _, err := r.Verify(adr.VerifyOptions{})
	if err != nil || !rep.Intact() || len(rep.Gaps) > 0 || !rep.Sealed {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	recs, err := r.Records()
	if err != nil {
		t.Fatal(err)
	}
	return infos[0], recs
}

func TestProxyEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv(identityHeadersEnv, "X-Tenant-User")
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")

	for _, tc := range []struct {
		upstream, provider, path, body, wantModel string
	}{
		{up.URL + "/v1", "openai", "/chat/completions", `{"model":"gpt-test","user":"u-1","messages":[]}`, "gpt-test"},
		{up.URL, "anthropic", "/v1/messages", `{"model":"claude-test","stream":true,"metadata":{"user_id":"cust-7"},"messages":[]}`, "claude-test"},
		{up.URL, "ollama", "/api/chat", `{"model":"llama-test","messages":[]}`, "llama-test"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := filepath.Join(out, tc.provider)
			base, stop, stderr := startProxy(t, "--upstream", tc.upstream, "--provider", tc.provider, "--out", dir, "--agent", "support-bot", "--identity-header", "X-Operator")
			if !strings.Contains(stderr.String(), providerVar[tc.provider]+"=") {
				t.Errorf("no variable hint: %s", stderr.String())
			}
			status, body := post(t, base+tc.path, tc.body, map[string]string{"Authorization": "Bearer " + fakeOpenAIKey, "X-Operator": "op-1"})
			if status != 200 || !strings.Contains(body, tc.wantModel) {
				t.Errorf("forwarded reply = %d %s", status, body)
			}
			resp, err := http.Get(base + "/healthz") //nolint:noctx // test
			if err != nil {
				t.Fatal(err)
			}
			var h healthReply
			if err := json.UnmarshalRead(resp.Body, &h); err != nil || h.Provider != tc.provider || h.Recording != "ok" || h.Session == "" {
				t.Errorf("healthz = %+v %v", h, err)
			}
			_ = resp.Body.Close()
			if code := stop(); code != 0 {
				t.Fatalf("exit code %d: %s", code, stderr.String())
			}
			info, recs := sessionRecords(t, dir)
			if !info.Sealed || info.ExitCode == nil || *info.ExitCode != 0 {
				t.Errorf("session = %+v", info)
			}
			var calls []adr.Record
			for _, r := range recs {
				if r.Type == "pansophical.model_call" {
					calls = append(calls, r)
				}
			}
			if len(calls) != 1 || calls[0].Action.Name != tc.wantModel || calls[0].Actor.ID != "support-bot" {
				t.Fatalf("model calls = %+v", calls)
			}
			if obo := calls[0].OnBehalfOf; obo == nil || obo.ID != "op-1" || obo.Verified {
				t.Errorf("on_behalf_of = %+v", obo)
			}
			var start map[string]any
			_ = json.Unmarshal(recs[1].Body, &start)
			if recs[1].Type != typeProcessStart || start["mode"] != "proxy" || start["provider"] != tc.provider {
				t.Errorf("process_start = %s %v", recs[1].Type, start)
			}
			assertNoSecret(t, info.Dir, fakeOpenAIKey)
		})
	}
}

func TestProxyOTLPAndEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv(identityHeadersEnv, "")
	up := mockUpstream(t)
	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test: find a free port
	if err != nil {
		t.Fatal(err)
	}
	otlpAddr := l.Addr().String()
	_ = l.Close()
	base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--otlp", otlpAddr, "--out", filepath.Join(home, "s"))
	defer stop()

	var stdout, errOut bytes.Buffer
	if code := run([]string{"env", base}, &stdout, &errOut); code != 0 {
		t.Fatalf("env: %d %s", code, errOut.String())
	}
	_, port, _ := net.SplitHostPort(otlpAddr)
	want := "export OPENAI_BASE_URL='" + base + "'\nexport OTEL_EXPORTER_OTLP_ENDPOINT='http://127.0.0.1:" + port + "'\nexport OTEL_EXPORTER_OTLP_INSECURE='true'\n"
	if stdout.String() != want {
		t.Errorf("env output:\n%s\nwant:\n%s", stdout.String(), want)
	}

	// Spans sent to the proxy's receiver land in its session.
	if err := postSpans("http://"+otlpAddr, otlpTraces(otlpSpan("chat", "gen_ai.operation.name", "chat"))); err != nil {
		t.Fatal(err)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "and 1 OpenTelemetry span(s)") {
		t.Errorf("summary: %s", stderr.String())
	}
}

func TestProxyUsageErrors(t *testing.T) {
	t.Setenv(identityHeadersEnv, "")
	busy, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	for _, args := range [][]string{
		{},
		{"--upstream", "ftp://x"},
		{"--upstream", "https://api.openai.com/v1", "--provider", "gemini"},
		{"--upstream", "https://api.openai.com/v1", "--identity-header", "Authorization"},
		{"--upstream", "https://api.openai.com/v1", "--identity-header", "bad header"},
		{"--upstream", "https://api.openai.com/v1", "--listen", busy.Addr().String()},
		{"--upstream", "https://api.openai.com/v1", "extra"},
	} {
		var errOut bytes.Buffer
		if code := runProxy(t.Context(), args, io.Discard, &errOut); code != exitUsage {
			t.Errorf("%v: code %d, want %d (%s)", args, code, exitUsage, errOut.String())
		}
	}
}

func TestProxyNonLoopbackWarns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv(identityHeadersEnv, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // stop at once: only the start-up messages matter
	var errOut bytes.Buffer
	code := runProxy(ctx, []string{"--upstream", "https://api.openai.com/v1", "--listen", "0.0.0.0:0", "--out", filepath.Join(home, "s")}, io.Discard, &errOut)
	if code != 0 || !strings.Contains(errOut.String(), "not a loopback address") {
		t.Errorf("code %d: %s", code, errOut.String())
	}
}

func TestInferProvider(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.anthropic.com":    "anthropic",
		"https://API.Anthropic.com/":   "anthropic",
		"http://127.0.0.1:11434":       "ollama",
		"https://api.openai.com/v1":    "openai",
		"http://vllm.internal:8000/v1": "openai",
		"https://api.deepseek.com":     "openai",
	} {
		if got := inferProvider(mustURL(t, in)); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestEnvOfflineAndFormats(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--provider", "anthropic", "http://127.0.0.1:7081"}, "export ANTHROPIC_BASE_URL='http://127.0.0.1:7081'\n"},
		{[]string{"--provider", "ollama", "--format", "dotenv", "http://pansophical:7082/"}, "OLLAMA_HOST=\"pansophical:7082\"\n"},
		{[]string{"--provider", "openai", "--otlp", "http://127.0.0.1:4318", "--format", "powershell", "http://127.0.0.1:7080"},
			"$env:OPENAI_BASE_URL = 'http://127.0.0.1:7080'\n$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'http://127.0.0.1:4318'\n$env:OTEL_EXPORTER_OTLP_INSECURE = 'true'\n"},
	}
	for _, c := range cases {
		var stdout, errOut bytes.Buffer
		if code := run(append([]string{"env"}, c.args...), &stdout, &errOut); code != 0 || stdout.String() != c.want {
			t.Errorf("%v: code %d out %q err %s", c.args, code, stdout.String(), errOut.String())
		}
	}
	if got := formatVar("sh", "X", "a'b"); got != "export X='a'\\''b'\n" {
		t.Errorf("sh quoting: %q", got)
	}
	if got := formatVar("dotenv", "X", "a\"$b\\"); got != "X=\"a\\\"\\$b\\\\\"\n" {
		t.Errorf("dotenv quoting: %q", got)
	}
}

func TestEnvErrors(t *testing.T) {
	notProxy := mockUpstream(t) // answers /healthz with 404
	huge := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxHealthSize+10))
	})
	hs := newTestServer(t, huge)
	closed, _ := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test
	deadURL := "http://" + closed.Addr().String()
	_ = closed.Close()
	for _, args := range [][]string{
		{},
		{"https://127.0.0.1:7080"},
		{"http://127.0.0.1:7080/v1"},
		{"--format", "fish", "--provider", "openai", "http://127.0.0.1:7080"},
		{"--provider", "openai", "http://a:1", "http://b:2"},
		{"--provider", "openai", "http://a:1", "--provider", "openai"},
		{notProxy.URL},
		{hs},
		{deadURL},
	} {
		var stdout, errOut bytes.Buffer
		if code := run(append([]string{"env"}, args...), &stdout, &errOut); code != exitUsage || stdout.Len() != 0 {
			t.Errorf("%v: code %d stdout %q", args, code, stdout.String())
		}
	}
}

func postSpans(endpoint string, td *tracepb.TracesData) error {
	pb, err := proto.Marshal(td)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint+"/v1/traces", bytes.NewReader(pb))
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("export: status %d", resp.StatusCode)
	}
	return nil
}

func newTestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestAgentNameDefaultsToHost(t *testing.T) {
	host, _ := os.Hostname()
	if got := agentName(""); host != "" && got != host {
		t.Errorf("default agent = %q, want host name %q", got, host)
	}
	if got := agentName("support-bot"); got != "support-bot" {
		t.Errorf("agent = %q", got)
	}
}
