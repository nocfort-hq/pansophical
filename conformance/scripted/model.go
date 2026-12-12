// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package scripted is a stand-in model provider for conformance tests. It is
// not a model: it replays a fixed script of tool calls and a final answer,
// speaking the OpenAI Chat Completions, OpenAI Responses and Anthropic
// Messages wire formats, streamed or not. Same script, same traffic, every
// run, so a recording can be checked against an answer key (decision 0014).
package scripted

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Call is one tool call the script makes. Arguments must be a JSON object.
type Call struct {
	Name      string
	Arguments string
}

// Step is one model reply: tool calls (several = parallel calls), or, when
// Calls is empty, the final text.
type Step struct {
	Calls []Call
	Text  string
}

// Standard is the script every fixture runs: two parallel calls (one with
// non-ASCII arguments), a call whose tool fails, then a final answer.
var Standard = []Step{
	{Calls: []Call{
		{Name: "add", Arguments: `{"a":2,"b":3}`},
		{Name: "lookup", Arguments: `{"city":"Zürich"}`},
	}},
	{Calls: []Call{{Name: "fail", Arguments: `{"reason":"boom"}`}}},
	{Text: "All three tools ran."},
}

// Model serves a script. Each request takes the next step; requests after
// the last step get the last step again, or start over when the model was
// made with NewCycling.
type Model struct {
	steps  []Step
	cycle  bool
	prefix string // put in front of call ids, so several models never share one

	mu       sync.Mutex
	requests int
	callSeq  int
	seen     []Seen
}

// Seen is what one request looked like on arrival: where it went, and which
// credential headers it carried (values included, so a test can check the
// key reached the provider; the key is fake).
type Seen struct {
	Path   string
	Query  string
	APIKey string // the api-key header (Azure OpenAI)
	Bearer string // the Authorization header
	XKey   string // the x-api-key header (Anthropic)
}

// New returns a Model for steps.
func New(steps []Step) *Model { return &Model{steps: steps} }

// NewCycling returns a Model that replays steps from the start when it reaches
// the end, for load and soak runs that make far more requests than any script
// has steps.
func NewCycling(steps []Step) *Model { return &Model{steps: steps, cycle: true} }

// Requests is how many model requests were served.
func (m *Model) Requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests
}

// Seen returns the requests received so far, in order.
func (m *Model) Seen() []Seen {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Seen(nil), m.seen...)
}

// next returns the step for this request and ids for its calls.
func (m *Model) next() (Step, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := min(m.requests, len(m.steps)-1)
	if m.cycle {
		i = m.requests % len(m.steps)
	}
	m.requests++
	st := m.steps[i]
	ids := make([]string, len(st.Calls))
	for j := range ids {
		m.callSeq++
		ids[j] = fmt.Sprintf("call_%s%04d", m.prefix, m.callSeq)
	}
	return st, ids
}

// ServeHTTP routes by path suffix, so any base path works.
func (m *Model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	m.mu.Lock()
	m.seen = append(m.seen, Seen{Path: r.URL.Path, Query: r.URL.RawQuery, APIKey: r.Header.Get("api-key"),
		Bearer: r.Header.Get("Authorization"), XKey: r.Header.Get("x-api-key")})
	m.mu.Unlock()
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	if req.Model == "" {
		req.Model = "scripted"
	}
	path := strings.TrimRight(r.URL.Path, "/")
	switch {
	case strings.HasSuffix(path, "/chat/completions"):
		st, ids := m.next()
		chat(w, req.Model, req.Stream, st, ids)
	case strings.HasSuffix(path, "/responses"):
		st, ids := m.next()
		responses(w, req.Model, req.Stream, st, ids)
	case strings.HasSuffix(path, "/messages"):
		st, ids := m.next()
		messages(w, req.Model, req.Stream, st, ids)
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

type sse struct{ w http.ResponseWriter }

func newSSE(w http.ResponseWriter) sse {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	return sse{w}
}

// event writes one server-sent event; name is empty for OpenAI chat chunks.
func (s sse) event(name string, v any) {
	b, _ := json.Marshal(v)
	if name != "" {
		_, _ = fmt.Fprintf(s.w, "event: %s\n", name)
	}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", b)
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

// halves splits s in two on a rune boundary, as real streams split arguments.
func halves(s string) (string, string) {
	r := []rune(s)
	return string(r[:len(r)/2]), string(r[len(r)/2:])
}

func chat(w http.ResponseWriter, model string, stream bool, st Step, ids []string) {
	usage := map[string]int{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}
	finish := "stop"
	if len(st.Calls) > 0 {
		finish = "tool_calls"
	}
	if !stream {
		msg := map[string]any{"role": "assistant", "content": nil}
		if len(st.Calls) == 0 {
			msg["content"] = st.Text
		} else {
			var tcs []map[string]any
			for i, c := range st.Calls {
				tcs = append(tcs, map[string]any{"id": ids[i], "type": "function",
					"function": map[string]string{"name": c.Name, "arguments": c.Arguments}})
			}
			msg["tool_calls"] = tcs
		}
		writeJSON(w, map[string]any{"id": "chatcmpl-scripted", "object": "chat.completion", "created": 1, "model": model,
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	s := newSSE(w)
	chunk := func(delta map[string]any, fin any) {
		s.event("", map[string]any{"id": "chatcmpl-scripted", "object": "chat.completion.chunk", "created": 1, "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": fin}}})
	}
	chunk(map[string]any{"role": "assistant"}, nil)
	for i, c := range st.Calls {
		a, b := halves(c.Arguments)
		chunk(map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": ids[i], "type": "function",
			"function": map[string]string{"name": c.Name, "arguments": a}}}}, nil)
		chunk(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]string{"arguments": b}}}}, nil)
	}
	if len(st.Calls) == 0 {
		a, b := halves(st.Text)
		chunk(map[string]any{"content": a}, nil)
		chunk(map[string]any{"content": b}, nil)
	}
	chunk(map[string]any{}, finish)
	s.event("", map[string]any{"id": "chatcmpl-scripted", "object": "chat.completion.chunk", "created": 1, "model": model,
		"choices": []any{}, "usage": usage})
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func responses(w http.ResponseWriter, model string, stream bool, st Step, ids []string) {
	var out []map[string]any
	for i, c := range st.Calls {
		out = append(out, map[string]any{"type": "function_call", "id": "fc_" + ids[i], "call_id": ids[i],
			"name": c.Name, "arguments": c.Arguments, "status": "completed"})
	}
	if len(st.Calls) == 0 {
		out = append(out, map[string]any{"type": "message", "id": "msg_scripted", "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": st.Text, "annotations": []any{}}}})
	}
	resp := map[string]any{"id": "resp_scripted", "object": "response", "created_at": 1, "status": "completed",
		"model": model, "output": out, "parallel_tool_calls": true, "tool_choice": "auto", "tools": []any{},
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 20, "total_tokens": 120,
			"input_tokens_details": map[string]int{"cached_tokens": 0}, "output_tokens_details": map[string]int{"reasoning_tokens": 0}}}
	if !stream {
		writeJSON(w, resp)
		return
	}
	s := newSSE(w)
	seq := 0
	ev := func(typ string, fields map[string]any) {
		fields["type"], fields["sequence_number"] = typ, seq
		seq++
		s.event(typ, fields)
	}
	started := map[string]any{}
	for k, v := range resp {
		started[k] = v
	}
	started["status"], started["output"] = "in_progress", []any{}
	ev("response.created", map[string]any{"response": started})
	for i, item := range out {
		ev("response.output_item.added", map[string]any{"output_index": i, "item": item})
		ev("response.output_item.done", map[string]any{"output_index": i, "item": item})
	}
	ev("response.completed", map[string]any{"response": resp})
}

func messages(w http.ResponseWriter, model string, stream bool, st Step, ids []string) {
	var content []map[string]any
	for i, c := range st.Calls {
		content = append(content, map[string]any{"type": "tool_use", "id": "toolu_" + ids[i], "name": c.Name,
			"input": json.RawMessage(c.Arguments)})
	}
	stop := "tool_use"
	if len(st.Calls) == 0 {
		stop = "end_turn"
		content = append(content, map[string]any{"type": "text", "text": st.Text})
	}
	usage := map[string]int{"input_tokens": 100, "output_tokens": 20}
	if !stream {
		writeJSON(w, map[string]any{"id": "msg_scripted", "type": "message", "role": "assistant", "model": model,
			"content": content, "stop_reason": stop, "stop_sequence": nil, "usage": usage})
		return
	}
	s := newSSE(w)
	s.event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_scripted",
		"type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil,
		"stop_sequence": nil, "usage": map[string]int{"input_tokens": 100, "output_tokens": 1}}})
	for i, c := range st.Calls {
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": i,
			"content_block": map[string]any{"type": "tool_use", "id": "toolu_" + ids[i], "name": c.Name, "input": map[string]any{}}})
		a, b := halves(c.Arguments)
		for _, part := range []string{a, b} {
			s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": part}})
		}
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
	}
	if len(st.Calls) == 0 {
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": st.Text}})
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	}
	s.event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop,
		"stop_sequence": nil}, "usage": map[string]int{"output_tokens": 20}})
	s.event("message_stop", map[string]any{"type": "message_stop"})
}

// FailFirst wraps a handler so its first n POSTs get the given error status
// (as a rate-limited or overloaded provider would answer) before it serves
// normally. SDKs retry these, so the agent still finishes.
func FailFirst(h http.Handler, n int, status int) (http.Handler, func() int) {
	var mu sync.Mutex
	failed := 0
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fail := failed < n
		if fail {
			failed++
		}
		mu.Unlock()
		if fail {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"scripted failure","type":"rate_limit_error"}}`)
			return
		}
		h.ServeHTTP(w, r)
	}), func() int { mu.Lock(); defer mu.Unlock(); return failed }
}

// Keyed serves one script per conversation, chosen by a request header, for
// fixtures that run many conversations at once (a multi-tenant app). Each
// conversation gets its own call ids, as a real provider's are unique.
type Keyed struct {
	header string
	models map[string]*Model
}

// NewKeyed returns a Keyed that reads the conversation from header.
func NewKeyed(header string, scripts map[string][]Step) *Keyed {
	k := &Keyed{header: header, models: map[string]*Model{}}
	for name, steps := range scripts {
		k.models[name] = &Model{steps: steps, prefix: name + "_"}
	}
	return k
}

// Requests is how many model requests were served, over all conversations.
func (k *Keyed) Requests() int {
	n := 0
	for _, m := range k.models {
		n += m.Requests()
	}
	return n
}

// Conversation returns the model that serves one conversation, or nil.
func (k *Keyed) Conversation(name string) *Model { return k.models[name] }

// ServeHTTP hands the request to its conversation's script. A request
// naming no known conversation is answered 404, so a lost header fails loudly.
func (k *Keyed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m := k.models[r.Header.Get(k.header)]
	if m == nil {
		http.Error(w, "unknown conversation", http.StatusNotFound)
		return
	}
	m.ServeHTTP(w, r)
}
