// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// TestClientStopsReadingAStream is the case other tools lose data on: the
// agent reads part of a streamed reply and walks away (a closed connection or
// a broken-out loop). What the provider had sent so far, including the pieces
// of a tool call, must be kept, the record must say the client closed it, and
// the session must seal and verify (decision note 0021, P1).
func TestClientStopsReadingAStream(t *testing.T) {
	chunks := []string{
		`{"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":"Let me look that up. "}}]}`,
		`{"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":""}}]}}]}`,
		`{"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}`,
		`{"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]}}]}`,
		`{"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	}
	const sentBeforeStop = 3 // the client walks away after reading this many
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i, c := range chunks {
			if i == sentBeforeStop {
				select { // the provider is slow; the client leaves while it waits
				case <-release:
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Second):
				}
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", c); err != nil {
				return
			}
			fl.Flush()
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	t.Cleanup(up.Close)

	out := t.TempDir()
	base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out)

	for _, how := range []string{"closes the connection", "breaks out of its loop"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/chat/completions", strings.NewReader(`{"model":"gpt-test","stream":true,"messages":[{"role":"user","content":"weather?"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		// Read exactly the first sentBeforeStop events, then stop.
		buf := make([]byte, 0, 4096)
		one := make([]byte, 1)
		for events := 0; events < sentBeforeStop; {
			if _, err := resp.Body.Read(one); err != nil {
				t.Fatalf("%s: read: %v", how, err)
			}
			buf = append(buf, one[0])
			if strings.HasSuffix(string(buf), "\n\n") {
				events++
			}
		}
		if how == "closes the connection" {
			http.DefaultTransport.(*http.Transport).CloseIdleConnections()
		}
		_ = resp.Body.Close() // both end the same way on the wire: the client's side goes away
		time.Sleep(200 * time.Millisecond)
	}
	close(release)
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
	var calls []adr.Record
	var tools []adr.Record
	for _, rec := range recs {
		switch rec.Type {
		case "pansophical.model_call":
			calls = append(calls, rec)
		case "pansophical.tool_requested":
			tools = append(tools, rec)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("model calls recorded = %d, want 2", len(calls))
	}
	for i, rec := range calls {
		var b struct {
			Stream bool   `json:"stream"`
			Status int    `json:"status"`
			Error  string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body, &b); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.Error, "client") {
			t.Errorf("call %d: the record does not say the client closed the stream: error = %q", i, b.Error)
		}
		if !b.Stream || b.Status != 200 {
			t.Errorf("call %d: stream=%v status=%d, want a streamed 200", i, b.Stream, b.Status)
		}
		var reply []byte
		for _, bl := range rec.Blobs {
			if bl.Role == "response" {
				if reply, err = r.ReadBlob(bl.Hash); err != nil {
					t.Fatal(err)
				}
			}
		}
		got := string(reply)
		for _, want := range []string{"Let me look that up.", `"name":"lookup"`, `{\"city\":`} {
			if !strings.Contains(got, want) {
				t.Errorf("call %d: the kept reply lacks %q:\n%s", i, want, got)
			}
		}
		if strings.Contains(got, "Paris") {
			t.Errorf("call %d: the kept reply has data the client never received:\n%s", i, got)
		}
	}
	// The pieces of the tool call that did arrive are recorded as a tool request.
	if len(tools) != 2 {
		t.Fatalf("tool requests recorded = %d, want 2 (one per call)", len(tools))
	}
	for _, rec := range tools {
		if rec.Action == nil || rec.Action.Name != "lookup" {
			t.Errorf("tool request = %+v", rec.Action)
		}
		var b struct {
			Arguments string `json:"arguments"`
		}
		_ = json.Unmarshal(rec.Body, &b)
		if b.Arguments != `{"city":` && !strings.HasPrefix(b.Arguments, `{"city":`) {
			t.Errorf("the partial arguments were not kept: %q", b.Arguments)
		}
	}
}
