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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/nocfort-hq/pansophical/internal/doctor"
)

// doctorAgent is what doctor runs in the tests: each mode is one kind of app.
func doctorAgent(mode string) int {
	call := func(url string) error {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(chatBody)) //nolint:gosec // URLs set by doctor
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // URLs set by doctor
		if err != nil {
			return err //nolint:wrapcheck // test
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	switch mode {
	case "doctor-base", "doctor-mixed":
		if err := call(os.Getenv("OPENAI_BASE_URL") + "/chat/completions"); err != nil {
			fmt.Fprintln(os.Stderr, "doctor agent:", err)
			return 9
		}
		if mode == "doctor-mixed" {
			// An address written in the code: HTTPS_PROXY takes it to the
			// tunnel; the TLS handshake then fails, which does not matter.
			_ = call("https://api.anthropic.com/v1/messages")
		}
		time.Sleep(time.Minute) // a long-running agent: doctor stops it
	case "doctor-around":
		_ = call("https://api.openai.com/v1/chat/completions")
	case "doctor-newspans":
		td := otlpTraces(otlpSpan("chat gpt-test", "gen_ai.operation.name", "chat", "gen_ai.request.model", "gpt-test", "gen_ai.future.thing", "x", "gen_ai.provider.name", "openai"))
		td.ResourceSpans[0].ScopeSpans[0].SchemaUrl = "https://opentelemetry.io/schemas/1.99.0"
		body, _ := protojson.Marshal(td)
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")+"/v1/traces", bytes.NewReader(body)) //nolint:gosec // URL set by doctor
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // URL set by doctor
		if err != nil {
			fmt.Fprintln(os.Stderr, "doctor agent:", err)
			return 9
		}
		_ = resp.Body.Close()
	case "doctor-spans":
		sp := otlpSpan("GET /health", "http.request.method", "GET")
		td := otlpTraces(sp)
		td.ResourceSpans[0].Resource = &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
			Key: "telemetry.sdk.language", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "python"}},
		}}}
		body, _ := protojson.Marshal(td)
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")+"/v1/traces", bytes.NewReader(body)) //nolint:gosec // URL set by doctor
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // URL set by doctor
		if err != nil {
			fmt.Fprintln(os.Stderr, "doctor agent:", err)
			return 9
		}
		_ = resp.Body.Close()
	}
	return 0
}

// runDoctor runs doctor in this process against the mock upstream, with
// the tunnel dialling a local listener instead of the internet.
func runDoctor(t *testing.T, mode string, args ...string) (int, string, string) {
	t.Helper()
	home := t.TempDir()
	up := mockUpstream(t)
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_OUT", filepath.Join(home, "sessions"))
	t.Setenv("OPENAI_BASE_URL", up.URL+"/v1")
	t.Setenv("ANTHROPIC_BASE_URL", up.URL)
	t.Setenv("PANSOPHICAL_TEST_AGENT", mode)
	for _, v := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(v, "")
		_ = os.Unsetenv(v)
	}
	sink, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sink.Close() }()
	go func() {
		for {
			c, err := sink.Accept()
			if err != nil {
				return
			}
			_ = c.Close() // the "provider" hangs up
		}
	}()
	doctorDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, sink.Addr().String())
	}
	defer func() { doctorDial = nil }()
	var out, errOut bytes.Buffer
	code := run(append(append([]string{"doctor"}, args...), "--", os.Args[0]), &out, &errOut)
	t.Setenv("PANSOPHICAL_TEST_AGENT", "")
	// Doctor writes nothing: no session, no key.
	if entries, _ := os.ReadDir(filepath.Join(home, "sessions")); len(entries) != 0 {
		t.Errorf("doctor left files in the recordings folder: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(home, "keys")); err == nil {
		t.Error("doctor created keys")
	}
	return code, out.String(), errOut.String()
}

func TestDoctorReady(t *testing.T) {
	start := time.Now()
	code, out, stderr := runDoctor(t, "doctor-base")
	if code != exitOK {
		t.Fatalf("exit %d:\n%s\n%s", code, out, stderr)
	}
	for _, want := range []string{"Ready: 1 OpenAI call(s)", "stopped 2s after its first model call", "model calls through Pansophical: openai 1",
		"calls around Pansophical to known model providers: none", "ok    recordings folder", "warn  recording key: none yet", "To go back"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("doctor took %v to stop a long-running app", d)
	}
}

func TestDoctorCallsAroundPansophical(t *testing.T) {
	code, out, stderr := runDoctor(t, "doctor-around", "--json")
	if code != exitInvalid {
		t.Fatalf("exit %d:\n%s\n%s", code, out, stderr)
	}
	var rep doctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	v := rep.Verdict
	if rep.Doctor != 1 || v.Status != doctor.StatusSkips || v.Case != 2 || len(v.Skipped) != 1 || v.Skipped[0].Provider != "OpenAI" ||
		rep.App.Stopped != "exited" || *rep.App.ExitCode != 0 || !rep.Seen.Watched || rep.Seen.Around["api.openai.com"] != 1 {
		t.Errorf("report = %s", out)
	}
}

func TestDoctorPartlyRecorded(t *testing.T) {
	code, out, _ := runDoctor(t, "doctor-mixed")
	if code != exitInvalid || !strings.Contains(out, "Partly recorded: 1 OpenAI call(s) reached Pansophical, but calls to Anthropic went around it") ||
		!strings.Contains(out, "ANTHROPIC_BASE_URL") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestDoctorSpansWithoutGenAI(t *testing.T) {
	code, out, _ := runDoctor(t, "doctor-spans")
	if code != exitInvalid || !strings.Contains(out, "none is a model call") || !strings.Contains(out, "opentelemetry-instrumentation-openai-v2") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestDoctorNothingSeen(t *testing.T) {
	code, out, _ := runDoctor(t, "doctor-nothing", "--timeout", "20s")
	if code != exitInvalid || !strings.Contains(out, "No model call seen") || !strings.Contains(out, "exited with code 0") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestDoctorTimeoutAndExistingProxy(t *testing.T) {
	// A proxy already set is left alone; the long-running app is stopped
	// at the timeout because --keep-running ignores the first call.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	home := t.TempDir()
	up := mockUpstream(t)
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("OPENAI_BASE_URL", up.URL+"/v1")
	t.Setenv("PANSOPHICAL_TEST_AGENT", "doctor-base")
	var out bytes.Buffer
	code := run([]string{"doctor", "--out", filepath.Join(home, "s"), "--keep-running", "--timeout", "3s", "--", os.Args[0]}, &out, io.Discard)
	t.Setenv("PANSOPHICAL_TEST_AGENT", "")
	if code != exitOK || !strings.Contains(out.String(), "stopped at the") || !strings.Contains(out.String(), "calls around Pansophical: not watched") ||
		!strings.Contains(out.String(), "a proxy is already set") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

func TestDoctorUsageAndChecks(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"doctor"}, &out, &errOut); code != exitUsage || !strings.Contains(errOut.String(), "usage: pansophical doctor") {
		t.Errorf("no command = %d: %s", code, errOut.String())
	}
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	blocker := filepath.Join(home, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	t.Setenv("OPENAI_BASE_URL", "ftp://nope")
	code := run([]string{"doctor", "--out", filepath.Join(blocker, "sessions"), "--", os.Args[0]}, &out, &errOut)
	if code != exitUsage || !strings.Contains(out.String(), "fail  recordings folder") || !strings.Contains(out.String(), "fail  provider addresses") ||
		!strings.Contains(out.String(), "Fix the failed check") {
		t.Errorf("failed checks = %d:\n%s", code, out.String())
	}
}

// TestDoctorFlagsUnknownGenAIAttributes covers decision note 0020: doctor
// shows the semantic-conventions version the spans name and lists gen_ai.*
// attributes it does not know, without changing the verdict.
func TestDoctorFlagsUnknownGenAIAttributes(t *testing.T) {
	code, out, stderr := runDoctor(t, "doctor-newspans")
	for _, want := range []string{"semantic conventions they follow: https://opentelemetry.io/schemas/1.99.0", "Notes", "gen_ai.future.thing"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q (exit %d):\n%s\n%s", want, code, out, stderr)
		}
	}
	if strings.Contains(out, "gen_ai.provider.name") {
		t.Errorf("a known attribute was flagged:\n%s", out)
	}
	code, out, _ = runDoctor(t, "doctor-newspans", "--json")
	if !strings.Contains(out, `"unknown_genai_attributes"`) || !strings.Contains(out, `"schema_urls"`) {
		t.Errorf("JSON lacks the convention fields (exit %d):\n%s", code, out)
	}
}
