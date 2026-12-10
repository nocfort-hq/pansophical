// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

var fixedNow = func() time.Time { return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC) }

// Fake values that must never appear on redacted or summary pages.
const (
	leakPrompt   = "PROMPT-must-not-leak-7f3a"
	leakAnswer   = "ANSWER-must-not-leak-91bc"
	leakArgs     = "ARGS-must-not-leak-c0de"
	leakResult   = "RESULT-must-not-leak-5e5e"
	leakIdentity = "user-must-not-leak@example.test"
	leakError    = "ERROR-must-not-leak-dead"
	leakCommand  = "--prompt=COMMAND-must-not-leak"
)

func rec(seq int64, typ string, body any, opts ...func(*adr.Record)) adr.Record {
	b, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	r := adr.Record{
		V: adr.Version, ID: fmt.Sprintf("id-%d", seq), ChainID: "chain", Seq: seq,
		TS:   time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC).Add(time.Duration(seq) * 250 * time.Millisecond).Format(time.RFC3339Nano),
		Type: typ, Body: b, Hash: fmt.Sprintf("sha256:%064x", seq), KID: "hybrid:test", Alg: adr.AlgHybrid,
	}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sample is a small recording with one of everything.
func sample() Input {
	reqBlob := []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"` + leakPrompt + `"}]}`)
	respBlob := []byte(`{"choices":[{"message":{"content":"` + leakAnswer + `"}}]}`)
	blobs := map[string][]byte{
		"sha256:" + hashHex(string(reqBlob)):  reqBlob,
		"sha256:" + hashHex(string(respBlob)): respBlob,
	}
	records := []adr.Record{
		rec(0, "adr.chain.start", map[string]any{"keys": []any{map[string]any{"kid": "hybrid:test", "alg": adr.AlgHybrid, "public_key": "AAAA"}}}),
		rec(1, "pansophical.process_start", map[string]any{"command": []string{"/usr/bin/python3", "agent.py", leakCommand}, "encryption": "off", "os": "linux/amd64",
			"upstreams": map[string]string{"openai": "https://api.example.test/v1?token=x"}}),
		rec(2, "pansophical.model_call", map[string]any{
			"provider": "openai", "api": "chat_completions", "model": "gpt-test", "status": 200, "latency_ms": 120,
			"input_tokens": 12, "output_tokens": 5, "tools": []string{"lookup", "send_mail"}, "tool_calls": []string{"call_1"},
			"upstream": "https://api.example.test/v1?token=x", "path": "/chat/completions?key=x",
			"request_headers":   map[string]string{"user-agent": leakPrompt},
			"reported_identity": []any{map[string]any{"source": "openai.user", "id": leakIdentity}},
		}, func(r *adr.Record) {
			r.OnBehalfOf = &adr.Identity{ID: leakIdentity}
			r.Action = &adr.Action{Kind: "model_call", Target: "https://api.example.test/v1?token=x"}
			r.Blobs = []adr.Blob{
				{Role: "request", Hash: "sha256:" + hashHex(string(reqBlob)), Size: int64(len(reqBlob)), MediaType: "application/json"},
				{Role: "response", Hash: "sha256:" + hashHex(string(respBlob)), Size: int64(len(respBlob)), MediaType: "application/json"},
			}
		}),
		rec(3, "pansophical.tool_requested", map[string]any{"tool_call_id": "call_1", "tool_name": "lookup", "arguments": `{"q":"` + leakArgs + `"}`, "model_call_id": "id-2"},
			func(r *adr.Record) {
				r.Action = &adr.Action{Kind: "tool_call", Name: "lookup", ArgsRawHash: "sha256:" + hashHex(leakArgs)}
			}),
		rec(4, "pansophical.tool_result", map[string]any{"tool_call_id": "call_1", "tool_name": "lookup", "content_hash": "sha256:" + hashHex(leakResult), "size": 20, "model_call_id": "id-5"},
			func(r *adr.Record) {
				r.Context = []adr.ContextItem{{SourceType: "tool_result", SourceID: "call_1", ContentHash: "sha256:" + hashHex(leakResult), Trust: "untrusted"}}
			}),
		rec(5, "pansophical.model_call", map[string]any{"provider": "openai", "model": "gpt-test", "status": 500, "error": leakError, "input_tokens": 30, "output_tokens": 0}),
		rec(6, "pansophical.mcp_initialize", map[string]any{"method": "initialize", "server_name": "files", "server_version": "1.2.0", "protocol_version": "2025-06-18"},
			func(r *adr.Record) { r.Action = &adr.Action{Kind: "other", Name: "initialize", Target: "mcp:files"} }),
		rec(7, "pansophical.mcp_tool_list", map[string]any{"method": "tools/list", "tools": []string{"read_file"}, "tool_hashes": map[string]string{"read_file": "sha256:" + strings.Repeat("ab", 32)}, "count": 1, "changed": true},
			func(r *adr.Record) {
				r.Action = &adr.Action{Kind: "tool_list", Name: "tools/list", Target: "mcp:files"}
			}),
		rec(8, "pansophical.mcp_tool_call", map[string]any{"method": "tools/call", "tool_name": "read_file", "is_error": false, "result_hash": "sha256:" + hashHex(leakResult), "result_size": 99, "error_message": leakError},
			func(r *adr.Record) { r.Action = &adr.Action{Kind: "tool_call", Name: "read_file", Target: "mcp:files"} }),
		rec(9, "pansophical.span_agent", map[string]any{"source": "otlp", "span_name": "invoke_agent helper", "status": "ok", "agent_name": "helper", "attributes": map[string]string{"input.value": leakPrompt}, "status_message": leakError}),
		rec(10, "adr.gap", map[string]any{"start": "2026-12-04T09:00:02Z", "end": "2026-12-04T09:00:03Z", "dropped": 2, "reason": "queue_full"}),
		rec(11, "pansophical.process_exit", map[string]any{"exit_code": 0, "duration_ms": 3000, "detail": leakError}),
		rec(12, "adr.chain.end", map[string]any{"records": 13, "reason": "completed"}),
	}
	return Input{
		Records: records,
		Verify:  &adr.Report{ChainID: "chain", Records: len(records), LastSeq: 12, Parts: 1, Sealed: true, EndReason: "completed", Signers: []string{"hybrid:test"}},
		Blob: func(h string) ([]byte, error) {
			if b, ok := blobs[h]; ok {
				return b, nil
			}
			return nil, errors.New("no such blob")
		},
		Meta: Meta{Name: "20261204-090000-abcd1234", RecordingKeyID: "mlkem1024p384:test", Generator: "pansophical test", FullReportHint: "The full report: pansophical report 20261204-090000-abcd1234"},
	}
}

func render(t *testing.T, in Input, mode Mode) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Render(&buf, in, Options{Mode: mode, Now: fixedNow}); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

var leaks = []string{leakPrompt, leakAnswer, leakArgs, leakResult, leakIdentity, leakError, "COMMAND-must-not-leak", "token=x", "key=x"}

func TestFullShowsEverything(t *testing.T) {
	out := render(t, sample(), Full)
	for _, s := range []string{leakPrompt, leakAnswer, leakArgs, leakIdentity, leakError, "COMMAND-must-not-leak"} {
		if !strings.Contains(out, s) {
			t.Errorf("full page is missing %q", s)
		}
	}
	for _, want := range []string{
		"Intact: nothing was changed", "Gap in the recording", "queue_full", "files", "read_file", "The tool list changed during the run",
		"lookup", "send_mail", "gpt-test", `href="#r3"`, "asked for by model call", "This copy contains the agent's prompts",
		"Last record hash: <code>sha256:" + fmt.Sprintf("%064x", 12),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("full page is missing %q", want)
		}
	}
}

func TestRedactedMasksPayloads(t *testing.T) {
	out := render(t, sample(), Redacted)
	for _, s := range leaks {
		if strings.Contains(out, s) {
			t.Errorf("redacted page contains %q", s)
		}
	}
	// Masked values show their hash, so the holder of the recording can
	// show that a value matches.
	for _, want := range []string{"masked (sha256:" + hashHex(leakError), hashHex(leakResult), "https://api.example.test", "/chat/completions", "Redacted copy", "python3 (arguments hidden)", "send_mail"} {
		if !strings.Contains(out, want) {
			t.Errorf("redacted page is missing %q", want)
		}
	}
}

func TestSummaryLeavesOutContentAndHashes(t *testing.T) {
	out := render(t, sample(), Summary)
	for _, s := range leaks {
		if strings.Contains(out, s) {
			t.Errorf("summary contains %q", s)
		}
	}
	for _, s := range []string{leakPrompt, leakAnswer, leakArgs, leakResult, leakIdentity, leakError} {
		if strings.Contains(out, hashHex(s)) {
			t.Errorf("summary contains the hash of %q", s)
		}
	}
	if strings.Contains(out, "masked (") {
		t.Error("summary shows masked values")
	}
	for _, want := range []string{"Summary: the timeline", "pansophical report 20261204-090000-abcd1234", "gpt-test", "lookup", "read_file",
		strings.Repeat("ab", 32), // MCP description fingerprints are kept
		"queue_full", "500"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary is missing %q", want)
		}
	}
}

func TestInjectionIsEscaped(t *testing.T) {
	in := sample()
	evil := []string{
		`<script>alert(1)</script>`,
		`</pre><img src=x onerror=alert(2)>`,
		`"><svg onload=alert(3)>`,
		`javascript:alert(4)`,
		"</style><style>body{display:none}</style>",
		"</title><script>alert(5)</script>",
	}
	in.Meta.Name = evil[5]
	payload := strings.Join(evil, " ")
	in.Records = append(in.Records,
		rec(13, "pansophical.tool_requested", map[string]any{"tool_name": evil[0], "tool_call_id": evil[2], "arguments": payload},
			func(r *adr.Record) { r.Action = &adr.Action{Kind: "tool_call", Name: evil[1]} }),
		rec(14, "pansophical.mcp_tool_list", map[string]any{"tools": []string{evil[0]}, "tool_hashes": map[string]string{evil[1]: evil[2]}, "count": 1},
			func(r *adr.Record) { r.Action = &adr.Action{Kind: "tool_list", Target: "mcp:" + evil[3]} }),
		rec(15, "x.custom"+evil[0], map[string]any{evil[4]: payload}),
		rec(16, "pansophical.span_agent", map[string]any{"span_name": "safe\u202eevil\u200b\u2066", "status": "ok"}),
	)
	blob := []byte(payload)
	in.Records[2].Blobs[0].Hash = "sha256:evil"
	old := in.Blob
	in.Blob = func(h string) ([]byte, error) {
		if h == "sha256:evil" {
			return blob, nil
		}
		return old(h)
	}
	for _, mode := range []Mode{Full, Redacted, Summary} {
		out := render(t, in, mode)
		if n := strings.Count(strings.ToLower(out), "<script"); n != 1 {
			t.Errorf("%s: %d <script> tags, want only the page's own", mode, n)
		}
		if n := strings.Count(strings.ToLower(out), "<style"); n != 1 {
			t.Errorf("%s: %d <style> tags, want only the page's own", mode, n)
		}
		// The page's own logo is the only <img>; attacker markup must arrive as text.
		if n := strings.Count(strings.ToLower(out), "<img"); n != 1 {
			t.Errorf("%s: %d <img> tags, want only the logo", mode, n)
		}
		for _, bad := range []string{"<img src=x", "<svg", "href=\"javascript:", "</title><script", "</pre><img"} {
			if strings.Contains(strings.ToLower(out), bad) {
				t.Errorf("%s: page contains %q unescaped", mode, bad)
			}
		}
		if strings.ContainsAny(out, "\u202e\u200b\u2066") {
			t.Errorf("%s: page contains invisible or bidi characters", mode)
		}
		if !strings.Contains(out, "⟨U&#43;202E⟩") { // html/template writes + as &#43;
			t.Errorf("%s: bidi override not shown visibly", mode)
		}
	}
}

func TestCSPMatchesEmbeddedAssets(t *testing.T) {
	out := render(t, sample(), Full)
	m := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindStringSubmatch(out)
	s := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindStringSubmatch(out)
	if m == nil || s == nil {
		t.Fatal("no style or script element")
	}
	for _, part := range []string{m[1], s[1]} {
		sum := sha256.Sum256([]byte(part))
		if want := "sha256-" + base64.StdEncoding.EncodeToString(sum[:]); !strings.Contains(out, want) {
			t.Errorf("CSP does not allow the page's own asset (%s)", want)
		}
	}
	for _, want := range []string{"default-src &#39;none&#39;", "base-uri &#39;none&#39;", "form-action &#39;none&#39;"} {
		if !strings.Contains(out, want) {
			t.Errorf("CSP is missing %q", want)
		}
	}
	if strings.Contains(out, "http://") || strings.Contains(out, "https://") {
		for _, u := range regexp.MustCompile(`https?://[^\s"'<)]+`).FindAllString(out, -1) {
			if !strings.HasPrefix(u, "https://api.example.test") && !strings.HasPrefix(u, "http://www.w3.org/2000/svg") {
				t.Errorf("page refers to %s", u)
			}
		}
	}
}

func TestDeterministic(t *testing.T) {
	for _, mode := range []Mode{Full, Redacted, Summary} {
		if a, b := render(t, sample(), mode), render(t, sample(), mode); a != b {
			t.Errorf("%s: two renders differ", mode)
		}
	}
}

func TestVerificationProblemsComeFirst(t *testing.T) {
	in := sample()
	seq := int64(3)
	in.Verify.Problems = []adr.Finding{{Code: "bad_hash", Seq: &seq, Message: "record was changed"}}
	out := render(t, in, Summary)
	if !strings.Contains(out, "Problems found: 1") || !strings.Contains(out, "bad_hash") {
		t.Error("problem not shown")
	}
	if !strings.Contains(out, `class="row err problem" id="r3"`) {
		t.Error("the changed record is not marked")
	}
	if strings.Index(out, "Problems found") > strings.Index(out, `id="h-summary"`) {
		t.Error("problems are not above the summary")
	}
	in.Verify = nil
	if out := render(t, in, Summary); !strings.Contains(out, "Not verified") {
		t.Error("missing verification not said")
	}
}

func TestEndedUnexpectedly(t *testing.T) {
	in := sample()
	n := len(in.Records)
	in.Records[n-1] = rec(12, "pansophical.recovered", map[string]any{"last_seq": 11, "torn_bytes": 40, "found": "2026-12-04T10:00:00Z", "sealer_version": "test"})
	in.Records = append(in.Records, rec(13, "adr.chain.end", map[string]any{"records": 14, "reason": adr.EndEndedUnexpectedly}))
	in.Verify.EndReason = adr.EndEndedUnexpectedly
	for _, mode := range []Mode{Full, Summary} {
		out := render(t, in, mode)
		for _, want := range []string{"the recording ended unexpectedly", "Recording recovered", "the last complete record was 11, followed by 40 bytes"} {
			if !strings.Contains(out, want) {
				t.Errorf("mode %v: %q missing", mode, want)
			}
		}
	}
}

func TestBodyLimits(t *testing.T) {
	in := sample()
	big := bytes.Repeat([]byte("x"), 5000)
	in.Records[2].Blobs = []adr.Blob{{Role: "other", Hash: "sha256:none", Size: 1}, {Role: "response", Hash: "sha256:big", Size: 5000}, {Role: "request", Hash: "sha256:big", Size: 5000}, {Role: "extra", Hash: "sha256:big", Size: 5000}}
	in.Blob = func(h string) ([]byte, error) {
		if h == "sha256:big" {
			return big, nil
		}
		return nil, errors.New("missing")
	}
	var buf bytes.Buffer
	if err := Render(&buf, in, Options{Mode: Full, MaxBody: 1000, MaxTotal: 1500, Now: fixedNow}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"Showing the first 1000 of 5000 bytes", "the page reached its size limit", "not available: missing"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestEmptyAndOddInput(t *testing.T) {
	for _, in := range []Input{
		{},
		{Records: []adr.Record{{Type: "pansophical.model_call", Body: []byte(`"just a string"`)}, {Type: "?", Body: []byte(`not json`)}, {TS: "bad time"}}},
	} {
		for _, mode := range []Mode{Full, Redacted, Summary} {
			_ = render(t, in, mode)
		}
	}
	if err := Render(&bytes.Buffer{}, Input{}, Options{Mode: Mode(9)}); err == nil {
		t.Error("unknown mode accepted")
	}
}

func FuzzRender(f *testing.F) {
	f.Add("pansophical.model_call", []byte(`{"model":"<b>","tool_calls":["a"],"status":200}`), "x")
	f.Add("pansophical.mcp_tool_list", []byte(`{"tool_hashes":{"a":"b"},"changed":true}`), "\u202e")
	f.Add("adr.gap", []byte(`{"dropped":1e300}`), "")
	f.Fuzz(func(t *testing.T, typ string, body []byte, name string) {
		r := adr.Record{Type: typ, Body: body, TS: "2026-12-04T09:00:00Z", Action: &adr.Action{Name: name, Target: name}}
		for _, mode := range []Mode{Full, Redacted, Summary} {
			var buf bytes.Buffer
			if err := Render(&buf, Input{Records: []adr.Record{r, r}, Meta: Meta{Name: name}}, Options{Mode: mode, Now: fixedNow}); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(strings.ToLower(buf.String()), "<script"); n != 1 {
				t.Fatalf("%d script tags", n)
			}
		}
	})
}

// manyRecords is a synthetic session of n events, for the size budget in
// decision 0009 (10,000 events).
func manyRecords(n int) Input {
	in := sample()
	recs := []adr.Record{in.Records[0], in.Records[1]}
	for i := range n {
		seq := int64(len(recs))
		switch i % 3 {
		case 0:
			recs = append(recs, rec(seq, "pansophical.model_call", map[string]any{"provider": "openai", "model": "gpt-test", "status": 200, "latency_ms": i % 900, "input_tokens": 100, "output_tokens": 20, "tool_calls": []string{fmt.Sprintf("call_%d", i)}}))
		case 1:
			recs = append(recs, rec(seq, "pansophical.tool_requested", map[string]any{"tool_call_id": fmt.Sprintf("call_%d", i-1), "tool_name": "lookup", "arguments": `{"q":"x"}`, "model_call_id": fmt.Sprintf("id-%d", seq-1)}))
		default:
			recs = append(recs, rec(seq, "pansophical.tool_result", map[string]any{"tool_call_id": fmt.Sprintf("call_%d", i-2), "tool_name": "lookup", "content_hash": "sha256:00", "size": 10}))
		}
	}
	in.Records = recs
	in.Verify.Records = len(recs)
	return in
}

func TestLargeSession(t *testing.T) {
	if testing.Short() {
		t.Skip("large session")
	}
	in := manyRecords(10000)
	start := time.Now()
	var buf bytes.Buffer
	if err := Render(&buf, in, Options{Mode: Full, Now: fixedNow}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second { // generous for CI with -race; the budget is 1 s without it
		t.Errorf("rendering 10,000 events took %v", d)
	}
	if n := strings.Count(buf.String(), `<details class="row`); n != len(in.Records) {
		t.Errorf("%d rows, want %d", n, len(in.Records))
	}
}

func BenchmarkRender10k(b *testing.B) {
	in := manyRecords(10000)
	b.ReportAllocs()
	for b.Loop() {
		var buf bytes.Buffer
		if err := Render(&buf, in, Options{Mode: Full, Now: fixedNow}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRefusedCall(t *testing.T) {
	in := sample()
	in.Records[10] = rec(10, "pansophical.refused", map[string]any{"method": "POST", "host": "api.example.test", "path": "/chat/completions", "reason": "recording unavailable (--require-record)"})
	for _, mode := range []Mode{Full, Summary} {
		out := render(t, in, mode)
		if !strings.Contains(out, "Call refused (--require-record)") || !strings.Contains(out, "POST /chat/completions") {
			t.Errorf("mode %v: refused call not shown", mode)
		}
	}
}

// TestTokensAreNeverInvented covers decision note 0020: a model whose replies
// carried no usage shows "not reported" (never 0, never a negative sum), a
// model where only some calls reported says how many, and cached, cache-write
// and reasoning tokens get their own columns instead of being added to the
// input and output counts.
func TestTokensAreNeverInvented(t *testing.T) {
	call := func(seq int64, model string, body map[string]any) adr.Record {
		body["provider"], body["model"], body["api"], body["status"] = "openai", model, "openai.chat_completions", 200
		return rec(seq, "pansophical.model_call", body)
	}
	in := Input{
		Meta: Meta{Name: "tokens"},
		Records: []adr.Record{
			rec(0, "adr.chain.start", map[string]any{}),
			call(1, "never-reports", map[string]any{}),
			call(2, "never-reports", map[string]any{}),
			call(3, "old-recording", map[string]any{"input_tokens": -1, "output_tokens": -1}), // written before 0020
			call(4, "sometimes", map[string]any{"input_tokens": 100, "output_tokens": 10}),
			call(5, "sometimes", map[string]any{}),
			call(6, "full", map[string]any{"input_tokens": 2006, "output_tokens": 300, "cached_input_tokens": 1920, "reasoning_tokens": 192}),
			call(7, "zero", map[string]any{"input_tokens": 0, "output_tokens": 0}),
			rec(8, "adr.chain.end", map[string]any{"records": 9, "reason": "completed"}),
		},
		Verify: &adr.Report{ChainID: "chain", Records: 9, LastSeq: 8, Parts: 1, Sealed: true, EndReason: "completed", Signers: []string{"hybrid:test"}},
	}
	out := render(t, in, Full)
	row := func(model string) string {
		i := strings.Index(out, "<td>"+model+"</td>")
		if i < 0 {
			t.Fatalf("no table row for %s", model)
		}
		j := strings.Index(out[i:], "</tr>")
		return out[i : i+j]
	}
	for _, c := range []struct{ model, want, not string }{
		{"never-reports", `<td class="n">2</td><td class="n">not reported</td><td class="n">not reported</td>`, ">-"},
		{"old-recording", `<td class="n">1</td><td class="n">not reported</td><td class="n">not reported</td>`, ">-"},
		{"sometimes", `100 (1 of 2 calls)</td><td class="n">10 (1 of 2 calls)`, ""},
		{"full", `<td class="n">2006</td><td class="n">300</td><td class="n">1920</td><td class="n">not reported</td><td class="n">192</td>`, ""},
		{"zero", `<td class="n">0</td><td class="n">0</td>`, "not reported</td><td class=\"n\">not reported</td><td class=\"n\">not reported</td><td class=\"n\">not reported"},
	} {
		r := row(c.model)
		if !strings.Contains(r, c.want) {
			t.Errorf("%s: row is\n%s\nwant it to contain\n%s", c.model, r, c.want)
		}
		if c.not != "" && strings.Contains(r, c.not) && c.model != "zero" {
			t.Errorf("%s: row contains %q:\n%s", c.model, c.not, r)
		}
	}
	if !strings.Contains(out, `<th class="n">Cached input</th>`) {
		t.Error("the cached-input column is missing though a model reported it")
	}
	if !strings.Contains(out, "never-reports · tokens not reported") {
		t.Error("a call without usage should say its tokens were not reported")
	}
	// A recording where nothing reports cached or reasoning tokens has no such columns.
	plain := render(t, sample(), Full)
	if strings.Contains(plain, `<th class="n">Cached input</th>`) {
		t.Error("extra token columns shown though no model reported them")
	}
}

func TestHeadlineTokens(t *testing.T) {
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{}, "tokens not reported"},
		{map[string]any{"input_tokens": -1, "output_tokens": -1}, "tokens not reported"},
		{map[string]any{"input_tokens": 5, "output_tokens": 7}, "5 in / 7 out tokens"},
		{map[string]any{"input_tokens": 0, "output_tokens": 0}, "0 in / 0 out tokens"},
		{map[string]any{"input_tokens": 9}, "9 in / not reported out tokens"},
	} {
		c.body["provider"], c.body["model"] = "openai", "m"
		in := Input{Meta: Meta{Name: "h"}, Verify: &adr.Report{ChainID: "chain", Records: 1, Parts: 1, Sealed: true, EndReason: "completed"},
			Records: []adr.Record{rec(0, "pansophical.model_call", c.body)}}
		if out := render(t, in, Full); !strings.Contains(out, "openai m · "+c.want) {
			t.Errorf("%v: headline lacks %q", c.body, c.want)
		}
	}
}
