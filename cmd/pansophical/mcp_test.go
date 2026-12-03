// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nocfort-hq/pansophical/internal/mcp"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

var fakeMCPToken = "ghp_" + strings.Repeat("Mc9x", 9)

// fakeMCPServer answers initialize, tools/list and tools/call on stdio,
// then exits with code 5 when stdin closes.
func fakeMCPServer() int {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var m struct {
			ID     jsontext.Value `json:"id"`
			Method string         `json:"method"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		var result string
		switch m.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","serverInfo":{"name":"fake-files","version":"0.1"},"capabilities":{"tools":{}}}`
		case "tools/list":
			result = `{"tools":[{"name":"read_file","description":"Reads a file"}]}`
		case "tools/call":
			result = `{"content":[{"type":"text","text":"file body"}]}`
		default:
			result = `{}`
		}
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", m.ID, result)
	}
	return 5
}

func TestMCPStdioEndToEnd(t *testing.T) {
	home := t.TempDir()
	out := filepath.Join(home, "sessions")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"clientInfo":{"name":"test-client"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/etc/hosts","auth":"` + fakeMCPToken + `"}}}`,
	}, "\n") + "\n"

	cmd := exec.CommandContext(t.Context(), os.Args[0], "mcp", "--out", out, "--", os.Args[0], "fake-mcp-server") //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), "PANSOPHICAL_TEST_CLI=1", "PANSOPHICAL_HOME="+home, "PANSOPHICAL_PARENT_SESSION=20261203-100000-abcdef12")
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if code := cmd.ProcessState.ExitCode(); code != 5 {
		t.Fatalf("exit code = %d (%v), want 5 (the server's); stderr:\n%s", code, err, stderr.String())
	}
	// The client sees exactly what the server wrote.
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"fake-files"`) || !strings.Contains(lines[2], "file body") {
		t.Errorf("client got:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "recorded 1 MCP tool call(s)") {
		t.Errorf("summary missing: %s", stderr.String())
	}

	infos, _ := session.List(out)
	if len(infos) != 1 || !infos[0].Sealed || infos[0].ExitCode == nil || *infos[0].ExitCode != 5 {
		t.Fatalf("session = %+v", infos)
	}
	var vout bytes.Buffer
	t.Setenv("PANSOPHICAL_HOME", home)
	if code := run([]string{"verify", infos[0].Dir}, &vout, io.Discard); code != exitOK {
		t.Fatalf("verify = %d:\n%s", code, vout.String())
	}
	assertNoSecret(t, infos[0].Dir, fakeMCPToken)
	all, _ := os.ReadFile(filepath.Join(infos[0].Dir, "part-0001.jsonl"))
	for _, want := range []string{mcp.TypeInitialize, mcp.TypeToolList, mcp.TypeToolCall, `"parent_session":"20261203-100000-abcdef12"`, `"target":"mcp:fake-files"`} {
		if !bytes.Contains(all, []byte(want)) {
			t.Errorf("recording lacks %s", want)
		}
	}
}

func assertNoSecret(t *testing.T, dir, secret string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := os.ReadFile(p) //nolint:gosec // test
		if strings.HasSuffix(p, ".gz") {
			hexSum := strings.TrimSuffix(filepath.Base(p), ".gz")
			data, err = session.ReadBlob(dir, "sha256:"+hexSum)
			if err != nil {
				t.Fatal(err)
			}
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("%s contains a credential", p)
		}
		return nil
	})
}

func TestMCPHTTPExchanges(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Mcp-Session-Id", "s-1")
		if bytes.Contains(body, []byte("tools/call")) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n"+
				"data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"content\":[]}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"serverInfo":{"name":"remote"}}}`)
	}))
	defer up.Close()

	sess, signer := testSession(t)
	rec := mcp.NewRecorder(sess, 0, nil)
	u, _ := url.Parse(up.URL + "/mcp")
	h, err := proxy.New(proxy.Options{Secret: "s3cr3t", Single: &proxy.Route{Provider: "mcp", Upstream: u}, Sink: func(ex *proxy.Exchange) { submitExchange(rec, ex) }})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(h)
	defer px.Close()
	for _, b := range []string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"clientInfo":{"name":"web-client"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{}}}`,
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, px.URL+"/s3cr3t", strings.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+fakeMCPToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.Header.Get("Mcp-Session-Id") != "s-1" {
			t.Error("session header not passed through")
		}
	}
	px.Close() // waits for the handlers, which hand exchanges to the recorder after replying
	stats := rec.Close()
	_ = sess.Close("completed")
	if stats.ToolCalls != 1 || stats.Requests != 1 || rec.Counted()["notifications/progress"] != 1 {
		t.Errorf("stats = %+v counted %v", stats, rec.Counted())
	}
	parts, _ := session.PartFiles(sess.Dir())
	if rep, _ := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: trusted(signer)}); !rep.Clean() {
		t.Errorf("verify: %+v", rep)
	}
	assertNoSecret(t, sess.Dir(), fakeMCPToken)
}

func TestMCPUsage(t *testing.T) {
	for _, args := range [][]string{{"mcp"}, {"mcp", "--http", "http://x", "--", "srv"}, {"mcp", "--http", "ftp://x"}, {"mcp", "--http", "http://x", "--listen", "0.0.0.0:9000"}} {
		var stderr bytes.Buffer
		if code := run(args, io.Discard, &stderr); code != exitUsage {
			t.Errorf("%v: code %d, stderr %s", args, code, stderr.String())
		}
	}
}

func testSession(t *testing.T) (*session.Session, *adr.Ed25519Signer) {
	t.Helper()
	_, priv, err := adr.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := adr.NewEd25519Signer(priv)
	if err != nil {
		t.Fatal(err)
	}
	s, err := session.Create(session.Options{Out: t.TempDir(), Signer: signer, Producer: adr.Producer{Name: "pansophical", Version: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, signer
}

func trusted(s *adr.Ed25519Signer) map[string]ed25519.PublicKey {
	return map[string]ed25519.PublicKey{s.KeyID(): s.PublicKey()}
}
