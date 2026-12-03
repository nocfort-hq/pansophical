// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
)

// Fake credentials, built at run time so secret scanners do not flag them.
var (
	fakeOpenAIKey    = "sk-proj-" + strings.Repeat("Fk3y", 8)
	fakeAnthropicKey = "sk-ant-api03-" + strings.Repeat("Fk3y", 6)
	fakeInBody       = "AKIA" + "FAKEFAKEFAKEFAKE"
)

func TestMain(m *testing.M) {
	if os.Getenv("PANSOPHICAL_TEST_AGENT") == "1" {
		os.Exit(fakeAgent())
	}
	os.Exit(m.Run())
}

// fakeAgent is what `record` runs in the end-to-end test: it calls all three
// providers through the base URLs record set, then exits with code 7.
func fakeAgent() int {
	post := func(url, key, body string, hdr map[string]string) error {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body)) //nolint:gosec // URLs set by record
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // URLs set by record
		if err != nil {
			return fmt.Errorf("call %s: %w", url, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if _, err = io.Copy(io.Discard, resp.Body); err != nil {
			return fmt.Errorf("read %s: %w", url, err)
		}
		return nil
	}
	calls := []error{
		post(os.Getenv("OPENAI_BASE_URL")+"/chat/completions", fakeOpenAIKey,
			`{"model":"gpt-test","messages":[{"role":"user","content":"my key is `+fakeInBody+`"}]}`, nil),
		post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", "",
			`{"model":"claude-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`, map[string]string{"x-api-key": fakeAnthropicKey}),
		post("http://"+os.Getenv("OLLAMA_HOST")+"/api/chat", "", `{"model":"llama-test","stream":false,"messages":[]}`, nil),
	}
	for _, err := range calls {
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake agent:", err)
			return 9
		}
	}
	return 7
}

func mockUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"model":"gpt-test","choices":[{"index":0,"finish_reason":"stop","message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			for _, ev := range []string{
				`{"type":"message_start","message":{"model":"claude-test","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
				w.(http.Flusher).Flush()
			}
		case "/api/chat":
			_, _ = io.WriteString(w, `{"model":"llama-test","message":{"content":"hi"},"done":true,"prompt_eval_count":2,"eval_count":2}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	return up
}

func TestRecordEndToEnd(t *testing.T) {
	home := t.TempDir()
	out := filepath.Join(home, "sessions")
	up := mockUpstream(t)
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_OUT", "")
	t.Setenv("OPENAI_BASE_URL", up.URL+"/v1")
	t.Setenv("ANTHROPIC_BASE_URL", up.URL)
	t.Setenv("OLLAMA_HOST", strings.TrimPrefix(up.URL, "http://"))
	t.Setenv("PANSOPHICAL_TEST_AGENT", "1")

	var stderr bytes.Buffer
	code := run([]string{"record", "--out", out, "--rotate-size", "1KB", "--", os.Args[0], "--api-key", fakeOpenAIKey}, io.Discard, &stderr)
	t.Setenv("PANSOPHICAL_TEST_AGENT", "")
	if code != 7 {
		t.Fatalf("exit code = %d, want 7 (the child's); stderr:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "recorded 3 model call(s) and 1 tool call(s)") {
		t.Errorf("summary missing: %s", stderr.String())
	}

	infos, err := session.List(out)
	if err != nil || len(infos) != 1 {
		t.Fatalf("sessions: %v %v", infos, err)
	}
	in := infos[0]
	if !in.Sealed || in.ExitCode == nil || *in.ExitCode != 7 || in.Parts < 2 {
		t.Errorf("session = %+v", in)
	}
	if strings.Contains(in.Command, fakeOpenAIKey) || !strings.Contains(in.Command, "[REDACTED:argument]") {
		t.Errorf("command not scrubbed: %q", in.Command)
	}

	// No fake credential appears in any file, compressed or not.
	_ = filepath.WalkDir(in.Dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // test
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(p, ".gz") {
			zr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			data, _ = io.ReadAll(zr)
		}
		for _, secret := range []string{fakeOpenAIKey, fakeAnthropicKey, fakeInBody} {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("%s contains a credential", p)
			}
		}
		return nil
	})

	// verify: clean with the default key created on first use.
	var vout bytes.Buffer
	if code := run([]string{"verify", "--out", out, in.Name}, &vout, &stderr); code != exitOK {
		t.Fatalf("verify = %d:\n%s%s", code, vout.String(), stderr.String())
	}

	// sessions lists it.
	var sout bytes.Buffer
	if code := run([]string{"sessions", "--out", out}, &sout, &stderr); code != exitOK || !strings.Contains(sout.String(), in.Name) {
		t.Errorf("sessions = %d: %s", code, sout.String())
	}

	// A damaged blob makes verify fail.
	blobs, _ := os.ReadDir(filepath.Join(in.Dir, "blobs"))
	victim := filepath.Join(in.Dir, "blobs", blobs[0].Name())
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte("changed"))
	_ = zw.Close()
	if err := os.WriteFile(victim, gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	vout.Reset()
	if code := run([]string{"verify", in.Dir}, &vout, &stderr); code != exitInvalid || !strings.Contains(vout.String(), "bad_blob") {
		t.Errorf("verify after damage = %d:\n%s", code, vout.String())
	}

	// prune removes it once old enough (here: everything older than 1ns).
	time.Sleep(time.Millisecond)
	sout.Reset()
	if code := run([]string{"sessions", "prune", "--out", out, "--older-than", "1ns"}, &sout, &stderr); code != exitOK {
		t.Errorf("prune = %d: %s", code, stderr.String())
	}
}

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "version_command_prints_version", args: []string{"version"}, wantCode: 0, wantStdout: "pansophical dev\n"},
		{name: "version_flag_prints_version", args: []string{"--version"}, wantCode: 0, wantStdout: "pansophical dev\n"},
		{name: "no_args_prints_usage_and_exits_2", args: nil, wantCode: 2, wantStderr: "usage:"},
		{name: "unknown_command_exits_2", args: []string{"replay"}, wantCode: 2, wantStderr: `unknown command "replay"`},
		{name: "extra_args_after_version_are_rejected", args: []string{"version", "x"}, wantCode: 2, wantStderr: "usage:"},
		{name: "record_without_command", args: []string{"record"}, wantCode: 2, wantStderr: "give the command to run"},
		{name: "record_bad_rotate", args: []string{"record", "--rotate", "soon", "--", "x"}, wantCode: 2, wantStderr: "--rotate"},
		{name: "record_bad_size", args: []string{"record", "--rotate-size", "big", "--", "x"}, wantCode: 2, wantStderr: "--rotate-size"},
		{name: "verify_without_session", args: []string{"verify"}, wantCode: 2, wantStderr: "give one recording"},
		{name: "prune_without_age", args: []string{"sessions", "prune"}, wantCode: 2, wantStderr: "--older-than is required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Errorf("exit code = %d, want %d", got, tc.wantCode)
			}
			if tc.wantStdout != "" && stdout.String() != tc.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestParseHelpers(t *testing.T) {
	for in, want := range map[string]time.Duration{"14d": 14 * 24 * time.Hour, "12h": 12 * time.Hour, "0.5d": 12 * time.Hour, "": 0} {
		if got, err := parseAge(in); err != nil || got != want {
			t.Errorf("parseAge(%q) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"-1d", "x", "0s", "d"} {
		if _, err := parseAge(bad); err == nil {
			t.Errorf("parseAge(%q) accepted", bad)
		}
	}
	for in, want := range map[string]int64{"100MB": 100 << 20, "1gb": 1 << 30, "512KB": 512 << 10, "4096": 4096, "": 0} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"-5MB", "MB", "1.5GB"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) accepted", bad)
		}
	}
	for in, want := range map[string]string{"": "http://127.0.0.1:11434", "0.0.0.0": "http://127.0.0.1:11434", "myhost:9999": "http://myhost:9999", "https://h": "https://h:11434"} {
		u, err := ollamaURL(in)
		if err != nil || u.String() != want {
			t.Errorf("ollamaURL(%q) = %v, %v", in, u, err)
		}
	}
	if _, err := httpURL("X", "ftp://x", ""); err == nil {
		t.Error("ftp accepted")
	}
}
