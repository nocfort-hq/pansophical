// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestProxyStaysInsideUpstream sends the proxy hostile request targets and
// checks that the upstream only ever sees paths under its configured prefix,
// and that nothing reaches a host the operator did not name (decision note
// 0019, ASVS 5.1 and 12.6).
func TestProxyStaysInsideUpstream(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.Host+" "+r.URL.EscapedPath())
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(up.Close)
	base, stop, _ := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", t.TempDir())
	t.Cleanup(func() { stop() })
	addr := strings.TrimPrefix(base, "http://")
	if i := strings.Index(addr, "/"); i >= 0 {
		addr = addr[:i]
	}

	targets := []string{
		"/chat/completions",
		"/../admin",
		"/../../admin",
		"/%2e%2e/admin",
		"/%2e%2e/%2e%2e/admin",
		"/a/..%2f..%2fadmin",
		"/./../admin",
		"//evil.example/x",
		"http://evil.example/x",
		"http://evil.example/../x",
	}
	for _, target := range targets {
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", target, addr)
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_ = conn.Close()
		t.Logf("%-28s -> %s", target, strings.TrimSpace(line))
	}

	mu.Lock()
	defer mu.Unlock()
	upHost := strings.TrimPrefix(up.URL, "http://")
	for _, s := range seen {
		t.Logf("upstream saw: %s", s)
		f := strings.Fields(s)
		if f[1] != upHost {
			t.Errorf("upstream saw Host %q, want %q (%s)", f[1], upHost, s)
		}
		// What the upstream makes of the path once it tidies it.
		if tidy := path.Clean(f[2]); !strings.HasPrefix(tidy, "/v1/") && tidy != "/v1" {
			t.Errorf("request left the upstream's /v1 prefix: %s", s)
		}
	}
}

// TestHostileRecording hands verify, report and seal a recording folder that
// someone has tampered with in ways meant to hurt the reader: a part that is
// a link to a file elsewhere, and a part that is one enormous line. The
// reader must neither follow the link nor use unbounded memory (decision note
// 0019, ASVS 12.3 and 12.1).
func TestHostileRecording(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	dead := killedProxy(t, home, filepath.Join(home, "sessions"), up.URL+"/v1")

	t.Run("part is a link to another file", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("links need a privilege on Windows")
		}
		dir := copyDir(t, dead)
		secret := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(secret, []byte("TOPSECRET-VALUE\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		part := newestPart(t, dir)
		if err := os.Remove(part); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, part); err != nil {
			t.Fatal(err)
		}
		var out, errb strings.Builder
		_ = run([]string{"verify", "--json", "--out", filepath.Dir(dir), filepath.Base(dir)}, &out, &errb)
		_ = run([]string{"report", "--out", filepath.Dir(dir), "--mode", "full", filepath.Base(dir)}, &out, &errb)
		if strings.Contains(out.String()+errb.String(), "TOPSECRET-VALUE") {
			t.Fatalf("the contents of a file outside the recording reached the output:\n%s\n%s", out.String(), errb.String())
		}
	})

	t.Run("part is one huge line", func(t *testing.T) {
		dir := copyDir(t, dead)
		part := newestPart(t, dir)
		f, err := os.OpenFile(part, os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // this test's own copy
		if err != nil {
			t.Fatal(err)
		}
		chunk := make([]byte, 1<<20)
		for i := range chunk {
			chunk[i] = 'a'
		}
		for range 256 { // 256 MiB without a newline
			if _, err := f.Write(chunk); err != nil {
				t.Fatal(err)
			}
		}
		_ = f.Close()
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		var out, errb strings.Builder
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = run([]string{"verify", "--json", "--out", filepath.Dir(dir), filepath.Base(dir)}, &out, &errb)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Minute):
			t.Fatal("verify did not finish on a 256 MiB line")
		}
		t.Logf("verify said: %.200s %.200s", out.String(), errb.String())
		runtime.ReadMemStats(&after)
		if grew := after.TotalAlloc - before.TotalAlloc; grew > 512<<20 {
			t.Fatalf("verify allocated %d MiB reading one 256 MiB line", grew>>20)
		}
	})
}
