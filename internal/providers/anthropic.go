// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"encoding/json/jsontext"
	"slices"
)

type anthropicRequest struct {
	identityFields `json:",inline"`

	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string         `json:"role"`
		Content jsontext.Value `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

type anthropicBlock struct {
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	Content   jsontext.Value `json:"content"`
}

type anthropicUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
}

type anthropicMessage struct {
	Model      string           `json:"model"`
	Content    []anthropicBlock `json:"content"`
	StopReason *string          `json:"stop_reason"`
	Usage      *anthropicUsage  `json:"usage"`
}

func (u *anthropicUsage) apply(c *Call) {
	if u == nil {
		return
	}
	if u.InputTokens != nil {
		c.InputTokens = *u.InputTokens
	}
	if u.OutputTokens != nil {
		c.OutputTokens = *u.OutputTokens
	}
	if u.CacheReadInputTokens != nil {
		c.CachedInputTokens = *u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens != nil {
		c.CacheWriteTokens = *u.CacheCreationInputTokens
	}
}

func parseAnthropic(c *Call, req, resp []byte) {
	var rq anthropicRequest
	if unmarshal(req, &rq) {
		c.Model, c.Stream = rq.Model, rq.Stream
		c.Identity = rq.reported(false)
		for _, t := range rq.Tools {
			c.Tools = appendName(c.Tools, t.Name)
		}
		for _, m := range rq.Messages {
			var blocks []anthropicBlock
			if m.Role != "user" || len(m.Content) == 0 || m.Content[0] != '[' || !unmarshal(m.Content, &blocks) {
				continue
			}
			for _, b := range blocks {
				if b.Type == "tool_result" && b.ToolUseID != "" {
					c.ToolResults = append(c.ToolResults, ToolResult{ID: b.ToolUseID, Content: b.Content})
				}
			}
		}
	}
	if isSSE(resp) {
		parseAnthropicStream(c, resp)
		return
	}
	var m anthropicMessage
	if !unmarshal(resp, &m) {
		return
	}
	applyAnthropicMessage(c, &m)
}

func applyAnthropicMessage(c *Call, m *anthropicMessage) {
	if m.Model != "" {
		c.Model = m.Model
	}
	if m.StopReason != nil {
		c.FinishReason = *m.StopReason
	}
	m.Usage.apply(c)
	for _, b := range m.Content {
		if b.Type == "tool_use" || b.Type == "server_tool_use" {
			c.ToolCalls = append(c.ToolCalls, ToolCall{ID: b.ID, Name: b.Name, Arguments: string(b.Input)})
		}
	}
}

// parseAnthropicStream rebuilds tool_use blocks: content_block_start gives
// id and name, input_json_delta events append partial JSON, keyed by index.
func parseAnthropicStream(c *Call, resp []byte) {
	type block struct {
		call    ToolCall
		started bool // input given whole in content_block_start
	}
	blocks := map[int]*block{}
	var order []int
	for _, ev := range readSSE(resp) {
		var e struct {
			Type         string            `json:"type"`
			Index        int               `json:"index"`
			Message      *anthropicMessage `json:"message"`
			ContentBlock *anthropicBlock   `json:"content_block"`
			Delta        *struct {
				Type        string  `json:"type"`
				PartialJSON string  `json:"partial_json"`
				StopReason  *string `json:"stop_reason"`
			} `json:"delta"`
			Usage *anthropicUsage `json:"usage"`
		}
		if !unmarshal(ev.data, &e) {
			continue
		}
		switch e.Type {
		case "message_start":
			if e.Message != nil {
				applyAnthropicMessage(c, e.Message)
			}
		case "content_block_start":
			cb := e.ContentBlock
			if cb == nil || (cb.Type != "tool_use" && cb.Type != "server_tool_use") {
				continue
			}
			b := &block{call: ToolCall{ID: cb.ID, Name: cb.Name}}
			if len(cb.Input) > 0 && string(cb.Input) != "{}" {
				b.call.Arguments, b.started = string(cb.Input), true
			}
			if _, dup := blocks[e.Index]; !dup {
				order = append(order, e.Index)
			}
			blocks[e.Index] = b
		case "content_block_delta":
			if b := blocks[e.Index]; b != nil && e.Delta != nil && e.Delta.Type == "input_json_delta" {
				if b.started {
					b.call.Arguments, b.started = "", false
				}
				b.call.Arguments += e.Delta.PartialJSON
			}
		case "message_delta":
			if e.Delta != nil && e.Delta.StopReason != nil {
				c.FinishReason = *e.Delta.StopReason
			}
			e.Usage.apply(c)
		}
	}
	slices.Sort(order)
	for _, i := range order {
		call := blocks[i].call
		if call.Arguments == "" {
			call.Arguments = "{}"
		}
		c.ToolCalls = append(c.ToolCalls, call)
	}
}
