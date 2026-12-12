// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

func newSession(t *testing.T) (*session.Session, *adr.KeySigner) {
	t.Helper()
	signer, err := adr.NewEd25519Signer(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s, err := session.Create(session.Options{Out: t.TempDir(), Signer: signer, Producer: adr.Producer{Name: "pansophical", Version: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, signer
}

func readRecords(t *testing.T, s *session.Session, signer *adr.KeySigner) []adr.Record {
	t.Helper()
	parts, err := session.PartFiles(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: map[string]adr.PublicKey{signer.KeyID(): signer.PublicKey()}})
	if err != nil || !rep.Intact() {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	var recs []adr.Record
	for _, p := range parts {
		data, _ := os.ReadFile(p) //nolint:gosec // test paths
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
			var r adr.Record
			if err := json.Unmarshal(line, &r); err != nil {
				t.Fatal(err)
			}
			recs = append(recs, r)
		}
	}
	return recs
}

func ofType(recs []adr.Record, typ string) []adr.Record {
	var out []adr.Record
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

func chatExchange(req, resp string) *proxy.Exchange {
	return &proxy.Exchange{
		Provider: "openai", Method: "POST", Path: "/chat/completions", Upstream: "https://api.openai.com/v1",
		ReqHeader:  http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer sk-proj-" + strings.Repeat("Q", 30)}, "Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}},
		ReqBody:    []byte(req),
		Status:     200,
		RespHeader: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"req_9"}},
		RespBody:   []byte(resp),
		Start:      time.Now(),
		Duration:   15 * time.Millisecond,
	}
}

func TestModelCallsToolsAndDedup(t *testing.T) {
	s, signer := newSession(t)
	r := New(s, Options{Actor: adr.Actor{Type: "agent", ID: "agent.py", Verified: true}})

	r.Submit(chatExchange(
		`{"model":"gpt-x","messages":[{"role":"user","content":"weather?"}],"tools":[{"type":"function","function":{"name":"get_weather"}}]}`,
		`{"model":"gpt-x","choices":[{"index":0,"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"call_1","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	follow := `{"model":"gpt-x","messages":[{"role":"user","content":"weather?"},{"role":"assistant","tool_calls":[{"id":"call_1"}]},{"role":"tool","tool_call_id":"call_1","content":"sunny"}]}`
	r.Submit(chatExchange(follow, `{"choices":[{"index":0,"finish_reason":"stop","message":{"content":"Sunny"}}]}`))
	r.Submit(chatExchange(follow+" ", `{"choices":[]}`)) // the same tool result resent
	stats := r.Close()
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	if stats.ModelCalls != 3 || stats.ToolCalls != 1 || stats.Dropped != 0 {
		t.Errorf("stats = %+v", stats)
	}

	recs := readRecords(t, s, signer)
	calls := ofType(recs, TypeModelCall)
	if len(calls) != 3 {
		t.Fatalf("model calls = %d", len(calls))
	}
	first := calls[0]
	if first.Actor == nil || first.Actor.Verified || first.Actor.ID != "agent.py" {
		t.Errorf("actor = %+v", first.Actor)
	}
	if first.Decision.Outcome != "observed" || first.Action.Kind != "model_call" || first.Action.Name != "gpt-x" {
		t.Errorf("action/decision = %+v %+v", first.Action, first.Decision)
	}
	if first.Correlation == nil || first.Correlation.TraceID != "0af7651916cd43dd8448eb211c80319c" || first.Correlation.RequestID != "req_9" {
		t.Errorf("correlation = %+v", first.Correlation)
	}
	var body modelCallBody
	if err := json.Unmarshal(first.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.API != "openai.chat_completions" || !isTokens(body.InputTokens, 10) || !isTokens(body.OutputTokens, 5) || body.Status != 200 ||
		body.LatencyMS != 15 || len(body.Tools) != 1 || body.FinishReason != "tool_calls" {
		t.Errorf("body = %+v", body)
	}
	if _, ok := body.RequestHeaders["authorization"]; ok {
		t.Error("authorization header recorded")
	}
	if len(first.Blobs) != 2 {
		t.Fatalf("blobs = %+v", first.Blobs)
	}
	for _, b := range first.Blobs {
		data, err := session.ReadBlob(s.Dir(), b.Hash)
		if err != nil || int64(len(data)) != b.Size {
			t.Errorf("blob %s: %v", b.Hash, err)
		}
	}

	req := ofType(recs, TypeToolRequested)
	if len(req) != 1 || req[0].Action.Name != "get_weather" || req[0].Action.ArgsRawHash != hashOf([]byte(`{"city":"Paris"}`)) {
		t.Fatalf("tool_requested = %+v", req)
	}
	res := ofType(recs, TypeToolResult)
	if len(res) != 1 {
		t.Fatalf("tool_result records = %d, want 1 (deduplicated)", len(res))
	}
	if res[0].Action.Name != "get_weather" || res[0].Context[0].SourceID != "call_1" || res[0].Context[0].ContentHash != hashOf([]byte(`"sunny"`)) {
		t.Errorf("tool_result = %+v %+v", res[0].Action, res[0].Context)
	}
}

func TestGzipResponseIsDecoded(t *testing.T) {
	s, signer := newSession(t)
	r := New(s, Options{})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(`{"model":"gpt-z","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2}}`))
	_ = zw.Close()
	ex := chatExchange(`{"model":"gpt-z"}`, "")
	ex.RespBody = gz.Bytes()
	ex.RespHeader.Set("Content-Encoding", "gzip")
	r.Submit(ex)
	r.Close()
	_ = s.Close("completed")
	calls := ofType(readRecords(t, s, signer), TypeModelCall)
	var body modelCallBody
	_ = json.Unmarshal(calls[0].Body, &body)
	if !isTokens(body.OutputTokens, 2) {
		t.Errorf("gzip body not parsed: %+v", body)
	}
}

// blockingStore holds the first Append until released, so the queue fills.
type blockingStore struct {
	*session.Session
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (b *blockingStore) Append(e adr.Event) (adr.Record, error) {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	return b.Session.Append(e) //nolint:wrapcheck // test
}

func TestQueueFullBecomesGap(t *testing.T) {
	s, signer := newSession(t)
	store := &blockingStore{Session: s, entered: make(chan struct{}), release: make(chan struct{})}
	r := New(store, Options{QueueSize: 1})
	r.Submit(chatExchange(`{}`, `{}`)) // taken by the recorder, blocks in Append
	<-store.entered
	r.Submit(chatExchange(`{}`, `{}`)) // fills the queue
	for range 5 {
		r.Submit(chatExchange(`{}`, `{}`)) // dropped
	}
	close(store.release)
	stats := r.Close()
	_ = s.Close("completed")
	if stats.Dropped != 5 || stats.ModelCalls != 2 {
		t.Errorf("stats = %+v", stats)
	}
	parts, _ := session.PartFiles(s.Dir())
	rep, _ := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: map[string]adr.PublicKey{signer.KeyID(): signer.PublicKey()}})
	if len(rep.Gaps) != 1 || rep.Gaps[0].Dropped != 5 {
		t.Errorf("gaps = %+v", rep.Gaps)
	}
}

// flakyStore fails or panics on chosen calls.
type flakyStore struct {
	*session.Session
	failAppend int
	panicBlob  int
	appends    int
	blobs      int
}

func (f *flakyStore) Append(e adr.Event) (adr.Record, error) {
	f.appends++
	if f.appends == f.failAppend {
		return adr.Record{}, errors.New("disk full")
	}
	return f.Session.Append(e) //nolint:wrapcheck // test
}

func (f *flakyStore) PutBlob(role, mt string, data []byte) (adr.Blob, error) {
	f.blobs++
	if f.blobs == f.panicBlob {
		panic("parser bug")
	}
	return f.Session.PutBlob(role, mt, data) //nolint:wrapcheck // test
}

func TestFailuresBecomeGaps(t *testing.T) {
	s, signer := newSession(t)
	store := &flakyStore{Session: s, failAppend: 1, panicBlob: 3}
	r := New(store, Options{})
	r.Submit(chatExchange(`{}`, `{}`)) // append fails: disk full
	r.Submit(chatExchange(`{}`, `{}`)) // blob 3 panics
	r.Submit(chatExchange(`{}`, `{}`)) // fine
	stats := r.Close()
	_ = s.Close("completed")
	recs := readRecords(t, s, signer)
	gaps := ofType(recs, adr.TypeGap)
	// Both failures happened before writing worked again: one gap covers them.
	if len(gaps) != 1 || stats.ModelCalls != 1 || stats.Dropped != 2 {
		t.Fatalf("gaps = %d, stats = %+v", len(gaps), stats)
	}
	var g adr.GapBody
	if err := json.Unmarshal(gaps[0].Body, &g); err != nil || g.Dropped != 2 || !strings.Contains(g.Reason, "disk full") {
		t.Errorf("gap = %+v, %v", g, err)
	}
}

func TestHostileBytesDoNotBreakTheChain(t *testing.T) {
	s, signer := newSession(t)
	r := New(s, Options{})
	ex := chatExchange(`{"model":"\xff\xfe bad utf8","tools":[{"function":{"name":"x\xc3"}}]}`, "\x00\x01 not json")
	ex.ReqHeader.Set("X-Weird", "\xff")
	ex.Err = "upstream said \xff"
	r.Submit(ex)
	stats := r.Close()
	_ = s.Close("completed")
	if stats.ModelCalls != 1 {
		t.Errorf("stats = %+v", stats)
	}
	if len(ofType(readRecords(t, s, signer), adr.TypeGap)) != 0 {
		t.Error("hostile bytes produced a gap instead of a record")
	}
}

func TestIdentityReportedByTheApp(t *testing.T) {
	s, signer := newSession(t)
	rec := New(s, Options{Actor: adr.Actor{Type: "agent", ID: "helpdesk"}, IdentityHeaders: []string{"x-helpdesk-operator", "X-Missing"}})
	fakeKey := "sk-proj-" + strings.Repeat("Id7", 10)
	ex := chatExchange(
		`{"model":"m","user":"u-42","safety_identifier":"sid-9","metadata":{"user_id":7},"messages":[{"role":"tool","tool_call_id":"c1","content":"r"}]}`,
		`{"model":"m","choices":[{"message":{"tool_calls":[{"id":"c2","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
	ex.ReqHeader.Set("X-Helpdesk-Operator", "op-alice\x07 "+fakeKey)
	rec.Submit(ex)
	// A body field of the wrong type must not spoil the rest of the parse.
	rec.Submit(chatExchange(`{"model":"m2","user":{"nested":true},"messages":[]}`, `{}`))
	big := chatExchange(`{"model":"m3","messages":[]}`, `{}`)
	big.ReqHeader.Set("X-Helpdesk-Operator", strings.Repeat("é", 300))
	rec.Submit(big)
	rec.Close()
	_ = s.Close("completed")

	calls := ofType(readRecords(t, s, signer), TypeModelCall)
	if len(calls) != 3 {
		t.Fatalf("model calls = %d", len(calls))
	}
	first := calls[0]
	if first.OnBehalfOf == nil || first.OnBehalfOf.Verified || !strings.HasPrefix(first.OnBehalfOf.ID, "op-alice ") {
		t.Fatalf("on_behalf_of = %+v", first.OnBehalfOf)
	}
	if strings.Contains(string(first.Body), fakeKey) || strings.Contains(first.OnBehalfOf.ID, fakeKey) {
		t.Error("credential in identity")
	}
	var body struct {
		ReportedIdentity []struct {
			Source string `json:"source"`
			ID     string `json:"id"`
		} `json:"reported_identity"`
	}
	if err := json.Unmarshal(first.Body, &body); err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, r := range body.ReportedIdentity {
		sources = append(sources, r.Source)
	}
	if got := strings.Join(sources, ","); got != "header:X-Helpdesk-Operator,openai.safety_identifier,openai.user" {
		t.Errorf("sources = %s", got)
	}
	for _, r := range readRecords(t, s, signer) {
		if (r.Type == TypeToolRequested || r.Type == TypeToolResult) && (r.OnBehalfOf == nil || r.OnBehalfOf.ID != first.OnBehalfOf.ID) {
			t.Errorf("%s on_behalf_of = %+v", r.Type, r.OnBehalfOf)
		}
	}
	if calls[1].OnBehalfOf != nil || calls[1].Action.Name != "m2" {
		t.Errorf("wrong-typed user: %+v %+v", calls[1].OnBehalfOf, calls[1].Action)
	}
	if calls[2].OnBehalfOf == nil || len(calls[2].OnBehalfOf.ID) > maxIdentityLen {
		t.Errorf("long identity = %+v", calls[2].OnBehalfOf)
	}
}

func TestHealth(t *testing.T) {
	s, _ := newSession(t)
	b := &blockingStore{Session: s, entered: make(chan struct{}), release: make(chan struct{})}
	rec := New(b, Options{QueueSize: 1})
	rec.Submit(chatExchange(`{}`, `{}`))
	<-b.entered
	for range 5 {
		rec.Submit(chatExchange(`{}`, `{}`))
	}
	if h := rec.Health(); !h.Degraded || h.Dropped == 0 {
		t.Errorf("health while dropping = %+v", h)
	}
	close(b.release)
	rec.Close()
	_ = s.Close("completed")
	if h := rec.Health(); h.Degraded || h.Dropped == 0 {
		t.Errorf("health after the gap was written = %+v", h)
	}
}

func TestLostAndByteCap(t *testing.T) {
	s, signer := newSession(t)
	store := &blockingStore{Session: s, entered: make(chan struct{}), release: make(chan struct{})}
	rec := New(store, Options{QueueBytes: 1000})
	rec.Submit(chatExchange(`{}`, `{}`))
	<-store.entered // the run loop is now busy with the first job
	rec.Lost(time.Now(), 2, "forwarder restarted (signal: killed): calls in progress were cut off")
	big := bytes.Repeat([]byte("x"), 300)
	for range 5 {
		ex := chatExchange(`{}`, `{}`)
		ex.RespBody = big
		rec.Submit(ex)
	}
	if h := rec.Health(); h.Dropped != 2 {
		t.Errorf("dropped by the byte cap = %d, want 2 (only 3 bodies fit)", h.Dropped)
	}
	close(store.release)
	stats := rec.Close()
	_ = s.Close("completed")
	if stats.ModelCalls != 4 || stats.Dropped != 4 {
		t.Errorf("stats = %+v", stats)
	}
	var reasons []string
	for _, r := range ofType(readRecords(t, s, signer), adr.TypeGap) {
		var b struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(r.Body, &b)
		reasons = append(reasons, b.Reason)
	}
	if all := strings.Join(reasons, "|"); len(reasons) != 2 || !strings.Contains(all, "forwarder restarted") || !strings.Contains(all, "queue full") {
		t.Errorf("gaps = %q", reasons)
	}
}

func TestRefusedCall(t *testing.T) {
	s, signer := newSession(t)
	r := New(s, Options{Actor: adr.Actor{Type: "agent", ID: "bot"}})
	r.Refused(&proxy.Exchange{Provider: "openai", Method: "POST", Path: "/chat/completions?api_key=x", Upstream: "https://api.openai.com/v1", Start: time.Now(), Status: proxy.RefusedStatus})
	r.Close()
	_ = s.Close("completed")
	got := ofType(readRecords(t, s, signer), TypeRefused)
	if len(got) != 1 || got[0].Decision.Outcome != "error" || got[0].Action.Target != "api.openai.com" {
		t.Fatalf("refused records = %+v", got)
	}
	var b map[string]any
	_ = json.Unmarshal(got[0].Body, &b)
	if b["path"] != "/chat/completions" || b["host"] != "api.openai.com" || b["method"] != "POST" {
		t.Errorf("body = %v", b)
	}
}

// fullStore fails every write while full is set, like a full disk.
type fullStore struct {
	*session.Session
	full atomic.Bool
}

var errFull = errors.New("no space left on device")

func (f *fullStore) Append(e adr.Event) (adr.Record, error) {
	if f.full.Load() {
		return adr.Record{}, errFull
	}
	return f.Session.Append(e) //nolint:wrapcheck // test
}

func (f *fullStore) Gap(start, end time.Time, n int64, reason string) error {
	if f.full.Load() {
		return errFull
	}
	return f.Session.Gap(start, end, n, reason) //nolint:wrapcheck // test
}

func (f *fullStore) PutBlob(role, mt string, data []byte) (adr.Blob, error) {
	if f.full.Load() {
		return adr.Blob{}, errFull
	}
	return f.Session.PutBlob(role, mt, data) //nolint:wrapcheck // test
}

// Once the disk has room again, health recovers without another call:
// with --require-record no call would come to clear it.
func TestHealthRecoversWithoutNewCalls(t *testing.T) {
	s, signer := newSession(t)
	store := &fullStore{Session: s}
	store.full.Store(true)
	r := New(store, Options{RetryEvery: 10 * time.Millisecond})
	r.Submit(chatExchange(`{}`, `{}`))
	deadline := time.Now().Add(5 * time.Second)
	for !r.Health().Degraded {
		if time.Now().After(deadline) {
			t.Fatal("never degraded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	store.full.Store(false)
	for r.Health().Degraded {
		if time.Now().After(deadline) {
			t.Fatal("did not recover without a new call")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if stats := r.Close(); stats.Dropped != 1 {
		t.Errorf("stats = %+v", stats)
	}
	_ = s.Close("completed")
	gaps := ofType(readRecords(t, s, signer), adr.TypeGap)
	if len(gaps) != 1 {
		t.Fatalf("gaps = %d", len(gaps))
	}
}

// isTokens reports whether a recorded token count is present and equals want.
func isTokens(got *int64, want int64) bool { return got != nil && *got == want }

// TestTokensAreAsReported covers decision note 0020: a reply without usage
// leaves the token fields out of the record (never 0, never an estimate), a
// reported zero stays zero, and cached and reasoning tokens are recorded
// beside the input and output counts, not added to them.
func TestTokensAreAsReported(t *testing.T) {
	s, signer := newSession(t)
	r := New(s, Options{})
	r.Submit(chatExchange(`{"model":"gpt-x"}`, `{"choices":[]}`)) // no usage at all
	r.Submit(chatExchange(`{"model":"gpt-x"}`, `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`))
	r.Submit(chatExchange(`{"model":"gpt-x"}`, `{"choices":[],"usage":{"prompt_tokens":2006,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":1920},"completion_tokens_details":{"reasoning_tokens":192}}}`))
	r.Close()
	_ = s.Close("completed")
	calls := ofType(readRecords(t, s, signer), TypeModelCall)
	if len(calls) != 3 {
		t.Fatalf("model calls = %d", len(calls))
	}
	keys := func(i int) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(calls[i].Body, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	none := keys(0)
	for _, k := range []string{"input_tokens", "output_tokens", "cached_input_tokens", "cache_write_tokens", "reasoning_tokens"} {
		if _, ok := none[k]; ok {
			t.Errorf("a reply without usage recorded %q = %v", k, none[k])
		}
	}
	zero := keys(1)
	if zero["input_tokens"] != float64(0) || zero["output_tokens"] != float64(0) {
		t.Errorf("a reported zero was not kept: %v %v", zero["input_tokens"], zero["output_tokens"])
	}
	if _, ok := zero["cached_input_tokens"]; ok {
		t.Error("cached tokens recorded though the provider did not report them")
	}
	full := keys(2)
	want := map[string]float64{"input_tokens": 2006, "output_tokens": 300, "cached_input_tokens": 1920, "reasoning_tokens": 192}
	for k, v := range want {
		if full[k] != v {
			t.Errorf("%s = %v, want %v", k, full[k], v)
		}
	}
	if _, ok := full["cache_write_tokens"]; ok {
		t.Error("cache_write_tokens recorded for OpenAI")
	}
}

func TestToolArgumentsAreRedacted(t *testing.T) {
	rules, err := scrub.Compile(scrub.Config{
		Patterns: []scrub.NamedPattern{{Name: "mrn", Regex: `MRN-\d{6}`}},
		Fields:   []string{"note"},
	}, []string{"all"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	scrub.SetRules(rules)
	t.Cleanup(func() { scrub.SetRules(nil) })

	s, signer := newSession(t)
	r := New(s, Options{Actor: adr.Actor{Type: "agent", ID: "agent.py", Verified: true}})
	args := `{"to":"ana@example.com","card":"4111 1111 1111 1111","mrn":"MRN-123456","note":"secret text","ip":"203.0.113.9"}`
	r.Submit(chatExchange(
		`{"model":"gpt-x","messages":[{"role":"user","content":"go"}]}`,
		`{"model":"gpt-x","choices":[{"index":0,"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"call_1","function":{"name":"send","arguments":`+strconv.Quote(args)+`}}]}}]}`))
	r.Close()
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	req := ofType(readRecords(t, s, signer), TypeToolRequested)
	if len(req) != 1 {
		t.Fatalf("tool_requested = %d", len(req))
	}
	got := string(req[0].Body)
	for _, leak := range []string{"ana@example.com", "4111", "MRN-123456", "secret text", "203.0.113.9"} {
		if strings.Contains(got, leak) {
			t.Errorf("arguments leak %q: %s", leak, got)
		}
	}
	for _, want := range []string{"[REDACTED:email]", "[REDACTED:credit_card]", "[REDACTED:mrn]", "[REDACTED:ip_address]"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q: %s", want, got)
		}
	}
	// The hash still covers the raw arguments.
	if req[0].Action.ArgsRawHash != hashOf([]byte(args)) {
		t.Error("args hash changed")
	}
}
