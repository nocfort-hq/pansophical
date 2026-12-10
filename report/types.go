// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package report

// What the page knows about each record type. Everything specific to
// Pansophical's event types is in this file, so another event set can be
// added beside it.

// Row kinds, used for filtering and colours.
const (
	kindModel   = "model"
	kindTool    = "tool"
	kindMCP     = "mcp"
	kindSpan    = "span"
	kindProcess = "process"
	kindGap     = "gap"
	kindChain   = "chain"
	kindOther   = "other"
)

// Sources: where an event was observed.
const (
	srcProxy  = "proxy"
	srcTrace  = "trace"
	srcMCP    = "MCP proxy"
	srcRecord = "recorder"
)

type typeSpec struct {
	kind, label, source string
	// keep lists body fields that a redacted or summary page shows. Every
	// other field is a payload: masked on a redacted page, left out of a
	// summary.
	keep []string
	// hashes lists kept fields that are hashes of content: a summary leaves
	// them out (a short value could be guessed from its hash).
	hashes []string
}

var spanCommon = []string{"source", "reported", "span_name", "span_kind", "status", "start", "duration_ms", "service_name", "scope", "schema_url", "error"}

var specs = map[string]typeSpec{
	"pansophical.model_call": {kind: kindModel, label: "Model call", source: srcProxy, keep: []string{
		"provider", "api", "model", "stream", "method", "path", "upstream", "status", "latency_ms", "first_byte_ms",
		"input_tokens", "output_tokens", "cached_input_tokens", "cache_write_tokens", "reasoning_tokens", "tools", "tool_calls", "finish_reason", "request_truncated", "response_truncated", "traceparent"}},
	"pansophical.tool_requested": {kind: kindTool, label: "Tool requested", source: srcProxy, keep: []string{"tool_call_id", "tool_name", "model_call_id"}},
	"pansophical.tool_result":    {kind: kindTool, label: "Tool result", source: srcProxy, keep: []string{"tool_call_id", "tool_name", "content_hash", "size", "model_call_id"}, hashes: []string{"content_hash"}},
	"pansophical.mcp_initialize": {kind: kindMCP, label: "MCP initialize", source: srcMCP, keep: []string{
		"method", "direction", "id", "outcome", "latency_ms", "error_code", "client_name", "client_version", "server_name", "server_version", "protocol_version", "server_capabilities"}},
	"pansophical.mcp_tool_list": {kind: kindMCP, label: "MCP tool list", source: srcMCP, keep: []string{
		"method", "direction", "id", "outcome", "latency_ms", "error_code", "tools", "tool_hashes", "list_hash", "count", "changed", "previous_list_hash"}},
	"pansophical.mcp_tool_call": {kind: kindMCP, label: "MCP tool call", source: srcMCP, keep: []string{
		"method", "direction", "id", "outcome", "latency_ms", "error_code", "tool_name", "is_error", "result_hash", "result_size"}, hashes: []string{"result_hash"}},
	"pansophical.mcp_request":      {kind: kindMCP, label: "MCP request", source: srcMCP, keep: []string{"method", "direction", "id", "outcome", "latency_ms", "error_code"}},
	"pansophical.mcp_notification": {kind: kindMCP, label: "MCP notification", source: srcMCP, keep: []string{"method", "direction", "truncated"}},
	"pansophical.span_model_call":  {kind: kindSpan, label: "Model call (trace)", source: srcTrace, keep: append([]string{"provider", "operation", "request_model", "response_model", "input_tokens", "output_tokens", "cached_input_tokens", "cache_write_tokens", "reasoning_tokens", "finish_reasons", "response_id"}, spanCommon...)},
	"pansophical.span_tool_call":   {kind: kindSpan, label: "Tool call (trace)", source: srcTrace, keep: append([]string{"tool_name", "tool_call_id", "tool_type"}, spanCommon...)},
	"pansophical.span_agent":       {kind: kindSpan, label: "Agent step (trace)", source: srcTrace, keep: append([]string{"agent_name", "agent_id", "operation"}, spanCommon...)},
	"pansophical.span_retrieval":   {kind: kindSpan, label: "Retrieval (trace)", source: srcTrace, keep: append([]string{"data_source"}, spanCommon...)},
	"pansophical.process_start":    {kind: kindProcess, label: "Agent started", source: srcRecord, keep: []string{"command", "encryption", "pid", "os", "otlp", "forwarder_pid", "proxy", "upstreams"}},
	"pansophical.process_exit":     {kind: kindProcess, label: "Agent exited", source: srcRecord, keep: []string{"exit_code", "duration_ms"}},
	"pansophical.refused":          {kind: kindProcess, label: "Call refused (--require-record)", source: srcRecord, keep: []string{"time", "provider", "method", "host", "path", "reason"}},
	"pansophical.recovered":        {kind: kindProcess, label: "Recording recovered", source: srcRecord, keep: []string{"last_seq", "torn_bytes", "found", "sealer_version"}},
	"adr.gap":                      {kind: kindGap, label: "Gap in the recording", source: srcRecord, keep: []string{"start", "end", "dropped", "reason"}},
	"adr.chain.start":              {kind: kindChain, label: "Recording started", source: srcRecord, keep: []string{"keys"}},
	"adr.chain.part":               {kind: kindChain, label: "New part", source: srcRecord, keep: []string{"part", "keys"}},
	"adr.chain.end":                {kind: kindChain, label: "Recording ended", source: srcRecord, keep: []string{"records", "reason"}},
}

func specFor(typ string) typeSpec {
	if s, ok := specs[typ]; ok {
		return s
	}
	return typeSpec{kind: kindOther, label: typ, source: srcRecord}
}

// Kept fields that are reshaped on redacted and summary pages.
var reshape = map[string]func(any) any{
	"upstream": func(v any) any { s, _ := v.(string); return hostOnly(s) },
	"path":     func(v any) any { s, _ := v.(string); return pathOnly(s) },
	"command":  programOnly,
	"upstreams": func(v any) any {
		m, _ := v.(map[string]any)
		out := map[string]any{}
		for k, u := range m {
			s, _ := u.(string)
			out[k] = hostOnly(s)
		}
		return out
	},
}

// programOnly keeps the program name of a command and hides its arguments.
func programOnly(v any) any {
	args, _ := v.([]any)
	if len(args) == 0 {
		return "masked"
	}
	prog, _ := args[0].(string)
	if i := lastSlash(prog); i >= 0 {
		prog = prog[i+1:]
	}
	if len(args) == 1 {
		return prog
	}
	return prog + " (arguments hidden)"
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' || s[i] == '\\' {
			return i
		}
	}
	return -1
}
