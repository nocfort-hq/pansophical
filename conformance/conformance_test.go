// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package conformance checks that a Pansophical recording matches exactly
// what an agent did. Fixture agents built on the official provider SDKs run
// under `pansophical record` against a scripted model; each fixture writes its
// own tool log, and the recording must equal that log, call for call
// (decision 0014).
package conformance

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/conformance/scripted"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

var binary string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "pansophical-conformance-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		defer func() { _ = os.RemoveAll(dir) }()
		binary = filepath.Join(dir, "pansophical")
		if runtimeIsWindows() {
			binary += ".exe"
		}
		build := exec.Command("go", "build", "-o", binary, "../cmd/pansophical") //nolint:gosec,noctx // fixed arguments in a test
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "build pansophical:", err)
			return 2
		}
		return m.Run()
	}())
}

func runtimeIsWindows() bool { return os.PathSeparator == '\\' }

// fixtureDir is where the fixture agents live.
func fixtureDir(parts ...string) string {
	return filepath.Join(append([]string{"fixtures"}, parts...)...)
}

// need skips (or, with CONFORMANCE_REQUIRE=1, as CI sets, fails) when a
// toolchain a fixture needs is missing.
func need(t *testing.T, ok bool, why string) {
	t.Helper()
	if ok {
		return
	}
	if os.Getenv("CONFORMANCE_REQUIRE") == "1" {
		t.Fatalf("fixture toolchain missing: %s", why)
	}
	t.Skipf("fixture toolchain missing: %s", why)
}

// needExtra is need for the heavier optional stacks (LiteLLM). It skips unless
// CONFORMANCE_REQUIRE_EXTRAS=1, which the pull request job, the weekly matrix and
// the release check set (decision note 0016).
func needExtra(t *testing.T, ok bool, why string) {
	t.Helper()
	if ok {
		return
	}
	if os.Getenv("CONFORMANCE_REQUIRE_EXTRAS") == "1" {
		t.Fatalf("optional fixture toolchain missing: %s", why)
	}
	t.Skipf("optional fixture toolchain missing: %s", why)
}

// fakeKey is the API key every fixture sends. It must never reach the recording.
const fakeKey = "sk-conformance-secret-7f3a9c1d5e2b"

// filesWithKey lists the files under dir that contain the fake API key, and
// how many files it searched.
func filesWithKey(dir string) (found []string, searched int, err error) {
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path) //nolint:gosec // a file this test made
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		searched++
		if bytes.Contains(b, []byte(fakeKey)) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("search %s: %w", dir, err)
	}
	return found, searched, nil
}

// noKeyAnywhere fails if the fake API key appears in any file under dir.
func noKeyAnywhere(t *testing.T, dir string) {
	t.Helper()
	found, searched, err := filesWithKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if searched == 0 {
		t.Fatalf("no recording files under %s to search", dir)
	}
	for _, f := range found {
		t.Errorf("the API key was written to %s", f)
	}
}

// TestKeySearchFindsAKey checks the check: a key in a file is found, a clean folder is not flagged.
func TestKeySearchFindsAKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "clean"), []byte("nothing here"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, n, err := filesWithKey(dir); err != nil || len(found) != 0 || n != 1 {
		t.Fatalf("clean folder: found=%v searched=%d err=%v", found, n, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leak"), []byte(`{"api-key":"`+fakeKey+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, _, err := filesWithKey(dir); err != nil || len(found) != 1 {
		t.Fatalf("a leaked key was not found: found=%v err=%v", found, err)
	}
}

func python() string {
	if p := os.Getenv("CONFORMANCE_PYTHON"); p != "" {
		return p
	}
	if p, err := exec.LookPath("python3"); err == nil {
		return p
	}
	p, _ := exec.LookPath("python")
	return p
}

func pyHas(py string, modules ...string) bool {
	if py == "" {
		return false
	}
	code := "import " + strings.Join(modules, ", ")
	return exec.Command(py, "-c", code).Run() == nil //nolint:gosec,noctx // fixed arguments in a test
}

// run is one `pansophical record` of a fixture.
type run struct {
	t       *testing.T
	home    string // PANSOPHICAL_HOME
	out     string // recordings folder
	toolLog string // the fixture's own log: the answer key
	model   *scripted.Model
	server  *httptest.Server
	// openaiPath is the path of the provider address given to the agent as
	// OPENAI_BASE_URL: "/v1" like api.openai.com, or "" like an Azure resource.
	openaiPath string
}

func newRun(t *testing.T, steps []scripted.Step) *run {
	t.Helper()
	r := &run{t: t, home: t.TempDir(), model: scripted.New(steps), openaiPath: "/v1"}
	r.out = filepath.Join(r.home, "sessions")
	r.toolLog = filepath.Join(r.home, "tool.log")
	r.server = httptest.NewServer(r.model)
	t.Cleanup(r.server.Close)
	return r
}

// newFlakyRun is a run whose provider fails its first n requests with status.
func newFlakyRun(t *testing.T, steps []scripted.Step, n, status int) (*run, func() int) {
	t.Helper()
	r := &run{t: t, home: t.TempDir(), model: scripted.New(steps), openaiPath: "/v1"}
	r.out = filepath.Join(r.home, "sessions")
	r.toolLog = filepath.Join(r.home, "tool.log")
	h, failures := scripted.FailFirst(r.model, n, status)
	r.server = httptest.NewServer(h)
	t.Cleanup(r.server.Close)
	return r, failures
}

// record runs `pansophical record [flags] -- cmd...` with the scripted model as
// the provider and returns the combined output.
func (r *run) record(flags []string, cmd ...string) (string, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	args := append([]string{"record", "--out", r.out}, flags...)
	args = append(args, "--")
	args = append(args, cmd...)
	c := exec.CommandContext(ctx, binary, args...) //nolint:gosec // the binary was built by this test
	c.Env = append(os.Environ(),
		"PANSOPHICAL_HOME="+r.home,
		"PANSOPHICAL_OUT=",
		"OPENAI_BASE_URL="+r.server.URL+r.openaiPath,
		"ANTHROPIC_BASE_URL="+r.server.URL,
		"CONFORMANCE_TOOL_LOG="+r.toolLog,
		"PYTHONUNBUFFERED=1",
	)
	var buf bytes.Buffer
	c.Stdout, c.Stderr = &buf, &buf
	err := c.Run()
	return buf.String(), err
}

// session returns the single recording the run made.
func (r *run) session() *session.Recording {
	r.t.Helper()
	entries, err := os.ReadDir(r.out)
	if err != nil || len(entries) != 1 {
		r.t.Fatalf("want exactly one session in %s, got %v (err %v)", r.out, entries, err)
	}
	var key *vault.PrivateKey
	if k, err := vault.ReadPrivateKeyFile(filepath.Join(r.home, "keys", "recording.key")); err == nil {
		key = k
	}
	rec, err := session.Open(filepath.Join(r.out, entries[0].Name()), key)
	if err != nil {
		r.t.Fatal(err)
	}
	return rec
}

// toolCall is one tool call as the fixture ran it, or as the recording shows it.
type toolCall struct {
	ID        string
	Name      string
	Arguments string // canonical JSON
}

func canonical(raw string) string {
	v := jsontext.Value(raw)
	if err := v.Canonicalize(); err != nil {
		return raw
	}
	return string(v)
}

// answerKey reads the fixture's own log of the tool calls it ran.
func (r *run) answerKey() []toolCall {
	r.t.Helper()
	b, err := os.ReadFile(r.toolLog)
	if err != nil {
		r.t.Fatalf("the fixture wrote no tool log: %v", err)
	}
	var out []toolCall
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			ID        string         `json:"id"`
			Name      string         `json:"name"`
			Arguments jsontext.Value `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			r.t.Fatalf("tool log line %q: %v", line, err)
		}
		out = append(out, toolCall{ID: e.ID, Name: e.Name, Arguments: canonical(string(e.Arguments))})
	}
	return out
}

// recorded returns the tool requests and results the recording holds.
func recorded(t *testing.T, rec *session.Recording) (requests []toolCall, results map[string]int, modelCalls int) {
	t.Helper()
	records, err := rec.Records()
	if err != nil {
		t.Fatal(err)
	}
	results = map[string]int{}
	for _, rc := range records {
		switch rc.Type {
		case "pansophical.model_call":
			modelCalls++
		case "pansophical.tool_requested":
			var b struct {
				ID        string `json:"tool_call_id"`
				Name      string `json:"tool_name"`
				Arguments string `json:"arguments"`
			}
			if err := json.Unmarshal(rc.Body, &b); err != nil {
				t.Fatal(err)
			}
			requests = append(requests, toolCall{ID: b.ID, Name: b.Name, Arguments: canonical(b.Arguments)})
		case "pansophical.tool_result":
			var b struct {
				ID string `json:"tool_call_id"`
			}
			if err := json.Unmarshal(rc.Body, &b); err != nil {
				t.Fatal(err)
			}
			results[b.ID]++
		}
	}
	return requests, results, modelCalls
}

// differences lists how the recording departs from the fixture's own log.
// A fixture on a framework that hides the model's call ids (idless) is
// compared by name, arguments and order, and every result must be there once.
func differences(key, got []toolCall, results map[string]int, idless bool) []string {
	var out []string
	if idless {
		stripped := make([]toolCall, len(got))
		for i, c := range got {
			c.ID = ""
			stripped[i] = c
		}
		got = stripped
	}
	if !reflect.DeepEqual(key, got) {
		out = append(out, fmt.Sprintf("tool calls differ.\n fixture ran: %+v\n recorded:    %+v", key, got))
	}
	if idless {
		total := 0
		for _, n := range results {
			if n != 1 {
				out = append(out, fmt.Sprintf("a tool result was recorded %d times, want exactly once", n))
			}
			total += n
		}
		if total != len(key) {
			out = append(out, fmt.Sprintf("%d tool results recorded for %d tool calls", total, len(key)))
		}
		return out
	}
	for _, c := range key {
		if results[c.ID] != 1 {
			out = append(out, fmt.Sprintf("tool result for %s (%s) recorded %d times, want exactly once", c.ID, c.Name, results[c.ID]))
		}
	}
	return out
}

// check compares the recording with the fixture's own log.
func (r *run) check() {
	r.t.Helper()
	key := r.answerKey()
	rec := r.session()
	got, results, modelCalls := recorded(r.t, rec)
	idless := len(key) > 0 && key[0].ID == ""
	for _, d := range differences(key, got, results, idless) {
		r.t.Error(d)
	}
	if want := r.model.Requests(); modelCalls != want {
		r.t.Errorf("model calls recorded = %d, model served %d", modelCalls, want)
	}
	rep, _, err := rec.Verify(adr.VerifyOptions{})
	if err != nil {
		r.t.Fatalf("verify: %v", err)
	}
	if !rep.Intact() || !rep.Sealed {
		r.t.Errorf("verify: intact=%v sealed=%v problems=%v", rep.Intact(), rep.Sealed, rep.Problems)
	}
	noKeyAnywhere(r.t, r.out)
}

// checkKeyReachedProvider checks what the provider received: the fake key must have arrived
// (Pansophical passes keys through) in the header the SDK uses, and an Azure client's
// deployment path and api-version query must arrive unchanged. Together with noKeyAnywhere:
// the key goes to the provider and never to disk.
func (r *run) checkKeyReachedProvider(mode string) {
	r.t.Helper()
	seen := r.model.Seen()
	if len(seen) == 0 {
		r.t.Fatal("the provider received no requests")
	}
	for _, s := range seen {
		switch {
		case strings.HasPrefix(mode, "azure"):
			if s.APIKey != fakeKey {
				r.t.Errorf("the Azure api-key header did not reach the provider: %q", s.APIKey)
			}
			if !strings.HasSuffix(s.Path, "/openai/deployments/scripted/chat/completions") {
				r.t.Errorf("Azure path changed on the way: %q", s.Path)
			}
			if s.Query != "api-version=2024-10-21" {
				r.t.Errorf("Azure api-version query changed on the way: %q", s.Query)
			}
		case strings.HasPrefix(mode, "anthropic"):
			// Newer Anthropic SDKs send the key as a bearer token, older ones as x-api-key.
			if s.XKey != fakeKey && s.Bearer != "Bearer "+fakeKey {
				r.t.Errorf("the key did not reach the provider (x-api-key %q, Authorization %q)", s.XKey, s.Bearer)
			}
		default:
			if s.Bearer != "Bearer "+fakeKey {
				r.t.Errorf("the Authorization header did not reach the provider: %q", s.Bearer)
			}
		}
	}
}

func TestSDKFixtures(t *testing.T) {
	py := python()
	agent := fixtureDir("python", "agent.py")
	for _, c := range []struct {
		mode    string
		modules []string
	}{
		{"openai-chat", []string{"openai"}},
		{"openai-chat-stream", []string{"openai"}},
		{"openai-responses", []string{"openai"}},
		{"openai-responses-stream", []string{"openai"}},
		{"anthropic", []string{"anthropic"}},
		{"anthropic-stream", []string{"anthropic"}},
		// The Azure OpenAI client ignores OPENAI_BASE_URL; the fixture points it at the proxy by hand.
		{"azure-chat", []string{"openai"}},
		{"azure-chat-stream", []string{"openai"}},
		// LiteLLM as the client library (its api_base setting), on every pull request on Linux (note 0016).
		{"litellm", []string{"litellm"}},
		{"litellm-stream", []string{"litellm"}},
	} {
		t.Run("python/"+c.mode, func(t *testing.T) {
			if strings.HasPrefix(c.mode, "litellm") {
				needExtra(t, pyHas(py, c.modules...), "python with litellm (requirements-extra.txt)")
			}
			need(t, pyHas(py, c.modules...), "python with "+strings.Join(c.modules, ", "))
			r := newRun(t, scripted.Standard)
			if strings.HasPrefix(c.mode, "azure") {
				r.openaiPath = "" // an Azure resource address has no /v1
			}
			out, err := r.record([]string{"--no-encrypt", "--no-otel"}, py, agent, c.mode)
			if err != nil {
				t.Fatalf("record failed: %v\n%s", err, out)
			}
			r.check()
			r.checkKeyReachedProvider(c.mode)
		})
	}
	for _, mode := range []string{"openai-chat", "openai-chat-stream", "azure-chat", "azure-chat-stream"} {
		t.Run("node/"+mode, func(t *testing.T) {
			node, err := exec.LookPath("node")
			_, statErr := os.Stat(fixtureDir("node", "node_modules", "openai"))
			need(t, err == nil && statErr == nil, "node with fixtures/node/node_modules (npm ci)")
			r := newRun(t, scripted.Standard)
			if strings.HasPrefix(mode, "azure") {
				r.openaiPath = "" // an Azure resource address has no /v1
			}
			out, err := r.record([]string{"--no-encrypt", "--no-otel"}, node, fixtureDir("node", "agent.mjs"), mode)
			if err != nil {
				t.Fatalf("record failed: %v\n%s", err, out)
			}
			r.check()
			r.checkKeyReachedProvider(mode)
		})
	}
}

// TestEncryptedByDefault runs one fixture with the default (encrypted)
// recording and reads it back with the recording key.
func TestEncryptedByDefault(t *testing.T) {
	py := python()
	need(t, pyHas(py, "openai"), "python with openai")
	r := newRun(t, scripted.Standard)
	out, err := r.record([]string{"--no-otel"}, py, fixtureDir("python", "agent.py"), "openai-chat")
	if err != nil {
		t.Fatalf("record failed: %v\n%s", err, out)
	}
	if !r.session().Encrypted() {
		t.Fatal("the default recording is not encrypted")
	}
	r.check()
}

// TestComparerCatchesDifferences proves the answer-key comparison can fail:
// a missing call, an extra call, changed arguments, a changed name, a swapped
// order and a missing or doubled result must each be reported.
func TestComparerCatchesDifferences(t *testing.T) {
	a := toolCall{ID: "1", Name: "add", Arguments: `{"a":2,"b":3}`}
	b := toolCall{ID: "2", Name: "lookup", Arguments: `{"city":"Zürich"}`}
	ok := map[string]int{"1": 1, "2": 1}
	if d := differences([]toolCall{a, b}, []toolCall{a, b}, ok, false); len(d) != 0 {
		t.Fatalf("identical input reported as different: %v", d)
	}
	changed := toolCall{ID: "2", Name: "lookup", Arguments: `{"city":"Zurich"}`}
	renamed := toolCall{ID: "2", Name: "lookup2", Arguments: b.Arguments}
	for name, c := range map[string]struct {
		got     []toolCall
		results map[string]int
	}{
		"missing call":   {[]toolCall{a}, ok},
		"extra call":     {[]toolCall{a, b, a}, ok},
		"changed args":   {[]toolCall{a, changed}, ok},
		"changed name":   {[]toolCall{a, renamed}, ok},
		"swapped order":  {[]toolCall{b, a}, ok},
		"missing result": {[]toolCall{a, b}, map[string]int{"1": 1}},
		"doubled result": {[]toolCall{a, b}, map[string]int{"1": 2, "2": 1}},
	} {
		if d := differences([]toolCall{a, b}, c.got, c.results, false); len(d) == 0 {
			t.Errorf("%s: not detected", name)
		}
	}
}

// freePort returns a loopback port nothing is listening on.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// mcpCall is one MCP tools/call as the fixture server ran it or the recording shows it.
type mcpCall struct {
	Name    string
	IsError bool
}

func mcpAnswerKey(t *testing.T, path string) []mcpCall {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a log file this test made
	if err != nil {
		t.Fatalf("the MCP fixture server wrote no tool log: %v", err)
	}
	var out []mcpCall
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Name    string `json:"name"`
			IsError bool   `json:"is_error"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, mcpCall(e))
	}
	return out
}

// checkMCP compares the recording's MCP records with the server's own log.
func checkMCP(t *testing.T, r *run) {
	t.Helper()
	records, err := r.session().Records()
	if err != nil {
		t.Fatal(err)
	}
	var got []mcpCall
	seen := map[string]int{}
	for _, rc := range records {
		seen[rc.Type]++
		if rc.Type != "pansophical.mcp_tool_call" {
			continue
		}
		var b struct {
			Name    string `json:"tool_name"`
			IsError bool   `json:"is_error"`
		}
		if err := json.Unmarshal(rc.Body, &b); err != nil {
			t.Fatal(err)
		}
		got = append(got, mcpCall(b))
	}
	if key := mcpAnswerKey(t, r.toolLog); !reflect.DeepEqual(key, got) {
		t.Errorf("MCP tool calls differ.\n server ran: %+v\n recorded:   %+v", key, got)
	}
	for _, typ := range []string{"pansophical.mcp_initialize", "pansophical.mcp_tool_list"} {
		if seen[typ] != 1 {
			t.Errorf("%s recorded %d times, want 1", typ, seen[typ])
		}
	}
	rep, _, err := r.session().Verify(adr.VerifyOptions{})
	if err != nil || !rep.Intact() || !rep.Sealed {
		t.Errorf("verify: err=%v report=%+v", err, rep)
	}
}

func TestMCPStdio(t *testing.T) {
	py := python()
	need(t, pyHas(py, "mcp"), "python with mcp")
	fx := fixtureDir("python", "mcp_fixture.py")
	r := newRun(t, scripted.Standard)
	c := exec.CommandContext(t.Context(), py, fx, "client-stdio", binary, "mcp", "--out", r.out, "--no-encrypt", //nolint:gosec // fixed arguments in a test
		"--", py, fx, "server-stdio")
	c.Env = append(os.Environ(), "PANSOPHICAL_HOME="+r.home, "PANSOPHICAL_OUT=", "CONFORMANCE_TOOL_LOG="+r.toolLog)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("client failed: %v\n%s", err, out)
	}
	checkMCP(t, r)
}

func TestMCPHTTP(t *testing.T) {
	if runtimeIsWindows() {
		t.Skip("stopping the HTTP proxy needs a signal; the stdio mode covers Windows")
	}
	py := python()
	need(t, pyHas(py, "mcp"), "python with mcp")
	fx := fixtureDir("python", "mcp_fixture.py")
	r := newRun(t, scripted.Standard)
	env := append(os.Environ(), "PANSOPHICAL_HOME="+r.home, "PANSOPHICAL_OUT=", "CONFORMANCE_TOOL_LOG="+r.toolLog)

	port := freePort(t)
	srv := exec.CommandContext(t.Context(), py, fx, "server-http", fmt.Sprint(port)) //nolint:gosec // fixed arguments in a test
	srv.Env = env
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	deadline := time.Now().Add(30 * time.Second)
	for {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the MCP fixture server did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}

	px := exec.CommandContext(t.Context(), binary, "mcp", "--out", r.out, "--no-encrypt", //nolint:gosec // the binary was built by this test
		"--http", fmt.Sprintf("http://127.0.0.1:%d/mcp", port), "--listen", "127.0.0.1:0")
	px.Env = env
	stdout, err := px.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := px.Start(); err != nil {
		t.Fatal(err)
	}
	proxyURL, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("no proxy URL: %v", err)
	}
	proxyURL = strings.TrimSpace(proxyURL)
	cl := exec.CommandContext(t.Context(), py, fx, "client-http", proxyURL) //nolint:gosec // fixed arguments in a test
	cl.Env = env
	if out, err := cl.CombinedOutput(); err != nil {
		_ = px.Process.Signal(os.Interrupt)
		t.Fatalf("client failed: %v\n%s", err, out)
	}
	if err := px.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := px.Wait(); err != nil {
		t.Fatalf("proxy did not stop cleanly: %v", err)
	}
	checkMCP(t, r)
}

// TestOpenTelemetryIntake sends the same spans with the official Python
// exporters over OTLP/HTTP (protobuf) and over OTLP/gRPC, to the one address
// `record` sets, and checks the recording against what was sent.
func TestOpenTelemetryIntake(t *testing.T) {
	for _, transport := range []struct{ name, module string }{
		{"http", "opentelemetry.exporter.otlp.proto.http.trace_exporter"},
		{"grpc", "opentelemetry.exporter.otlp.proto.grpc.trace_exporter"},
	} {
		t.Run(transport.name, func(t *testing.T) { openTelemetryIntake(t, transport.name, transport.module) })
	}
}

func openTelemetryIntake(t *testing.T, transport, module string) {
	py := python()
	need(t, pyHas(py, "opentelemetry.sdk.trace", module), "python with the OpenTelemetry SDK and the OTLP/"+transport+" exporter")
	r := newRun(t, scripted.Standard)
	out, err := r.record([]string{"--no-encrypt"}, py, fixtureDir("python", "otel_spans.py"), transport)
	if err != nil {
		t.Fatalf("record failed: %v\n%s", err, out)
	}
	b, err := os.ReadFile(r.toolLog)
	if err != nil {
		t.Fatal(err)
	}
	var wantTypes []string
	var wantTools []mcpCall
	hashes := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Operation string  `json:"operation"`
			Tool      *string `json:"tool"`
			Arguments *string `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Operation {
		case "invoke_agent":
			wantTypes = append(wantTypes, "pansophical.span_agent")
		case "chat":
			wantTypes = append(wantTypes, "pansophical.span_model_call")
		case "execute_tool":
			wantTypes = append(wantTypes, "pansophical.span_tool_call")
			wantTools = append(wantTools, mcpCall{Name: *e.Tool})
			sum := sha256.Sum256([]byte(*e.Arguments))
			hashes[*e.Tool] = "sha256:" + hex.EncodeToString(sum[:])
		}
	}
	records, err := r.session().Records()
	if err != nil {
		t.Fatal(err)
	}
	var gotTypes []string
	var gotTools []mcpCall
	for _, rc := range records {
		if !strings.HasPrefix(rc.Type, "pansophical.span_") {
			continue
		}
		gotTypes = append(gotTypes, rc.Type)
		if rc.Type == "pansophical.span_tool_call" {
			gotTools = append(gotTools, mcpCall{Name: rc.Action.Name})
			if want := hashes[rc.Action.Name]; rc.Action.ArgsRawHash != want {
				t.Errorf("%s arguments hash = %q, want %q", rc.Action.Name, rc.Action.ArgsRawHash, want)
			}
		}
	}
	slices.Sort(wantTypes)
	slices.Sort(gotTypes)
	if !reflect.DeepEqual(wantTypes, gotTypes) {
		t.Errorf("span records differ.\n sent:     %v\n recorded: %v", wantTypes, gotTypes)
	}
	if !reflect.DeepEqual(wantTools, gotTools) {
		t.Errorf("tool spans differ.\n sent:     %v\n recorded: %v", wantTools, gotTools)
	}
}

// TestLangChain4j runs the Java fixture (LangChain4j on the OpenAI API).
func TestLangChain4j(t *testing.T) {
	mvn, err := exec.LookPath("mvn")
	_, javaErr := exec.LookPath("java")
	need(t, err == nil && javaErr == nil, "java and mvn on PATH")
	r := newRun(t, scripted.Standard)
	out, err := r.record([]string{"--no-encrypt", "--no-otel"}, mvn, "-q", "-B", "-e", "-f", fixtureDir("java", "pom.xml"), "compile", "exec:java")
	if err != nil {
		t.Fatalf("record failed: %v\n%s", err, out)
	}
	r.check()
}

// TestProviderErrorsAreRetriedAndRecorded: the provider rate-limits the first two
// requests; the SDK retries; the agent finishes; the tool calls in the recording
// still equal the fixture's own log, and the failed attempts are recorded, not hidden.
func TestProviderErrorsAreRetriedAndRecorded(t *testing.T) {
	py := python()
	need(t, pyHas(py, "openai"), "python with openai")
	r, failures := newFlakyRun(t, scripted.Standard, 2, 429)
	out, err := r.record([]string{"--no-encrypt", "--no-otel"}, py, fixtureDir("python", "agent.py"), "openai-chat")
	if err != nil {
		t.Fatalf("record failed: %v\n%s", err, out)
	}
	if failures() != 2 {
		t.Fatalf("provider failed %d requests, want 2", failures())
	}
	key := r.answerKey()
	rec := r.session()
	got, results, modelCalls := recorded(t, rec)
	for _, d := range differences(key, got, results, false) {
		t.Error(d)
	}
	t.Logf("model calls recorded = %d (provider served %d, failed %d)", modelCalls, r.model.Requests(), failures())
	if want := r.model.Requests() + failures(); modelCalls != want {
		t.Errorf("model calls recorded = %d, want %d (served) + %d (failed attempts) = %d", modelCalls, r.model.Requests(), failures(), want)
	}
}

func TestComparerWithoutCallIDs(t *testing.T) {
	a := toolCall{Name: "add", Arguments: `{"a":2,"b":3}`}
	b := toolCall{Name: "lookup", Arguments: `{"city":"Zürich"}`}
	withIDs := []toolCall{{ID: "x1", Name: a.Name, Arguments: a.Arguments}, {ID: "x2", Name: b.Name, Arguments: b.Arguments}}
	if d := differences([]toolCall{a, b}, withIDs, map[string]int{"x1": 1, "x2": 1}, true); len(d) != 0 {
		t.Fatalf("identical calls reported as different: %v", d)
	}
	for name, results := range map[string]map[string]int{"missing result": {"x1": 1}, "doubled result": {"x1": 2, "x2": 1}} {
		if d := differences([]toolCall{a, b}, withIDs, results, true); len(d) == 0 {
			t.Errorf("%s: not detected", name)
		}
	}
	if d := differences([]toolCall{a, b}, withIDs[:1], map[string]int{"x1": 1}, true); len(d) == 0 {
		t.Error("missing call: not detected")
	}
}
