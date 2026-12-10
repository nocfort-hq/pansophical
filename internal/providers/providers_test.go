// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"reflect"
	"strings"
	"testing"
)

func sse(events ...string) string {
	return strings.Join(events, "\n\n") + "\n\n"
}

func TestParse(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		path     string
		req      string
		resp     string
		want     Call
	}{
		{
			name:     "openai_chat_non_stream_with_tool_call",
			provider: "openai",
			path:     "/chat/completions",
			req: `{"model":"gpt-x","messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"call_0","content":"42"}],
				"tools":[{"type":"function","function":{"name":"get_weather"}},{"type":"function","function":{"name":"search"}}]}`,
			resp: `{"model":"gpt-x-2026","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant",
				"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}}],
				"usage":{"prompt_tokens":12,"completion_tokens":7}}`,
			want: Call{
				API: APIOpenAIChat, Model: "gpt-x-2026", InputTokens: 12, OutputTokens: 7,
				Tools: []string{"get_weather", "search"}, FinishReason: "tool_calls",
				ToolCalls:   []ToolCall{{ID: "call_1", Name: "get_weather", Arguments: `{"city":"Paris"}`}},
				ToolResults: []ToolResult{{ID: "call_0", Content: []byte(`"42"`)}},
			},
		},
		{
			name:     "openai_chat_stream_tool_call_split_over_chunks",
			provider: "openai",
			path:     "/v1/chat/completions?api-version=1",
			req:      `{"model":"gpt-x","stream":true,"messages":[]}`,
			resp: sse(
				`data: {"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"get_","arguments":""}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"{\"ci"}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","function":{"name":"search","arguments":"{}"}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ty\":\"Oslo\"}"}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":9}}`,
				`data: [DONE]`,
			),
			want: Call{
				API: APIOpenAIChat, Model: "gpt-x", Stream: true, InputTokens: 5, OutputTokens: 9, FinishReason: "tool_calls",
				ToolCalls: []ToolCall{
					{ID: "call_a", Name: "get_weather", Arguments: `{"city":"Oslo"}`},
					{ID: "call_b", Name: "search", Arguments: `{}`},
				},
			},
		},
		{
			name:     "openai_responses_non_stream",
			provider: "openai",
			path:     "/responses",
			req: `{"model":"gpt-r","input":[{"role":"user","content":"x"},{"type":"function_call_output","call_id":"fc_0","output":"done"}],
				"tools":[{"type":"function","name":"lookup"},{"type":"web_search"}]}`,
			resp: `{"model":"gpt-r","status":"completed","output":[{"type":"message","content":[]},
				{"type":"function_call","call_id":"fc_1","name":"lookup","arguments":"{\"q\":1}"}],
				"usage":{"input_tokens":3,"output_tokens":4}}`,
			want: Call{
				API: APIOpenAIResponses, Model: "gpt-r", InputTokens: 3, OutputTokens: 4,
				Tools: []string{"lookup", "web_search"}, FinishReason: "completed",
				ToolCalls:   []ToolCall{{ID: "fc_1", Name: "lookup", Arguments: `{"q":1}`}},
				ToolResults: []ToolResult{{ID: "fc_0", Content: []byte(`"done"`)}},
			},
		},
		{
			name:     "openai_responses_stream",
			provider: "openai",
			path:     "/responses",
			req:      `{"model":"gpt-r","stream":true,"input":"hello"}`,
			resp: sse(
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-r\",\"status\":\"in_progress\",\"output\":[]}}",
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}",
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-r\",\"status\":\"completed\","+
					"\"output\":[{\"type\":\"function_call\",\"call_id\":\"fc_9\",\"name\":\"run\",\"arguments\":\"{}\"}],\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}}",
			),
			want: Call{
				API: APIOpenAIResponses, Model: "gpt-r", Stream: true, InputTokens: 1, OutputTokens: 2, FinishReason: "completed",
				ToolCalls: []ToolCall{{ID: "fc_9", Name: "run", Arguments: `{}`}},
			},
		},
		{
			name:     "anthropic_non_stream",
			provider: "anthropic",
			path:     "/v1/messages",
			req: `{"model":"claude-x","max_tokens":10,"tools":[{"name":"get_weather","input_schema":{}}],
				"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"tu_0","name":"get_weather","input":{}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_0","content":[{"type":"text","text":"sunny"}]}]}]}`,
			resp: `{"model":"claude-x","content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"tu_1","name":"get_weather","input":{"city":"Rome"}}],
				"stop_reason":"tool_use","usage":{"input_tokens":20,"output_tokens":6}}`,
			want: Call{
				API: APIAnthropicMessages, Model: "claude-x", InputTokens: 20, OutputTokens: 6,
				Tools: []string{"get_weather"}, FinishReason: "tool_use",
				ToolCalls:   []ToolCall{{ID: "tu_1", Name: "get_weather", Arguments: `{"city":"Rome"}`}},
				ToolResults: []ToolResult{{ID: "tu_0", Content: []byte(`[{"type":"text","text":"sunny"}]`)}},
			},
		},
		{
			name:     "anthropic_stream_tool_use_split_over_deltas",
			provider: "anthropic",
			path:     "/v1/messages",
			req:      `{"model":"claude-x","stream":true,"messages":[]}`,
			resp: sse(
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-x\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Let me\"}}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_5\",\"name\":\"search\",\"input\":{}}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":\"}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"go\\\"}\"}}",
				"event: ping\ndata: {\"type\":\"ping\"}",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":15}}",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}",
			),
			want: Call{
				API: APIAnthropicMessages, Model: "claude-x", Stream: true, InputTokens: 11, OutputTokens: 15, FinishReason: "tool_use",
				ToolCalls: []ToolCall{{ID: "tu_5", Name: "search", Arguments: `{"q":"go"}`}},
			},
		},
		{
			name:     "ollama_chat_stream_default",
			provider: "ollama",
			path:     "/api/chat",
			req:      `{"model":"llama3","messages":[{"role":"user","content":"x"}],"tools":[{"type":"function","function":{"name":"add"}}]}`,
			resp: `{"model":"llama3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"add","arguments":{"a":1,"b":2}}}]},"done":false}
{"model":"llama3","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":8,"eval_count":3}
`,
			want: Call{
				API: APIOllamaChat, Model: "llama3", Stream: true, InputTokens: 8, OutputTokens: 3,
				Tools: []string{"add"}, FinishReason: "stop",
				ToolCalls: []ToolCall{{ID: "ollama:" + shortHash("0", "add", `{"a":1,"b":2}`), Name: "add", Arguments: `{"a":1,"b":2}`}},
			},
		},
		{
			name:     "ollama_generate_non_stream",
			provider: "ollama",
			path:     "/api/generate",
			req:      `{"model":"qwen","prompt":"hi","stream":false}`,
			resp:     `{"model":"qwen","response":"hello","done":true,"done_reason":"length","prompt_eval_count":2,"eval_count":5}`,
			want:     Call{API: APIOllamaGenerate, Model: "qwen", InputTokens: 2, OutputTokens: 5, FinishReason: "length"},
		},
		{
			name:     "unknown_path_keeps_model",
			provider: "openai",
			path:     "/embeddings",
			req:      `{"model":"embed-1","input":"x"}`,
			resp:     `{"data":[]}`,
			want:     Call{API: APIUnknown, Model: "embed-1", InputTokens: -1, OutputTokens: -1},
		},
		{
			name:     "garbage_is_tolerated",
			provider: "anthropic",
			path:     "/v1/messages",
			req:      `{not json`,
			resp:     "data: {broken\n\n",
			want:     Call{API: APIAnthropicMessages, InputTokens: -1, OutputTokens: -1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.provider, tc.path, []byte(tc.req), []byte(tc.resp))
			// These cases do not carry cached or reasoning counts; the
			// extra-token cases are in TestTokenDetails.
			tc.want.CachedInputTokens, tc.want.CacheWriteTokens, tc.want.ReasoningTokens = -1, -1, -1
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Parse() =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestOllamaToolResultIDsAreStableAcrossRequests(t *testing.T) {
	first := `{"model":"m","messages":[{"role":"user","content":"a"},{"role":"tool","tool_name":"add","content":"3"}]}`
	second := `{"model":"m","messages":[{"role":"user","content":"a"},{"role":"tool","tool_name":"add","content":"3"},{"role":"user","content":"b"}]}`
	a := Parse("ollama", "/api/chat", []byte(first), nil)
	b := Parse("ollama", "/api/chat", []byte(second), nil)
	if len(a.ToolResults) != 1 || len(b.ToolResults) != 1 || a.ToolResults[0].ID != b.ToolResults[0].ID {
		t.Fatalf("tool result IDs differ: %+v vs %+v", a.ToolResults, b.ToolResults)
	}
	if a.ToolResults[0].Name != "add" {
		t.Errorf("name = %q", a.ToolResults[0].Name)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("openai", "/chat/completions", []byte(`{"model":"m","stream":true}`), []byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0}]}}]}\n\n"))
	f.Add("anthropic", "/v1/messages", []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"x"}]}]}`),
		[]byte("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\"}}\n\n"))
	f.Add("openai", "/responses", []byte(`{"input":[{"type":"function_call_output","call_id":"c"}]}`), []byte(`{"output":[{"type":"function_call"}]}`))
	f.Add("ollama", "/api/chat", []byte(`{"messages":[{"role":"tool"}]}`), []byte("{\"done\":true}\n"))
	f.Fuzz(func(t *testing.T, provider, path string, req, resp []byte) {
		c := Parse(provider, path, req, resp)
		if c.API == "" {
			t.Fatal("empty API")
		}
	})
}

func TestIdentityFields(t *testing.T) {
	cases := []struct {
		provider, path, req, want string
	}{
		{"anthropic", "/v1/messages", `{"model":"c","metadata":{"user_id":"cust-1"},"user":"ignored"}`, "metadata.user_id=cust-1"},
		{"openai", "/responses", `{"model":"g","safety_identifier":"s1","metadata":{"user_id":"m1"}}`, "openai.safety_identifier=s1,metadata.user_id=m1"},
		{"openai", "/chat/completions", `{"model":"g","user":"","metadata":"bad"}`, ""},
		{"ollama", "/api/chat", `{"model":"l","user":"x"}`, ""},
	}
	for _, c := range cases {
		var got []string
		for _, r := range Parse(c.provider, c.path, []byte(c.req), nil).Identity {
			got = append(got, r.Source+"="+r.ID)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%s %s: got %v, want %s", c.provider, c.path, got, c.want)
		}
	}
}

// TestTokenDetails covers decision note 0020: cached, cache-write and
// reasoning tokens are read into their own fields, and anything the reply does
// not carry stays -1 (not reported), never 0.
func TestTokenDetails(t *testing.T) {
	type counts struct{ in, out, cached, write, reasoning int64 }
	tests := []struct {
		name, provider, path, resp string
		want                       counts
	}{
		{"openai chat", "openai", "/chat/completions",
			`{"model":"m","choices":[],"usage":{"prompt_tokens":2006,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":1920},"completion_tokens_details":{"reasoning_tokens":192}}}`,
			counts{2006, 300, 1920, -1, 192}},
		{"openai chat, details say zero", "openai", "/chat/completions",
			`{"model":"m","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`,
			counts{10, 5, 0, -1, 0}},
		{"openai chat, no usage", "openai", "/chat/completions",
			`{"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"content":"hi"}}]}`,
			counts{-1, -1, -1, -1, -1}},
		{"openai chat, usage null", "openai", "/chat/completions",
			`{"model":"m","choices":[],"usage":null}`,
			counts{-1, -1, -1, -1, -1}},
		{"openai chat stream without include_usage", "openai", "/chat/completions",
			sse(`data: {"model":"m","choices":[{"index":0,"delta":{"content":"hi"}}]}`, `data: {"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, "data: [DONE]"),
			counts{-1, -1, -1, -1, -1}},
		{"openai chat stream with usage", "openai", "/chat/completions",
			sse(`data: {"model":"m","choices":[{"index":0,"delta":{"content":"hi"}}],"usage":null}`,
				`data: {"model":"m","choices":[],"usage":{"prompt_tokens":50,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":32},"completion_tokens_details":{"reasoning_tokens":2}}}`, "data: [DONE]"),
			counts{50, 4, 32, -1, 2}},
		{"openai responses", "openai", "/responses",
			`{"model":"m","status":"completed","output":[],"usage":{"input_tokens":100,"output_tokens":40,"input_tokens_details":{"cached_tokens":64},"output_tokens_details":{"reasoning_tokens":16}}}`,
			counts{100, 40, 64, -1, 16}},
		{"anthropic", "anthropic", "/v1/messages",
			`{"model":"c","content":[],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":6,"cache_read_input_tokens":900,"cache_creation_input_tokens":1500}}`,
			counts{20, 6, 900, 1500, -1}},
		{"anthropic stream", "anthropic", "/v1/messages",
			sse(`data: {"type":"message_start","message":{"model":"c","content":[],"usage":{"input_tokens":11,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":0}}}`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":15}}`),
			counts{11, 15, 7, 0, -1}},
		{"anthropic without cache fields", "anthropic", "/v1/messages",
			`{"model":"c","content":[],"usage":{"input_tokens":3,"output_tokens":4}}`,
			counts{3, 4, -1, -1, -1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := Parse(tc.provider, tc.path, []byte(`{"model":"m"}`), []byte(tc.resp))
			got := counts{c.InputTokens, c.OutputTokens, c.CachedInputTokens, c.CacheWriteTokens, c.ReasoningTokens}
			if got != tc.want {
				t.Errorf("tokens (in, out, cached, cache write, reasoning) = %+v, want %+v", got, tc.want)
			}
		})
	}
}
