// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	"strconv"
)

type ollamaRequest struct {
	Model    string `json:"model"`
	Stream   *bool  `json:"stream"`
	Messages []struct {
		Role       string         `json:"role"`
		Content    jsontext.Value `json:"content"`
		ToolName   string         `json:"tool_name"`
		ToolCallID string         `json:"tool_call_id"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

type ollamaResponse struct {
	Model   string `json:"model"`
	Message struct {
		ToolCalls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string         `json:"name"`
				Arguments jsontext.Value `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason"`
	PromptEvalCount *int64 `json:"prompt_eval_count"`
	EvalCount       *int64 `json:"eval_count"`
}

// parseOllama reads /api/chat and /api/generate. Ollama streams by default
// (one JSON object per line) and its tool calls carry no ID, so one is made
// from the call's position, name and arguments.
func parseOllama(c *Call, req, resp []byte, chat bool) {
	var rq ollamaRequest
	c.Stream = true
	if unmarshal(req, &rq) {
		c.Model = rq.Model
		if rq.Stream != nil {
			c.Stream = *rq.Stream
		}
		for _, t := range rq.Tools {
			c.Tools = appendName(c.Tools, t.Function.Name)
		}
		if chat {
			for i, m := range rq.Messages {
				if m.Role != "tool" {
					continue
				}
				id := m.ToolCallID
				if id == "" {
					id = "ollama:" + shortHash(strconv.Itoa(i), m.ToolName, string(m.Content))
				}
				c.ToolResults = append(c.ToolResults, ToolResult{ID: id, Name: m.ToolName, Content: m.Content})
			}
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(resp))
	sc.Buffer(make([]byte, 64*1024), len(resp)+1)
	n := 0
	for sc.Scan() {
		var r ollamaResponse
		if !unmarshal(bytes.TrimSpace(sc.Bytes()), &r) {
			continue
		}
		if r.Model != "" {
			c.Model = r.Model
		}
		for _, tc := range r.Message.ToolCalls {
			args := string(tc.Function.Arguments)
			id := tc.ID
			if id == "" {
				id = "ollama:" + shortHash(strconv.Itoa(n), tc.Function.Name, args)
			}
			n++
			c.ToolCalls = append(c.ToolCalls, ToolCall{ID: id, Name: tc.Function.Name, Arguments: args})
		}
		if r.Done {
			c.FinishReason = r.DoneReason
			if c.FinishReason == "" {
				c.FinishReason = "stop"
			}
			if r.PromptEvalCount != nil {
				c.InputTokens = *r.PromptEvalCount
			}
			if r.EvalCount != nil {
				c.OutputTokens = *r.EvalCount
			}
		}
	}
}
