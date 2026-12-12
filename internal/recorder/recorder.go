// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package recorder turns proxied exchanges into NOCFort ADR events. It runs
// on its own goroutine behind a bounded queue: when the queue is full,
// exchanges are dropped and counted, and the count is written as an adr.gap
// record, so the agent never waits on the recorder.
package recorder

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nocfort-hq/pansophical/internal/otel"
	"github.com/nocfort-hq/pansophical/internal/providers"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Event types written by the recorder.
const (
	TypeModelCall     = "pansophical.model_call"
	TypeToolRequested = "pansophical.tool_requested"
	TypeToolResult    = "pansophical.tool_result"
	// TypeRefused is a call not forwarded because recording was broken and
	// --require-record was set (decision note 0010).
	TypeRefused = "pansophical.refused"
)

// DefaultQueueSize is how many exchanges can wait for the recorder.
const DefaultQueueSize = 1024

// DefaultQueueBytes caps the copied bodies waiting in the queue, so the
// process that records cannot run out of memory (decision 0007).
const DefaultQueueBytes = 512 << 20

// DefaultRetryEvery is the default Options.RetryEvery.
const DefaultRetryEvery = time.Second

// maxDecodedBytes caps decompressed bodies.
const maxDecodedBytes = 64 << 20

// Store is the part of session.Session the recorder uses.
type Store interface {
	Append(e adr.Event) (adr.Record, error)
	Gap(start, end time.Time, dropped int64, reason string) error
	PutBlob(role, mediaType string, data []byte) (adr.Blob, error)
}

// Options configures a Recorder.
type Options struct {
	// Actor is written on every event (Verified is forced to false).
	Actor adr.Actor
	// QueueSize defaults to DefaultQueueSize.
	QueueSize int
	// QueueBytes defaults to DefaultQueueBytes.
	QueueBytes int64
	// Clock defaults to time.Now.
	Clock func() time.Time
	// RetryEvery is how often, while records are being lost, the recorder
	// tries to write the pending gap without waiting for the next call, so
	// --require-record lets calls through again soon after the disk has
	// room. It defaults to DefaultRetryEvery.
	RetryEvery time.Duration
	// IdentityHeaders are request headers whose value names who the call
	// was made for, as reported by the app (decision 0006). Credential
	// headers must be refused before they get here.
	IdentityHeaders []string
}

// Stats counts what the recorder did.
type Stats struct {
	ModelCalls   int64
	ToolCalls    int64
	Spans        int64 // GenAI spans recorded
	SpansSkipped int64 // spans that are not GenAI work, counted only
	Dropped      int64 // model calls and spans lost, including copies that could not be written (gaps)
}

// Health is the recorder's state right now, for /healthz.
type Health struct {
	Degraded bool  // records are being dropped or cannot be written
	Dropped  int64 // lost so far, including any not yet written as a gap
}

// job is one queued item: a proxied exchange or a span batch.
type job struct {
	ex      *proxy.Exchange
	refused *proxy.Exchange
	spans   *otel.Batch
	gap     *lostCopies
	size    int64
}

// lostCopies is a gap reported from outside, such as a forwarder restart.
type lostCopies struct {
	start  time.Time
	n      int64
	reason string
}

// Recorder writes exchanges to a Store.
type Recorder struct {
	store Store
	opts  Options
	queue chan job
	done  chan struct{}
	once  sync.Once

	dropped      atomic.Int64
	queuedBytes  atomic.Int64
	totalDropped atomic.Int64 // lost and written in a queue-full or reported gap
	totalFailed  atomic.Int64 // lost because they could not be written
	dropMu       sync.Mutex
	dropStart    time.Time

	// owned by the run goroutine
	seenResults  map[string]bool
	toolNames    map[string]string
	failed       int64
	failStart    time.Time
	failReason   string
	failing      atomic.Bool
	modelCalls   atomic.Int64
	toolCalls    atomic.Int64
	spans        atomic.Int64
	spansSkipped atomic.Int64
}

// New starts a Recorder.
func New(store Store, opts Options) *Recorder {
	if opts.QueueSize <= 0 {
		opts.QueueSize = DefaultQueueSize
	}
	if opts.QueueBytes <= 0 {
		opts.QueueBytes = DefaultQueueBytes
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.RetryEvery <= 0 {
		opts.RetryEvery = DefaultRetryEvery
	}
	opts.Actor.Verified = false
	r := &Recorder{
		store:       store,
		opts:        opts,
		queue:       make(chan job, opts.QueueSize),
		done:        make(chan struct{}),
		seenResults: map[string]bool{},
		toolNames:   map[string]string{},
	}
	go r.run()
	return r
}

// Submit queues an exchange without blocking. It is a proxy.Sink.
func (r *Recorder) Submit(ex *proxy.Exchange) {
	r.enqueue(job{ex: ex, size: int64(len(ex.ReqBody) + len(ex.RespBody))}, ex.Start, 1)
}

// Refused records a call that was not forwarded because recording was
// broken (--require-record). It never blocks; if the queue is full the
// refusal is counted in the next gap.
func (r *Recorder) Refused(ex *proxy.Exchange) {
	r.enqueue(job{refused: ex}, ex.Start, 1)
}

// Lost records that n model calls from start on could not be copied, for
// example because the forwarder died while serving them. It never blocks.
func (r *Recorder) Lost(start time.Time, n int64, reason string) {
	if n <= 0 {
		return
	}
	r.enqueue(job{gap: &lostCopies{start: start, n: n, reason: reason}}, start, n)
}

// SubmitSpans queues a span batch without blocking. It is an otel.Sink and
// returns false when the batch was dropped.
func (r *Recorder) SubmitSpans(b *otel.Batch) bool {
	return r.enqueue(job{spans: b}, b.Received, int64(b.Spans))
}

func (r *Recorder) enqueue(j job, at time.Time, n int64) bool {
	if r.queuedBytes.Add(j.size) > r.opts.QueueBytes && j.size > 0 {
		r.queuedBytes.Add(-j.size)
		r.noteDrop(at, n)
		return false
	}
	select {
	case r.queue <- j:
		return true
	default:
		r.queuedBytes.Add(-j.size)
		r.noteDrop(at, n)
		return false
	}
}

func (r *Recorder) noteDrop(at time.Time, n int64) {
	r.dropMu.Lock()
	defer r.dropMu.Unlock()
	if r.dropped.Load() == 0 {
		r.dropStart = at
	}
	r.dropped.Add(n)
}

// Status returns the queue fill (items waiting, queue size) and the copies
// lost so far, for the session's status file. Safe to call at any time.
func (r *Recorder) Status() (queueUsed, queueLimit, dropped int64) {
	return int64(len(r.queue)), int64(cap(r.queue)), r.Health().Dropped
}

// Close stops accepting exchanges, writes everything queued and returns
// once done. Submit must not be called after Close.
func (r *Recorder) Close() Stats {
	r.once.Do(func() { close(r.queue) })
	<-r.done
	return Stats{
		ModelCalls: r.modelCalls.Load(), ToolCalls: r.toolCalls.Load(),
		Spans: r.spans.Load(), SpansSkipped: r.spansSkipped.Load(), Dropped: r.totalDropped.Load() + r.totalFailed.Load(),
	}
}

// Health reports whether records are currently being lost. It is safe to
// call at any time.
func (r *Recorder) Health() Health {
	pending := r.dropped.Load()
	return Health{Degraded: pending > 0 || r.failing.Load(), Dropped: r.totalDropped.Load() + r.totalFailed.Load() + pending}
}

func (r *Recorder) run() {
	defer close(r.done)
	retry := time.NewTicker(r.opts.RetryEvery)
	defer retry.Stop()
	for {
		select {
		case j, ok := <-r.queue:
			if !ok {
				r.writeDropGap()
				r.writeFailGap()
				return
			}
			r.process(j)
		case <-retry.C:
			// Nothing may arrive while --require-record refuses calls, so
			// try the pending gaps here too.
			r.writeDropGap()
			r.writeFailGap()
		}
	}
}

func (r *Recorder) process(j job) {
	r.queuedBytes.Add(-j.size)
	r.writeDropGap()
	switch {
	case j.gap != nil:
		r.handleSafely(j.gap.start, j.gap.n, func() error {
			if err := r.store.Gap(j.gap.start, r.opts.Clock(), j.gap.n, truncate(clean(j.gap.reason), 1000)); err != nil {
				return err //nolint:wrapcheck // session errors are already prefixed
			}
			r.totalDropped.Add(j.gap.n)
			return nil
		})
	case j.ex != nil:
		r.handleSafely(j.ex.Start, 1, func() error { return r.handle(j.ex) })
	case j.refused != nil:
		r.handleSafely(j.refused.Start, 1, func() error { return r.writeRefused(j.refused) })
	default:
		r.handleSafely(j.spans.Received, int64(j.spans.Spans), func() error { return r.handleSpans(j.spans) })
	}
}

func (r *Recorder) writeDropGap() {
	r.dropMu.Lock()
	n := r.dropped.Swap(0)
	start := r.dropStart
	r.dropMu.Unlock()
	if n == 0 {
		return
	}
	if err := r.store.Gap(start, r.opts.Clock(), n, "recorder queue full: model calls or spans dropped"); err != nil {
		r.noteFailure(start, n, err)
		return
	}
	r.totalDropped.Add(n)
}

// handleSafely records one job; a panic in a parser becomes a gap.
func (r *Recorder) handleSafely(start time.Time, n int64, handle func() error) {
	defer func() {
		if p := recover(); p != nil {
			r.noteFailure(start, n, fmt.Errorf("recorder error: %v", p))
			r.writeFailGap()
		}
	}()
	if err := handle(); err != nil {
		r.noteFailure(start, n, err)
		return
	}
	r.writeFailGap()
}

// handleSpans writes the GenAI spans of a batch (decision 0004).
func (r *Recorder) handleSpans(b *otel.Batch) error {
	recs, skipped := otel.Map(b)
	r.spansSkipped.Add(int64(skipped))
	for _, sr := range recs {
		var blobs []adr.Blob
		if len(sr.Raw) > 0 {
			blob, err := r.store.PutBlob("other", "application/json", sr.Raw)
			if err != nil {
				return err //nolint:wrapcheck // session errors are already prefixed
			}
			blobs = append(blobs, blob)
		}
		_, err := r.store.Append(adr.Event{
			Type:        sr.Type,
			Actor:       r.actor(),
			Action:      sr.Action,
			Decision:    &adr.Decision{Outcome: "observed"},
			Context:     sr.Context,
			Blobs:       blobs,
			Correlation: sr.Correlation,
			Body:        sr.Body,
		})
		if err != nil {
			return err //nolint:wrapcheck // session errors are already prefixed
		}
		r.spans.Add(1)
	}
	return nil
}

func (r *Recorder) noteFailure(start time.Time, n int64, err error) {
	if r.failed == 0 {
		r.failStart = start
		r.failReason = err.Error()
	}
	r.failed += n
	r.totalFailed.Add(n)
	r.failing.Store(true)
}

// writeFailGap writes one gap for earlier failed writes, once writing works.
func (r *Recorder) writeFailGap() {
	if r.failed == 0 {
		return
	}
	reason := r.failReason
	if len(reason) > 1000 {
		reason = reason[:1000]
	}
	if err := r.store.Gap(r.failStart, r.opts.Clock(), r.failed, "could not record: "+reason); err != nil {
		return
	}
	r.failed = 0
	r.failing.Store(false)
}

func (r *Recorder) writeRefused(ex *proxy.Exchange) error {
	host := ""
	if u, err := url.Parse(ex.Upstream); err == nil {
		host = u.Host
	}
	path, _, _ := strings.Cut(ex.Path, "?")
	_, err := r.store.Append(adr.Event{
		Type:     TypeRefused,
		Actor:    r.actor(),
		Action:   &adr.Action{Kind: "model_call", Target: host},
		Decision: &adr.Decision{Outcome: "error", Reason: "require_record: recording unavailable"},
		Body: map[string]any{
			"time": ex.Start.UTC().Format(time.RFC3339Nano), "provider": ex.Provider, "method": ex.Method,
			"host": host, "path": truncate(clean(path), 300), "reason": "recording unavailable (--require-record)",
		},
	})
	return err //nolint:wrapcheck // session errors are already prefixed
}

func (r *Recorder) actor() *adr.Actor {
	if r.opts.Actor.ID == "" {
		return nil
	}
	a := r.opts.Actor
	return &a
}

func (r *Recorder) handle(ex *proxy.Exchange) error {
	reqBody := decode(ex.ReqBody, ex.ReqHeader)
	respBody := decode(ex.RespBody, ex.RespHeader)
	call := providers.Parse(ex.Provider, ex.Path, reqBody, respBody)
	reported, onBehalfOf := r.identity(ex.ReqHeader, call.Identity)

	var blobs []adr.Blob
	if len(reqBody) > 0 {
		b, err := r.store.PutBlob("request", mediaType(ex.ReqHeader), scrub.Content(reqBody))
		if err != nil {
			return err //nolint:wrapcheck // session errors are already prefixed
		}
		blobs = append(blobs, b)
	}
	if len(respBody) > 0 {
		b, err := r.store.PutBlob("response", mediaType(ex.RespHeader), scrub.Content(respBody))
		if err != nil {
			return err //nolint:wrapcheck // session errors are already prefixed
		}
		blobs = append(blobs, b)
	}

	body := modelCallBody{
		Provider:          ex.Provider,
		API:               call.API,
		Model:             clean(call.Model),
		Stream:            call.Stream,
		Method:            ex.Method,
		Path:              clean(ex.Path),
		Upstream:          ex.Upstream,
		Status:            int64(ex.Status),
		LatencyMS:         ex.Duration.Milliseconds(),
		FirstByteMS:       ex.FirstByte.Milliseconds(),
		InputTokens:       tokenCount(call.InputTokens),
		OutputTokens:      tokenCount(call.OutputTokens),
		CachedInputTokens: tokenCount(call.CachedInputTokens),
		CacheWriteTokens:  tokenCount(call.CacheWriteTokens),
		ReasoningTokens:   tokenCount(call.ReasoningTokens),
		Tools:             cleanAll(call.Tools),
		FinishReason:      clean(call.FinishReason),
		Error:             clean(ex.Err),
		RequestTruncated:  ex.ReqTrunc,
		ResponseTruncated: ex.RespTrunc,
		RequestHeaders:    cleanHeaders(ex.ReqHeader),
		ResponseHeaders:   cleanHeaders(ex.RespHeader),
		Traceparent:       clean(ex.ReqHeader.Get("traceparent")),
		ReportedIdentity:  reported,
	}
	for _, tc := range call.ToolCalls {
		body.ToolCalls = append(body.ToolCalls, clean(tc.ID))
	}
	action := &adr.Action{Kind: "model_call", Target: ex.Upstream}
	if call.Model != "" {
		action.Name = truncate(clean(call.Model), 256)
	}
	rec, err := r.store.Append(adr.Event{
		Type:        TypeModelCall,
		Actor:       r.actor(),
		OnBehalfOf:  onBehalfOf,
		Action:      action,
		Decision:    &adr.Decision{Outcome: "observed"},
		Blobs:       blobs,
		Correlation: correlation(ex),
		Body:        body,
	})
	if err != nil {
		return err //nolint:wrapcheck // session errors are already prefixed
	}
	r.modelCalls.Add(1)

	for _, tr := range call.ToolResults {
		if err := r.toolResult(rec, tr, onBehalfOf); err != nil {
			return err
		}
	}
	for _, tc := range call.ToolCalls {
		if err := r.toolRequested(rec, tc, onBehalfOf); err != nil {
			return err
		}
	}
	return nil
}

type modelCallBody struct {
	Provider          string            `json:"provider"`
	API               string            `json:"api"`
	Model             string            `json:"model,omitzero"`
	Stream            bool              `json:"stream"`
	Method            string            `json:"method"`
	Path              string            `json:"path"`
	Upstream          string            `json:"upstream"`
	Status            int64             `json:"status"`
	LatencyMS         int64             `json:"latency_ms"`
	FirstByteMS       int64             `json:"first_byte_ms"`
	InputTokens       *int64            `json:"input_tokens,omitzero"`
	OutputTokens      *int64            `json:"output_tokens,omitzero"`
	CachedInputTokens *int64            `json:"cached_input_tokens,omitzero"`
	CacheWriteTokens  *int64            `json:"cache_write_tokens,omitzero"`
	ReasoningTokens   *int64            `json:"reasoning_tokens,omitzero"`
	Tools             []string          `json:"tools,omitzero"`
	ToolCalls         []string          `json:"tool_calls,omitzero"`
	FinishReason      string            `json:"finish_reason,omitzero"`
	Error             string            `json:"error,omitzero"`
	RequestTruncated  bool              `json:"request_truncated,omitzero"`
	ResponseTruncated bool              `json:"response_truncated,omitzero"`
	RequestHeaders    map[string]string `json:"request_headers,omitzero"`
	ResponseHeaders   map[string]string `json:"response_headers,omitzero"`
	Traceparent       string            `json:"traceparent,omitzero"`
	ReportedIdentity  []reportedID      `json:"reported_identity,omitzero"`
}

// tokenCount turns a token count read from a reply into the recorded value:
// nil (left out of the record) when the reply did not carry it. A count of
// zero that the provider did send stays zero (decision note 0020).
func tokenCount(n int64) *int64 {
	if n < 0 {
		return nil
	}
	return &n
}

type reportedID struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}

// Limits on identities reported by the app (decision 0006).
const (
	maxIdentities  = 8
	maxIdentityLen = 256
)

// identity collects who the app says the call was made for: configured
// headers first, then fields from the body. The first one becomes
// on_behalf_of, never verified.
func (r *Recorder) identity(h http.Header, fromBody []providers.Reported) ([]reportedID, *adr.Identity) {
	var out []reportedID
	add := func(source, v string) {
		if len(out) >= maxIdentities {
			return
		}
		v = strings.TrimSpace(strings.Map(func(c rune) rune {
			if unicode.IsControl(c) {
				return -1
			}
			return c
		}, truncate(clean(v), maxIdentityLen)))
		if v != "" {
			out = append(out, reportedID{Source: truncate(clean(source), maxIdentityLen), ID: v})
		}
	}
	for _, name := range r.opts.IdentityHeaders {
		add("header:"+http.CanonicalHeaderKey(name), h.Get(name))
	}
	for _, rep := range fromBody {
		add(rep.Source, rep.ID)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, &adr.Identity{ID: out[0].ID, Verified: false}
}

func (r *Recorder) toolRequested(call adr.Record, tc providers.ToolCall, onBehalfOf *adr.Identity) error {
	if tc.ID != "" {
		r.toolNames[tc.ID] = tc.Name
	}
	args := cleanContent(tc.Arguments)
	_, err := r.store.Append(adr.Event{
		Type:       TypeToolRequested,
		Actor:      r.actor(),
		OnBehalfOf: onBehalfOf,
		Action:     &adr.Action{Kind: "tool_call", Name: nonEmpty(truncate(clean(tc.Name), 256), "unknown"), ArgsRawHash: hashOf([]byte(tc.Arguments))},
		Decision:   &adr.Decision{Outcome: "observed"},
		Body: map[string]string{
			"tool_call_id":  clean(tc.ID),
			"tool_name":     clean(tc.Name),
			"arguments":     args,
			"model_call_id": call.ID,
		},
	})
	if err != nil {
		return err //nolint:wrapcheck // session errors are already prefixed
	}
	r.toolCalls.Add(1)
	return nil
}

// toolResult records a tool's output the first time its call ID is seen:
// agents resend the whole conversation on every request.
func (r *Recorder) toolResult(call adr.Record, tr providers.ToolResult, onBehalfOf *adr.Identity) error {
	if r.seenResults[tr.ID] {
		return nil
	}
	name := tr.Name
	if name == "" {
		name = r.toolNames[tr.ID]
	}
	hash := hashOf(tr.Content)
	_, err := r.store.Append(adr.Event{
		Type:       TypeToolResult,
		Actor:      r.actor(),
		OnBehalfOf: onBehalfOf,
		Action:     &adr.Action{Kind: "tool_call", Name: nonEmpty(truncate(clean(name), 256), "unknown")},
		Decision:   &adr.Decision{Outcome: "observed"},
		Context: []adr.ContextItem{{
			SourceType:  "tool_result",
			SourceID:    nonEmpty(truncate(clean(tr.ID), 256), "unknown"),
			ContentHash: hash,
			Trust:       "untrusted",
		}},
		Body: toolResultBody{
			ToolCallID:  clean(tr.ID),
			ToolName:    clean(name),
			ContentHash: hash,
			Size:        int64(len(tr.Content)),
			ModelCallID: call.ID,
		},
	})
	if err != nil {
		return err //nolint:wrapcheck // session errors are already prefixed
	}
	r.seenResults[tr.ID] = true
	return nil
}

type toolResultBody struct {
	ToolCallID  string `json:"tool_call_id"`
	ToolName    string `json:"tool_name,omitzero"`
	ContentHash string `json:"content_hash"`
	Size        int64  `json:"size"`
	ModelCallID string `json:"model_call_id"`
}

func correlation(ex *proxy.Exchange) *adr.Correlation {
	var c adr.Correlation
	// W3C traceparent: version-traceid-parentid-flags.
	if parts := strings.Split(ex.ReqHeader.Get("traceparent"), "-"); len(parts) == 4 && len(parts[1]) == 32 && len(parts[2]) == 16 {
		c.TraceID, c.ParentID = parts[1], parts[2]
	}
	for _, h := range []string{"x-request-id", "request-id"} {
		if v := ex.RespHeader.Get(h); v != "" {
			c.RequestID = truncate(v, 128)
			break
		}
	}
	if c == (adr.Correlation{}) {
		return nil
	}
	return &c
}

// decode undoes gzip or deflate content encoding for parsing and storage.
// Anything else (br, zstd) is kept as sent.
func decode(b []byte, h http.Header) []byte {
	if len(b) == 0 || h == nil {
		return b
	}
	var rd io.Reader
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding"))) {
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return b
		}
		rd = zr
	case "deflate":
		rd = flate.NewReader(bytes.NewReader(b))
	default:
		return b
	}
	out, err := io.ReadAll(io.LimitReader(rd, maxDecodedBytes))
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return b
	}
	return out
}

func mediaType(h http.Header) string {
	if h == nil {
		return ""
	}
	return truncate(h.Get("Content-Type"), 255)
}

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// truncate cuts s to at most n bytes of valid UTF-8.
func truncate(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clean scrubs secrets and makes s valid UTF-8 for a record.
func clean(s string) string {
	return strings.ToValidUTF8(scrub.String(s), "\uFFFD")
}

// cleanContent is clean plus the optional PII and custom rules. Use it for
// free text that comes from the agent or a tool (arguments, messages).
func cleanContent(s string) string {
	return strings.ToValidUTF8(scrub.ContentString(s), "\uFFFD")
}

func cleanHeaders(h http.Header) map[string]string {
	m := scrub.Headers(h)
	for k, v := range m {
		if !utf8.ValidString(k) {
			delete(m, k)
			continue
		}
		m[k] = strings.ToValidUTF8(v, "\uFFFD")
	}
	return m
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func cleanAll(ss []string) []string {
	if len(ss) == 0 {
		return nil
	}
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, clean(s))
	}
	return out
}
