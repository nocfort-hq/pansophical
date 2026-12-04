// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// While recording works, --require-record changes nothing for the agent.
func TestRequireRecordForwardsWhileHealthy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	up := mockUpstream(t)
	out := filepath.Join(home, "sessions")
	base, stop, stderr := startProxy(t, "--upstream", up.URL+"/v1", "--provider", "openai", "--out", out, "--require-record")
	if status, body := post(t, base+"/chat/completions", `{"model":"gpt-test","messages":[]}`, nil); status != 200 || !strings.Contains(body, "gpt-test") {
		t.Fatalf("call = %d %s", status, body)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	_, recs := sessionRecords(t, out)
	var start map[string]any
	_ = json.Unmarshal(recs[1].Body, &start)
	if start["require_record"] != true {
		t.Errorf("process_start = %v", start)
	}
}

func TestLineWriterKeepsLinesWhole(t *testing.T) {
	var buf bytes.Buffer
	lw := &lineWriter{w: &buf}
	_, _ = lw.Write([]byte(`{"a":`))
	_ = lw.writeLine([]byte("REFUSAL\n"))
	_, _ = lw.Write([]byte("1}\n{\"b\""))
	lw.flush()
	if got := buf.String(); got != "REFUSAL\n{\"a\":1}\n{\"b\"" {
		t.Errorf("got %q", got)
	}
}

func TestCopyLinesRefuses(t *testing.T) {
	var dst, tee bytes.Buffer
	var mu sync.Mutex
	var refused []string
	src := strings.NewReader("keep 1\nrefuse me\nkeep 2")
	copyLines(&dst, src, &tee, func(line []byte) bool {
		if bytes.HasPrefix(line, []byte("refuse")) {
			mu.Lock()
			refused = append(refused, string(line))
			mu.Unlock()
			return true
		}
		return false
	})
	if dst.String() != "keep 1\nkeep 2" || tee.String() != dst.String() || len(refused) != 1 {
		t.Errorf("dst %q tee %q refused %q", dst.String(), tee.String(), refused)
	}
}
