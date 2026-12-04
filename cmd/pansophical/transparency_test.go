// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// transparentUpstream answers the cases of the transparency test (decision
// note 0010, section 7). cancelled gets a value when a client goes away
// in the middle of /v1/hang; /v1/long streams for long.
func transparentUpstream(t *testing.T, cancelled chan<- struct{}, long time.Duration) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h := w.Header()
		switch r.URL.Path {
		case "/v1/rate":
			h.Set("Content-Type", "application/json")
			h.Set("Retry-After", "7")
			h.Set("X-Ratelimit-Remaining-Requests", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
		case "/v1/fail":
			h.Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"type":"server_error","message":"upstream broke"}}`)
		case "/v1/overloaded":
			h.Set("Content-Type", "text/plain")
			h.Set("Retry-After", "30")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "overloaded\n")
		case "/v1/echo":
			sum := sha256.Sum256(body)
			h.Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"len":%d,"sha256":%q}`, len(body), hex.EncodeToString(sum[:]))
		case "/v1/hang":
			h.Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"start\"}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				cancelled <- struct{}{}
			case <-time.After(30 * time.Second):
			}
		case "/v1/long":
			h.Set("Content-Type", "text/event-stream")
			end := time.Now().Add(long)
			for i := 0; time.Now().Before(end); i++ {
				if _, err := fmt.Fprintf(w, "data: {\"i\":%d}\n\n", i); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				time.Sleep(time.Second)
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	return up
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func fetch(t *testing.T, url string, body []byte) reply {
	t.Helper()
	r, err := fetchErr(t.Context(), url, body)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func fetchErr(ctx context.Context, url string, body []byte) (reply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return reply{}, err //nolint:wrapcheck // test
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return reply{}, err //nolint:wrapcheck // test
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	resp.Header.Del("Date")                               // the only header that may differ between two replies
	return reply{resp.StatusCode, resp.Header, data}, err //nolint:wrapcheck // test
}

func startTransparencyProxy(t *testing.T, up string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	base, stop, stderr := startProxy(t, "--upstream", up+"/v1", "--provider", "openai", "--out", filepath.Join(home, "sessions"), "--no-report")
	t.Cleanup(func() {
		if code := stop(); code != 0 {
			t.Errorf("proxy exit %d: %s", code, stderr.String())
		}
	})
	return base
}

// The agent sees exactly what it would see without Pansophical: status,
// headers and body, byte for byte.
func TestTransparency(t *testing.T) {
	cancelled := make(chan struct{}, 2)
	up := transparentUpstream(t, cancelled, 0)
	base := startTransparencyProxy(t, up.URL)

	big := bytes.Repeat([]byte(`{"x":"0123456789abcdef"}`), 20<<20/24+1)[:20<<20]
	for _, tc := range []struct {
		name, path string
		body       []byte
	}{
		{"429 with Retry-After", "/rate", []byte(chatBody)},
		{"500", "/fail", []byte(chatBody)},
		{"503 with Retry-After", "/overloaded", []byte(chatBody)},
		{"20 MiB request body", "/echo", big},
	} {
		t.Run(tc.name, func(t *testing.T) {
			direct := fetch(t, up.URL+"/v1"+tc.path, tc.body)
			through := fetch(t, base+tc.path, tc.body)
			if !reflect.DeepEqual(direct, through) {
				t.Errorf("direct:  %d %v %.200s\nthrough: %d %v %.200s",
					direct.status, direct.header, direct.body, through.status, through.header, through.body)
			}
		})
	}
	if want := fmt.Sprintf(`"len":%d`, len(big)); !strings.Contains(string(fetch(t, base+"/echo", big).body), want) {
		t.Error("the 20 MiB body did not reach the upstream whole")
	}

	// A request the agent cancels is cancelled at the upstream too.
	t.Run("cancelled request", func(t *testing.T) {
		for _, url := range []string{up.URL + "/v1/hang", base + "/hang"} {
			ctx, cancel := context.WithCancel(t.Context())
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(chatBody))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			line, err := bufio.NewReader(resp.Body).ReadString('\n')
			if err != nil || !strings.Contains(line, "start") {
				t.Errorf("%s: first event %q %v", url, line, err)
			}
			cancel()
			_ = resp.Body.Close()
			select {
			case <-cancelled:
			case <-time.After(5 * time.Second):
				t.Errorf("%s: the upstream never saw the cancellation", url)
			}
		}
	})
}

// TestLongStream streams for PANSOPHICAL_LONG_STREAM (10m in the nightly
// workflow) and compares the bytes; it is skipped otherwise.
func TestLongStream(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("PANSOPHICAL_LONG_STREAM"))
	if err != nil || d <= 0 {
		t.Skip("set PANSOPHICAL_LONG_STREAM, for example 10m")
	}
	up := transparentUpstream(t, nil, d)
	base := startTransparencyProxy(t, up.URL)
	type result struct {
		r   reply
		err error
	}
	direct := make(chan result, 1)
	go func() {
		r, err := fetchErr(t.Context(), up.URL+"/v1/long", nil)
		direct <- result{r, err}
	}()
	through := fetch(t, base+"/long", nil)
	res := <-direct
	if res.err != nil {
		t.Fatal(res.err)
	}
	dr := res.r
	// The two streams ran side by side, so they may differ by one event
	// at most; compare the common prefix and the ends.
	n := min(len(dr.body), len(through.body))
	if dr.status != through.status || !reflect.DeepEqual(dr.header, through.header) ||
		!bytes.Equal(dr.body[:n-len("data: [DONE]\n\n")], through.body[:n-len("data: [DONE]\n\n")]) ||
		!bytes.HasSuffix(through.body, []byte("data: [DONE]\n\n")) {
		t.Errorf("long stream differs: direct %d bytes, through %d bytes", len(dr.body), len(through.body))
	}
}
