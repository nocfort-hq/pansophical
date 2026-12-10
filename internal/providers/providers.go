// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package providers reads model API traffic after the fact: model, token
// counts, tools offered, tool calls the model asked for (rebuilt from
// streamed fragments) and tool results the agent sent back. Parsing is
// best effort and never fails: anything it cannot read is left empty, and
// an unknown API is reported as "unknown".
package providers

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"strings"
)

// API names.
const (
	APIOpenAIChat        = "openai.chat_completions"
	APIOpenAIResponses   = "openai.responses"
	APIAnthropicMessages = "anthropic.messages"
	APIOllamaChat        = "ollama.chat"
	APIOllamaGenerate    = "ollama.generate"
	APIUnknown           = "unknown"
)

// Call is what could be read from one exchange.
type Call struct {
	API    string
	Model  string
	Stream bool
	// Token counts exactly as the provider reported them, or -1 when the
	// reply did not carry them (never 0 and never an estimate; decision note
	// 0020). The providers disagree on whether the input count includes the
	// cached part, so the fields are kept apart and never added together.
	InputTokens       int64
	OutputTokens      int64
	CachedInputTokens int64 // input read from the provider's cache
	CacheWriteTokens  int64 // input written to the provider's cache (Anthropic)
	ReasoningTokens   int64 // output spent on reasoning (OpenAI)
	Tools             []string
	FinishReason      string
	ToolCalls         []ToolCall
	ToolResults       []ToolResult
	Identity          []Reported // identities the app sent in the body, in priority order
}

// ToolCall is a tool the model asked the agent to run.
type ToolCall struct {
	ID        string // provider's call ID; synthesised for Ollama, which has none
	Name      string
	Arguments string // raw JSON text as sent by the model
}

// ToolResult is a tool's output that the agent sent back to the model.
type ToolResult struct {
	ID      string // the tool call ID it answers
	Name    string // tool name, when the format carries it
	Content []byte // raw JSON value of the content
}

// Parse reads one exchange. provider is "openai", "anthropic" or "ollama";
// path is the upstream path (query allowed). Bodies must already be
// decompressed.
func Parse(provider, path string, req, resp []byte) Call {
	p, _, _ := strings.Cut(path, "?")
	p = strings.TrimRight(p, "/")
	c := Call{API: APIUnknown, InputTokens: -1, OutputTokens: -1, CachedInputTokens: -1, CacheWriteTokens: -1, ReasoningTokens: -1}
	switch {
	case provider == "openai" && strings.HasSuffix(p, "/chat/completions"):
		c.API = APIOpenAIChat
		parseOpenAIChat(&c, req, resp)
	case provider == "openai" && strings.HasSuffix(p, "/responses"):
		c.API = APIOpenAIResponses
		parseOpenAIResponses(&c, req, resp)
	case provider == "anthropic" && strings.HasSuffix(p, "/messages"):
		c.API = APIAnthropicMessages
		parseAnthropic(&c, req, resp)
	case provider == "ollama" && strings.HasSuffix(p, "/api/chat"):
		c.API = APIOllamaChat
		parseOllama(&c, req, resp, true)
	case provider == "ollama" && strings.HasSuffix(p, "/api/generate"):
		c.API = APIOllamaGenerate
		parseOllama(&c, req, resp, false)
	default:
		// Still pick up the model name when the body has one.
		var m struct {
			Model string `json:"model"`
		}
		if unmarshal(req, &m) {
			c.Model = m.Model
		}
	}
	return c
}

func unmarshal(b []byte, v any) bool {
	return len(b) > 0 && json.Unmarshal(b, v) == nil
}

// sseEvent is one server-sent event.
type sseEvent struct {
	name string
	data []byte
}

// readSSE splits a text/event-stream body into events. It tolerates a
// truncated last event.
func readSSE(b []byte) []sseEvent {
	var out []sseEvent
	var cur sseEvent
	var data [][]byte
	flush := func() {
		if len(data) > 0 {
			cur.data = bytes.Join(data, []byte("\n"))
			out = append(out, cur)
		}
		cur, data = sseEvent{}, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), len(b)+1)
	for sc.Scan() {
		line := bytes.TrimSuffix(sc.Bytes(), []byte("\r"))
		switch {
		case len(line) == 0:
			flush()
		case line[0] == ':':
			// comment
		default:
			field, value, _ := bytes.Cut(line, []byte(":"))
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(field) {
			case "event":
				cur.name = string(value)
			case "data":
				data = append(data, append([]byte(nil), value...))
			}
		}
	}
	flush()
	return out
}

// isSSE reports whether a body looks like an event stream.
func isSSE(b []byte) bool {
	t := bytes.TrimLeft(b, " \t\r\n")
	return bytes.HasPrefix(t, []byte("data:")) || bytes.HasPrefix(t, []byte("event:")) || bytes.HasPrefix(t, []byte(":"))
}

func shortHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func appendName(names []string, n string) []string {
	if n == "" {
		return names
	}
	for _, x := range names {
		if x == n {
			return names
		}
	}
	return append(names, n)
}
