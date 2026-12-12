// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package mcp relays MCP traffic (stdio or Streamable HTTP) unchanged and
// records each tool list, tool call and other request as NOCFort ADR
// records. See decision 0005.
package mcp

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Record types.
const (
	TypeInitialize   = "pansophical.mcp_initialize"
	TypeToolList     = "pansophical.mcp_tool_list"
	TypeToolCall     = "pansophical.mcp_tool_call"
	TypeRequest      = "pansophical.mcp_request"
	TypeNotification = "pansophical.mcp_notification"
	// TypeRefused is a message not passed on because recording was broken
	// and --require-record was set (decision note 0010).
	TypeRefused = "pansophical.refused"
)

// RefusedCode and RefusedMessage make the JSON-RPC error a client gets for
// a refused request.
const (
	RefusedCode    = -32000
	RefusedMessage = "Pansophical did not forward this request: recording is not working right now and --require-record is set. Retry shortly; the Pansophical output names the cause."
)

// Directions of a message.
const (
	ClientToServer = "client_to_server"
	ServerToClient = "server_to_client"
)

// MaxMessageBytes caps the copy of one message kept for the record.
const MaxMessageBytes = 32 << 20

// maxPending caps requests waiting for a response.
const maxPending = 10_000

// Store is the part of session.Session the recorder uses.
type Store interface {
	Append(e adr.Event) (adr.Record, error)
	Gap(start, end time.Time, dropped int64, reason string) error
	PutBlob(role, mediaType string, data []byte) (adr.Blob, error)
}

// Message is one JSON-RPC message copied from the wire.
type Message struct {
	Dir   string
	Raw   []byte
	Trunc bool
	// Refused, when set, records a refused message instead (the JSON-RPC
	// method or HTTP request refused); Raw is empty.
	Refused string
	At      time.Time
}

// Stats counts what was recorded.
type Stats struct {
	ToolCalls, Requests, Notifications, Dropped int64
}

type wire struct {
	ID     jsontext.Value `json:"id"`
	Method string         `json:"method"`
	Params jsontext.Value `json:"params"`
	Result jsontext.Value `json:"result"`
	Error  *struct {
		Code    int64  `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type pending struct {
	method string
	params jsontext.Value
	raw    []byte
	at     time.Time
}

// Recorder writes MCP messages to a Store from its own goroutine.
type Recorder struct {
	store Store
	clock func() time.Time
	queue chan Message
	done  chan struct{}
	once  sync.Once

	dropped   atomic.Int64
	dropMu    sync.Mutex
	dropStart time.Time

	// owned by the run goroutine
	pending      map[string]*pending // dir + "\x00" + id
	client       string
	server       string
	lastListHash string
	failed       int64
	failStart    time.Time
	failReason   string
	failing      atomic.Bool
	counted      map[string]int64 // notifications counted, not recorded
	toolCalls    atomic.Int64
	requests     atomic.Int64
	notes        atomic.Int64
	totalDropped atomic.Int64
}

// NewRecorder starts a Recorder with a queue of size n (0 = 1,024).
func NewRecorder(store Store, n int, clock func() time.Time) *Recorder {
	if n <= 0 {
		n = 1024
	}
	if clock == nil {
		clock = time.Now
	}
	r := &Recorder{
		store: store, clock: clock, queue: make(chan Message, n), done: make(chan struct{}),
		pending: map[string]*pending{}, counted: map[string]int64{},
	}
	go r.run()
	return r
}

// Submit queues a message without blocking.
func (r *Recorder) Submit(m Message) {
	select {
	case r.queue <- m:
	default:
		r.dropMu.Lock()
		if r.dropped.Load() == 0 {
			r.dropStart = m.At
		}
		r.dropped.Add(1)
		r.dropMu.Unlock()
	}
}

// Close writes what is queued, records requests that never got a response,
// and returns the counts. Notifications counted but not recorded are
// returned by Counted.
func (r *Recorder) Close() Stats {
	r.once.Do(func() { close(r.queue) })
	<-r.done
	return Stats{ToolCalls: r.toolCalls.Load(), Requests: r.requests.Load(), Notifications: r.notes.Load(), Dropped: r.totalDropped.Load()}
}

// Counted returns notifications that were counted, not recorded. Call after Close.
func (r *Recorder) Counted() map[string]int64 { return r.counted }

// Client is the MCP client's name from initialize. Call after Close.
func (r *Recorder) Client() string { return r.client }

// Status returns the queue fill (messages waiting, queue size) and the
// messages lost so far, for the session's status file. Safe to call at any
// time.
func (r *Recorder) Status() (queueUsed, queueLimit, dropped int64) {
	return int64(len(r.queue)), int64(cap(r.queue)), r.totalDropped.Load() + r.dropped.Load()
}

// Healthy reports whether messages can be recorded right now: nothing is
// being dropped, writes succeed and the queue has room. Safe to call at
// any time.
func (r *Recorder) Healthy() bool {
	return r.dropped.Load() == 0 && !r.failing.Load() && len(r.queue) < cap(r.queue)
}

// Refused records that a message was not passed on (--require-record).
// what is the JSON-RPC method, or the HTTP method and path.
func (r *Recorder) Refused(what string, at time.Time) {
	r.Submit(Message{Dir: ClientToServer, Refused: what, At: at})
}

func (r *Recorder) run() {
	defer close(r.done)
	for m := range r.queue {
		r.writeDropGap()
		if m.Refused != "" {
			r.safely(m.At, func() error { return r.writeRefused(m) })
			continue
		}
		r.safely(m.At, func() error { return r.handle(m) })
	}
	r.writeDropGap()
	keys := make([]string, 0, len(r.pending))
	for k := range r.pending {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		p := r.pending[k]
		dir, id, _ := strings.Cut(k, "\x00")
		r.safely(p.at, func() error { return r.writeRequest(dir, id, p, nil, nil, time.Time{}, "no_response") })
	}
	r.writeFailGap()
}

func (r *Recorder) safely(at time.Time, f func() error) {
	defer func() {
		if p := recover(); p != nil {
			r.noteFailure(at, fmt.Errorf("recorder error: %v", p))
			r.writeFailGap()
		}
	}()
	if err := f(); err != nil {
		r.noteFailure(at, err)
		return
	}
	r.writeFailGap()
}

func (r *Recorder) noteFailure(at time.Time, err error) {
	if r.failed == 0 {
		r.failStart, r.failReason = at, err.Error()
	}
	r.failed++
	r.failing.Store(true)
}

func (r *Recorder) writeFailGap() {
	if r.failed == 0 {
		return
	}
	if r.store.Gap(r.failStart, r.clock(), r.failed, "could not record: "+clean(r.failReason, 1000)) == nil {
		r.failed = 0
		r.failing.Store(false)
	}
}

func (r *Recorder) writeRefused(m Message) error {
	_, err := r.store.Append(adr.Event{
		Type:     TypeRefused,
		Actor:    r.actor(),
		Action:   &adr.Action{Kind: "other", Name: clean(m.Refused, 200), Target: r.target()},
		Decision: &adr.Decision{Outcome: "error", Reason: "require_record: recording unavailable"},
		Body: map[string]any{
			"time": m.At.UTC().Format(time.RFC3339Nano), "method": clean(m.Refused, 200),
			"reason": "recording unavailable (--require-record)",
		},
	})
	return err //nolint:wrapcheck // session errors are already prefixed
}

// Refusal says what to do with a client-to-server line while recording is
// broken under --require-record. A request (method and id) is not passed
// on and gets reply, a JSON-RPC error line; a notification (method, no
// id) is not passed on and gets no reply; anything else, such as the
// client's response to a server request, passes. method names what was
// refused.
func Refusal(line []byte) (refuse bool, reply []byte, method string) {
	raw := bytes.TrimSpace(line)
	if len(raw) == 0 {
		return false, nil, ""
	}
	one := func(v jsontext.Value) (bool, []byte, string) {
		var w wire
		if json.Unmarshal(v, &w) != nil || w.Method == "" {
			return false, nil, ""
		}
		if len(w.ID) == 0 || string(w.ID) == "null" {
			return true, nil, w.Method
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": w.ID, "error": map[string]any{"code": RefusedCode, "message": RefusedMessage}})
		return true, b, w.Method
	}
	var batch []jsontext.Value
	if raw[0] != '[' || json.Unmarshal(raw, &batch) != nil {
		refuse, reply, method := one(raw)
		if reply != nil {
			reply = append(reply, '\n')
		}
		return refuse, reply, method
	}
	var replies []jsontext.Value
	var methods []string
	for _, v := range batch {
		if refuse, reply, method := one(v); refuse {
			methods = append(methods, method)
			if reply != nil {
				replies = append(replies, reply)
			}
		}
	}
	if len(methods) == 0 {
		return false, nil, ""
	}
	if len(replies) > 0 {
		reply, _ = json.Marshal(replies)
		reply = append(reply, '\n')
	}
	return true, reply, strings.Join(methods, ",")
}

func (r *Recorder) writeDropGap() {
	r.dropMu.Lock()
	n := r.dropped.Swap(0)
	start := r.dropStart
	r.dropMu.Unlock()
	if n == 0 {
		return
	}
	r.totalDropped.Add(n)
	if err := r.store.Gap(start, r.clock(), n, "recorder queue full: MCP messages dropped"); err != nil {
		r.noteFailure(start, err)
	}
}

// handle reads one message (or batch) and records what it completes.
func (r *Recorder) handle(m Message) error {
	raw := bytes.TrimSpace(m.Raw)
	if len(raw) == 0 {
		return nil
	}
	var batch []jsontext.Value
	if raw[0] == '[' && json.Unmarshal(raw, &batch) == nil {
		for _, one := range batch {
			if err := r.handleOne(m, one); err != nil {
				return err
			}
		}
		return nil
	}
	return r.handleOne(m, raw)
}

func (r *Recorder) handleOne(m Message, raw []byte) error {
	var w wire
	if m.Trunc || json.Unmarshal(raw, &w) != nil {
		return r.writeUnparsed(m, raw)
	}
	id := idString(w.ID)
	switch {
	case w.Method != "" && id != "": // request
		p := &pending{method: w.Method, params: w.Params, raw: raw, at: m.At}
		if len(r.pending) >= maxPending {
			// A peer that never answers must not grow memory without bound.
			return r.writeRequest(m.Dir, id, p, nil, nil, time.Time{}, "too_many_pending")
		}
		r.pending[m.Dir+"\x00"+id] = p
		return nil
	case w.Method != "": // notification
		switch w.Method {
		case "notifications/tools/list_changed", "notifications/cancelled", "notifications/initialized":
			return r.writeNotification(m, w)
		}
		r.counted[w.Method]++
		return nil
	case id != "": // response: it answers a request sent the other way
		reqDir := ClientToServer
		if m.Dir == ClientToServer {
			reqDir = ServerToClient
		}
		key := reqDir + "\x00" + id
		p, ok := r.pending[key]
		if !ok {
			return r.writeUnparsed(m, raw)
		}
		delete(r.pending, key)
		return r.writeRequest(reqDir, id, p, &w, raw, m.At, "")
	}
	return r.writeUnparsed(m, raw)
}

func (r *Recorder) target() string {
	if r.server == "" {
		return "mcp"
	}
	return "mcp:" + r.server
}

func (r *Recorder) actor() *adr.Actor {
	if r.client == "" {
		return nil
	}
	return &adr.Actor{Type: "agent", ID: r.client, Verified: false}
}

func (r *Recorder) blobs(req, resp []byte) ([]adr.Blob, error) {
	var out []adr.Blob
	for _, x := range []struct {
		role string
		b    []byte
	}{{"request", req}, {"response", resp}} {
		if len(x.b) == 0 {
			continue
		}
		b, err := r.store.PutBlob(x.role, "application/json", scrub.Content(x.b))
		if err != nil {
			return nil, err //nolint:wrapcheck // session errors are prefixed
		}
		out = append(out, b)
	}
	return out, nil
}

// writeRequest records a request and its response (w nil: none came).
func (r *Recorder) writeRequest(dir, id string, p *pending, w *wire, respRaw []byte, respAt time.Time, outcome string) error {
	body := map[string]any{
		"method":    clean(p.method, 256),
		"direction": dir,
		"id":        clean(id, 128),
	}
	if outcome != "" {
		body["outcome"] = outcome
	}
	if w != nil {
		body["latency_ms"] = max(respAt.Sub(p.at).Milliseconds(), 0)
		if w.Error != nil {
			body["error_code"] = w.Error.Code
			body["error_message"] = cleanContent(w.Error.Message, 1024)
		}
	}
	typ := TypeRequest
	action := &adr.Action{Kind: "other", Name: clean(p.method, 256), Target: r.target()}
	var result jsontext.Value
	if w != nil {
		result = w.Result
	}

	switch p.method {
	case "initialize":
		r.initialize(p.params, result, body)
		typ = TypeInitialize
		action.Target = r.target()
	case "tools/list":
		if len(result) > 0 {
			typ = TypeToolList
			action.Kind = "tool_list"
			r.toolList(result, body)
		}
	case "tools/call":
		typ = TypeToolCall
		var params struct {
			Name      string         `json:"name"`
			Arguments jsontext.Value `json:"arguments"`
		}
		_ = json.Unmarshal(p.params, &params)
		action.Kind = "tool_call"
		action.Name = nonEmpty(clean(params.Name, 256), "unknown")
		body["tool_name"] = clean(params.Name, 256)
		if len(params.Arguments) > 0 {
			action.ArgsRawHash = hashJSON(params.Arguments)
		}
		if len(result) > 0 {
			var res struct {
				IsError bool `json:"isError"`
			}
			_ = json.Unmarshal(result, &res)
			body["is_error"] = res.IsError
			body["result_hash"] = hashJSON(result)
			body["result_size"] = int64(len(result))
		}
	}
	blobs, err := r.blobs(p.raw, respRaw)
	if err != nil {
		return err
	}
	if _, err := r.store.Append(adr.Event{
		Type: typ, Actor: r.actor(), Action: action, Decision: &adr.Decision{Outcome: "observed"},
		Blobs: blobs, Body: body,
	}); err != nil {
		return err //nolint:wrapcheck // session errors are prefixed
	}
	if typ == TypeToolCall {
		r.toolCalls.Add(1)
	} else {
		r.requests.Add(1)
	}
	return nil
}

func (r *Recorder) initialize(params, result jsontext.Value, body map[string]any) {
	var req struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
	}
	_ = json.Unmarshal(params, &req)
	var res struct {
		ProtocolVersion string                    `json:"protocolVersion"`
		Capabilities    map[string]jsontext.Value `json:"capabilities"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	_ = json.Unmarshal(result, &res)
	r.client = clean(req.ClientInfo.Name, 200)
	r.server = clean(res.ServerInfo.Name, 200)
	setStr(body, "client_name", req.ClientInfo.Name)
	setStr(body, "client_version", req.ClientInfo.Version)
	setStr(body, "server_name", res.ServerInfo.Name)
	setStr(body, "server_version", res.ServerInfo.Version)
	setStr(body, "protocol_version", nonEmpty(res.ProtocolVersion, req.ProtocolVersion))
	var caps []string
	for k := range res.Capabilities {
		caps = append(caps, clean(k, 64))
	}
	slices.Sort(caps)
	if len(caps) > 0 {
		body["server_capabilities"] = caps
	}
}

// toolList hashes each tool definition and the whole list, and notes when
// the list differs from the last one seen.
func (r *Recorder) toolList(result jsontext.Value, body map[string]any) {
	var res struct {
		Tools      []jsontext.Value `json:"tools"`
		NextCursor string           `json:"nextCursor"`
	}
	_ = json.Unmarshal(result, &res)
	type tool struct{ name, hash string }
	tools := make([]tool, 0, len(res.Tools))
	for _, t := range res.Tools {
		var n struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(t, &n)
		tools = append(tools, tool{clean(n.Name, 256), hashJSON(t)})
	}
	slices.SortFunc(tools, func(a, b tool) int { return strings.Compare(a.name, b.name) })
	var all strings.Builder
	names := make([]string, 0, len(tools))
	hashes := map[string]string{}
	for _, t := range tools {
		fmt.Fprintf(&all, "%s\x00%s\n", t.name, t.hash)
		names = append(names, t.name)
		if len(hashes) < 500 {
			hashes[t.name] = t.hash
		}
	}
	listHash := hashBytes([]byte(all.String()))
	body["tools"] = names
	body["tool_hashes"] = hashes
	body["list_hash"] = listHash
	body["count"] = int64(len(tools))
	if res.NextCursor != "" {
		body["next_cursor"] = clean(res.NextCursor, 256)
	}
	body["changed"] = r.lastListHash != "" && r.lastListHash != listHash
	if r.lastListHash != "" && r.lastListHash != listHash {
		body["previous_list_hash"] = r.lastListHash
	}
	r.lastListHash = listHash
}

func (r *Recorder) writeNotification(m Message, w wire) error {
	_, err := r.store.Append(adr.Event{
		Type: TypeNotification, Actor: r.actor(),
		Action:   &adr.Action{Kind: "other", Name: clean(w.Method, 256), Target: r.target()},
		Decision: &adr.Decision{Outcome: "observed"},
		Body:     map[string]any{"method": clean(w.Method, 256), "direction": m.Dir},
	})
	if err != nil {
		return err //nolint:wrapcheck // session errors are prefixed
	}
	r.notes.Add(1)
	return nil
}

func (r *Recorder) writeUnparsed(m Message, raw []byte) error {
	blobs, err := r.blobs(raw, nil)
	if err != nil {
		return err
	}
	_, err = r.store.Append(adr.Event{
		Type: TypeRequest, Actor: r.actor(),
		Action:   &adr.Action{Kind: "other", Name: "unparsed", Target: r.target()},
		Decision: &adr.Decision{Outcome: "observed"},
		Blobs:    blobs,
		Body:     map[string]any{"method": "unparsed", "direction": m.Dir, "truncated": m.Trunc},
	})
	if err != nil {
		return err //nolint:wrapcheck // session errors are prefixed
	}
	r.requests.Add(1)
	return nil
}

// LineSplitter cuts a byte stream into lines for the recorder while the
// caller passes the bytes on unchanged.
type LineSplitter struct {
	Dir   string
	Sink  func(Message)
	Clock func() time.Time
	buf   []byte
	trunc bool
}

// Write takes the next bytes of the stream.
func (s *LineSplitter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if room := MaxMessageBytes - len(s.buf); room > 0 {
			s.buf = append(s.buf, chunk[:min(len(chunk), room)]...)
			if len(chunk) > room {
				s.trunc = true
			}
		} else if len(chunk) > 0 {
			s.trunc = true
		}
		if i < 0 {
			break
		}
		s.emit()
		p = p[i+1:]
	}
	return n, nil
}

// Flush emits a final line with no newline.
func (s *LineSplitter) Flush() { s.emit() }

func (s *LineSplitter) emit() {
	if len(bytes.TrimSpace(s.buf)) > 0 {
		s.Sink(Message{Dir: s.Dir, Raw: s.buf, Trunc: s.trunc, At: s.Clock()})
	}
	s.buf, s.trunc = nil, false
}

// SSEMessages returns the data of each event in a text/event-stream body.
func SSEMessages(b []byte) [][]byte {
	var out [][]byte
	var data [][]byte
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), len(b)+1)
	flush := func() {
		if len(data) > 0 {
			out = append(out, bytes.Join(data, []byte("\n")))
		}
		data = nil
	}
	for sc.Scan() {
		line := bytes.TrimSuffix(sc.Bytes(), []byte("\r"))
		if len(line) == 0 {
			flush()
			continue
		}
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, append([]byte(nil), bytes.TrimPrefix(v, []byte(" "))...))
		}
	}
	flush()
	return out
}

func idString(v jsontext.Value) string {
	v = bytes.TrimSpace(v)
	if len(v) == 0 || string(v) == "null" {
		return ""
	}
	return string(v) // keeps "1" and 1 distinct, as JSON-RPC does
}

func hashJSON(v jsontext.Value) string {
	c := bytes.Clone(v)
	cv := jsontext.Value(c)
	if cv.Canonicalize() == nil {
		return hashBytes(cv)
	}
	return hashBytes(v)
}

func hashBytes(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func setStr(body map[string]any, k, v string) {
	if v != "" {
		body[k] = clean(v, 256)
	}
}

// cleanContent is clean plus the optional PII and custom rules, for free
// text that comes from the server or a tool.
func cleanContent(s string, n int) string {
	return trim(strings.ToValidUTF8(scrub.ContentString(s), "�"), n)
}

func clean(s string, n int) string {
	return trim(strings.ToValidUTF8(scrub.String(s), "�"), n)
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// FormatCounts turns counted notifications into a record body value.
func FormatCounts(m map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for k, v := range m {
		if len(out) < 50 {
			out[clean(k, 128)] = v
		}
	}
	return out
}
