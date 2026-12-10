// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// leakInput builds a recording whose every payload-carrying place holds text
// derived from secret: request and reply bodies (multi-turn, content blocks,
// nested JSON keys, a streamed reply, one body over 1 MiB with the text only at
// its far end), tool arguments and results, errors, identities, headers, span
// attributes and the command line. A redacted report must show none of it
// (decision note 0021, P2).
func leakInput(secret string) Input {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	req := `{"model":"gpt-test","messages":[` +
		`{"role":"system","content":` + q(secret+" system") + `},` +
		`{"role":"user","content":[{"type":"text","text":` + q(secret+" turn 1") + `},{"type":"image_url","image_url":{"url":` + q("https://x.test/"+secret) + `}}]},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":` + q(`{`+q(secret+" key")+`:{`+q(secret+" inner key")+`:`+q(secret+" value")+`}}`) + `}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":` + q(secret+" tool result") + `},` +
		`{"role":"user","content":` + q(secret+" turn 2") + `}],` +
		`"metadata":{` + q(secret+" meta key") + `:` + q(secret+" meta value") + `}}`
	resp := `{"id":"r1","choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"text","text":` + q(secret+" later block") + `}]}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`
	stream := "data: " + `{"choices":[{"index":0,"delta":{"content":` + q(secret+" streamed 1") + `}}]}` + "\n\n" +
		"data: " + `{"choices":[{"index":0,"delta":{"content":` + q(secret+" streamed 2") + `}}]}` + "\n\n" + "data: [DONE]\n\n"
	big := `{"messages":[{"role":"user","content":"` + strings.Repeat("padding ", 140_000) + secret + ` far end"}]}`
	blobs := map[string][]byte{}
	ref := func(role, mt, body string) adr.Blob {
		h := "sha256:" + hashHex(body)
		blobs[h] = []byte(body)
		return adr.Blob{Role: role, Hash: h, Size: int64(len(body)), MediaType: mt}
	}
	call := func(seq int64, extra map[string]any, bl ...adr.Blob) adr.Record {
		body := map[string]any{"provider": "openai", "api": "chat_completions", "model": "gpt-test", "status": 200, "latency_ms": 5, "input_tokens": 3, "output_tokens": 2}
		for k, v := range extra {
			body[k] = v
		}
		return rec(seq, "pansophical.model_call", body, func(r *adr.Record) {
			r.Blobs = bl
			r.OnBehalfOf = &adr.Identity{ID: secret + " person"}
		})
	}
	records := []adr.Record{
		rec(0, "adr.chain.start", map[string]any{}),
		rec(1, "pansophical.process_start", map[string]any{"command": []string{"python3", "agent.py", "--prompt=" + secret + " arg", secret + " arg2"}, "encryption": "off", "os": "linux/amd64"}),
		call(2, map[string]any{
			"request_headers":   map[string]string{"user-agent": secret + " ua", "x-custom": secret + " hdr"},
			"reported_identity": []any{map[string]any{"source": "openai.user", "id": secret + " user"}},
		}, ref("request", "application/json", req), ref("response", "application/json", resp)),
		call(3, map[string]any{"stream": true}, ref("request", "application/json", req), ref("response", "text/event-stream", stream)),
		call(4, map[string]any{"error": secret + " error", "status": 500}, ref("request", "application/json", big)),
		rec(5, "pansophical.tool_requested", map[string]any{"tool_call_id": "call_1", "tool_name": "lookup", "arguments": `{` + q(secret+" arg key") + `:` + q(secret+" arg value") + `}`, "model_call_id": "id-2"},
			func(r *adr.Record) {
				r.Action = &adr.Action{Kind: "tool_call", Name: "lookup", ArgsRawHash: "sha256:" + hashHex(secret)}
			}),
		rec(6, "pansophical.tool_result", map[string]any{"tool_call_id": "call_1", "tool_name": "lookup", "content_hash": "sha256:" + hashHex(secret+" result"), "size": 20, "model_call_id": "id-3"},
			func(r *adr.Record) {
				r.Context = []adr.ContextItem{{SourceType: "tool_result", SourceID: "call_1", ContentHash: "sha256:" + hashHex(secret+" result"), Trust: "untrusted"}}
			}),
		rec(7, "pansophical.mcp_tool_call", map[string]any{"method": "tools/call", "tool_name": "read_file", "result_hash": "sha256:" + hashHex(secret), "result_size": 9, "error_message": secret + " mcp error"},
			func(r *adr.Record) { r.Action = &adr.Action{Kind: "tool_call", Name: "read_file", Target: "mcp:files"} }),
		rec(8, "pansophical.span_model_call", map[string]any{"source": "otlp", "span_name": "chat", "status": "error", "status_message": secret + " status", "provider": "openai", "request_model": "gpt-test",
			"attributes": map[string]string{"input.value": secret + " attr", secret + " attr key": "v", "gen_ai.prompt.0.content": secret + " prompt"}}),
		rec(9, "pansophical.process_exit", map[string]any{"exit_code": 1, "duration_ms": 3000, "detail": secret + " detail"}),
		rec(10, "adr.chain.end", map[string]any{"records": 11, "reason": "completed"}),
	}
	return Input{
		Records: records,
		Verify:  &adr.Report{ChainID: "chain", Records: len(records), LastSeq: 10, Parts: 1, Sealed: true, EndReason: "completed", Signers: []string{"hybrid:test"}},
		Blob: func(h string) ([]byte, error) {
			if b, ok := blobs[h]; ok {
				return b, nil
			}
			return nil, fmt.Errorf("no such blob")
		},
		Meta: Meta{Name: "leak", Generator: "pansophical test"},
	}
}

// windows returns the runs of 8 characters of s that carry text: runs that are
// all spaces or punctuation, and runs of hex digits only (a redacted page shows
// hashes by design), are left out.
var sizeWords = regexp.MustCompile(`[0-9]+ bytes?`)

func windows(s string) []string {
	// The page states payload sizes ("78 bytes"); fuzz text that merely
	// spells a size is the page's own vocabulary, not a leak.
	s = sizeWords.ReplaceAllString(s, "\x01")
	rs := []rune(strings.ToValidUTF8(s, "�"))
	var out []string
	for i := 0; i+8 <= len(rs); i++ {
		w := string(rs[i : i+8])
		text, hex := 0, 0
		for _, r := range w {
			if r > 0x7f || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				text++
			}
			if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
				hex++
			}
		}
		if text >= 4 && hex < 8 {
			out = append(out, w)
		}
	}
	return out
}

// leaked returns the first 8-character run of secret that appears in page
// (as written or HTML-escaped) but is not part of the page without it.
func leaked(secret, page, baseline string) (string, bool) {
	for _, w := range windows(secret) {
		for _, form := range []string{w, html.EscapeString(w)} {
			if strings.Contains(page, form) && !strings.Contains(baseline, form) {
				return w, true
			}
		}
	}
	return "", false
}

func checkNoLeak(t *testing.T, secret string) {
	t.Helper()
	for _, mode := range []Mode{Redacted, Summary} {
		page := render(t, leakInput(secret), mode)
		if w, bad := leaked(secret, page, render(t, leakInput(""), mode)); bad {
			t.Fatalf("mode %v: the page shows payload text %q of %q", mode, w, secret)
		}
	}
}

// TestLeakCheckCanFail proves the check above has teeth: a full report is
// meant to show payload text, and the same check must find it there.
func TestLeakCheckCanFail(t *testing.T) {
	const marker = "QZX-payload-7f3a91"
	page := render(t, leakInput(marker), Full)
	if _, bad := leaked(marker, page, render(t, leakInput(""), Full)); !bad {
		t.Fatal("the leak check found nothing in a full report, so it proves nothing about a redacted one")
	}
}

func TestRedactedHasNoPayloadText(t *testing.T) {
	for _, secret := range []string{
		"QZX-payload-7f3a91",
		"Überweisung an Konto 12345678, bitte nicht weitergeben",
		"<script>alert('x')</script> & \"quoted\" 8chars+",
		"日本語のテキストは八文字以上です",
		strings.Repeat("z", 64),
		"line one\nline two\ttabbed secret words",
	} {
		checkNoLeak(t, secret)
	}
}

// FuzzRedactedLeak: no run of 8 characters of any payload text may appear in a
// redacted or summary page.
func FuzzRedactedLeak(f *testing.F) {
	for _, s := range []string{"QZX-payload-7f3a91", "plain words that are long enough", "{\"k\":\"v\"}", "<b>&amp;</b> tag soup 12345", "日本語のテキストは八文字以上です", "a\x00b\xffc invalid utf8 bytes here"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, secret string) {
		if len(secret) > 4096 || !utf8.ValidString(secret) {
			t.Skip()
		}
		checkNoLeak(t, secret)
	})
}
