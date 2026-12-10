// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"encoding/json/jsontext"
	"slices"
)

type openAIChatRequest struct {
	identityFields `json:",inline"`

	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role       string         `json:"role"`
		ToolCallID string         `json:"tool_call_id"`
		Name       string         `json:"name"`
		Content    jsontext.Value `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
	Functions []struct {
		Name string `json:"name"`
	} `json:"functions"`
}

type openAIUsage struct {
	PromptTokens        *int64 `json:"prompt_tokens"`
	CompletionTokens    *int64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens *int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens *int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

type openAIToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openAIChatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Index        int     `json:"index"`
		FinishReason *string `json:"finish_reason"`
		Message      struct {
			ToolCalls    []openAIToolCall `json:"tool_calls"`
			FunctionCall *struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function_call"`
		} `json:"message"`
		Delta struct {
			ToolCalls []openAIToolCall `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
}

func (u *openAIUsage) apply(c *Call) {
	if u == nil {
		return
	}
	if u.PromptTokens != nil {
		c.InputTokens = *u.PromptTokens
	}
	if u.CompletionTokens != nil {
		c.OutputTokens = *u.CompletionTokens
	}
	if d := u.PromptTokensDetails; d != nil && d.CachedTokens != nil {
		c.CachedInputTokens = *d.CachedTokens
	}
	if d := u.CompletionTokensDetails; d != nil && d.ReasoningTokens != nil {
		c.ReasoningTokens = *d.ReasoningTokens
	}
}

func parseOpenAIChat(c *Call, req, resp []byte) {
	var rq openAIChatRequest
	if unmarshal(req, &rq) {
		c.Model, c.Stream = rq.Model, rq.Stream
		c.Identity = rq.reported(true)
		for _, t := range rq.Tools {
			c.Tools = appendName(c.Tools, t.Function.Name)
		}
		for _, f := range rq.Functions {
			c.Tools = appendName(c.Tools, f.Name)
		}
		for _, m := range rq.Messages {
			if m.Role == "tool" && m.ToolCallID != "" {
				c.ToolResults = append(c.ToolResults, ToolResult{ID: m.ToolCallID, Name: m.Name, Content: m.Content})
			}
		}
	}
	if isSSE(resp) {
		parseOpenAIChatStream(c, resp)
		return
	}
	var rs openAIChatResponse
	if !unmarshal(resp, &rs) {
		return
	}
	if rs.Model != "" {
		c.Model = rs.Model
	}
	rs.Usage.apply(c)
	for _, ch := range rs.Choices {
		if ch.FinishReason != nil && c.FinishReason == "" {
			c.FinishReason = *ch.FinishReason
		}
		for _, tc := range ch.Message.ToolCalls {
			c.ToolCalls = append(c.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
		if fc := ch.Message.FunctionCall; fc != nil {
			c.ToolCalls = append(c.ToolCalls, ToolCall{ID: "function_call:" + shortHash(fc.Name, fc.Arguments), Name: fc.Name, Arguments: fc.Arguments})
		}
	}
}

// parseOpenAIChatStream rebuilds tool calls from delta fragments: the first
// fragment of a call carries its id and name, later ones append to
// arguments, all keyed by (choice index, tool call index).
func parseOpenAIChatStream(c *Call, resp []byte) {
	type key struct{ choice, index int }
	calls := map[key]*ToolCall{}
	var order []key
	for _, ev := range readSSE(resp) {
		if string(ev.data) == "[DONE]" {
			continue
		}
		var ch openAIChatResponse
		if !unmarshal(ev.data, &ch) {
			continue
		}
		if ch.Model != "" {
			c.Model = ch.Model
		}
		ch.Usage.apply(c)
		for _, choice := range ch.Choices {
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				c.FinishReason = *choice.FinishReason
			}
			for _, d := range choice.Delta.ToolCalls {
				k := key{choice.Index, d.Index}
				tc, ok := calls[k]
				if !ok {
					tc = &ToolCall{}
					calls[k] = tc
					order = append(order, k)
				}
				if d.ID != "" {
					tc.ID = d.ID
				}
				tc.Name += d.Function.Name
				tc.Arguments += d.Function.Arguments
			}
		}
	}
	slices.SortStableFunc(order, func(a, b key) int {
		if a.choice != b.choice {
			return a.choice - b.choice
		}
		return a.index - b.index
	})
	for _, k := range order {
		c.ToolCalls = append(c.ToolCalls, *calls[k])
	}
}

type openAIResponsesRequest struct {
	identityFields `json:",inline"`

	Model  string         `json:"model"`
	Stream bool           `json:"stream"`
	Input  jsontext.Value `json:"input"`
	Tools  []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"tools"`
}

type openAIResponsesItem struct {
	Type      string         `json:"type"`
	CallID    string         `json:"call_id"`
	Name      string         `json:"name"`
	Arguments string         `json:"arguments"`
	Output    jsontext.Value `json:"output"`
}

type openAIResponse struct {
	Model             string                `json:"model"`
	Status            string                `json:"status"`
	Output            []openAIResponsesItem `json:"output"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Usage *struct {
		InputTokens        *int64 `json:"input_tokens"`
		OutputTokens       *int64 `json:"output_tokens"`
		InputTokensDetails *struct {
			CachedTokens *int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		OutputTokensDetails *struct {
			ReasoningTokens *int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
}

func parseOpenAIResponses(c *Call, req, resp []byte) {
	var rq openAIResponsesRequest
	if unmarshal(req, &rq) {
		c.Model, c.Stream = rq.Model, rq.Stream
		c.Identity = rq.reported(true)
		for _, t := range rq.Tools {
			name := t.Name
			if name == "" {
				name = t.Type // built-in tools: web_search, file_search...
			}
			c.Tools = appendName(c.Tools, name)
		}
		var items []openAIResponsesItem
		if len(rq.Input) > 0 && rq.Input[0] == '[' && unmarshal(rq.Input, &items) {
			for _, it := range items {
				if it.Type == "function_call_output" && it.CallID != "" {
					c.ToolResults = append(c.ToolResults, ToolResult{ID: it.CallID, Content: it.Output})
				}
			}
		}
	}
	if !isSSE(resp) {
		var r openAIResponse
		if unmarshal(resp, &r) {
			applyOpenAIResponse(c, &r)
		}
		return
	}
	// Streams end with response.completed (or .incomplete / .failed), whose
	// data holds the whole response object.
	for _, ev := range readSSE(resp) {
		var e struct {
			Type     string          `json:"type"`
			Response *openAIResponse `json:"response"`
		}
		if !unmarshal(ev.data, &e) || e.Response == nil {
			continue
		}
		switch e.Type {
		case "response.completed", "response.incomplete", "response.failed":
			c.ToolCalls = nil
			applyOpenAIResponse(c, e.Response)
		case "response.created":
			if e.Response.Model != "" {
				c.Model = e.Response.Model
			}
		}
	}
}

func applyOpenAIResponse(c *Call, r *openAIResponse) {
	if r.Model != "" {
		c.Model = r.Model
	}
	c.FinishReason = r.Status
	if r.IncompleteDetails != nil && r.IncompleteDetails.Reason != "" {
		c.FinishReason = r.Status + ":" + r.IncompleteDetails.Reason
	}
	if r.Usage != nil {
		if r.Usage.InputTokens != nil {
			c.InputTokens = *r.Usage.InputTokens
		}
		if r.Usage.OutputTokens != nil {
			c.OutputTokens = *r.Usage.OutputTokens
		}
		if d := r.Usage.InputTokensDetails; d != nil && d.CachedTokens != nil {
			c.CachedInputTokens = *d.CachedTokens
		}
		if d := r.Usage.OutputTokensDetails; d != nil && d.ReasoningTokens != nil {
			c.ReasoningTokens = *d.ReasoningTokens
		}
	}
	for _, it := range r.Output {
		if it.Type == "function_call" {
			c.ToolCalls = append(c.ToolCalls, ToolCall{ID: it.CallID, Name: it.Name, Arguments: it.Arguments})
		}
	}
}
