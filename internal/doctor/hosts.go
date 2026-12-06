// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package doctor works out whether an app can be recorded as it is, and
// what one change makes it so (decision note 0011).
package doctor

import (
	"net"
	"strings"
)

// Kind says how Pansophical can reach a provider's calls in v0.1.
type Kind int

// The kinds of provider, by how their calls can be recorded.
const (
	// KindNative: a provider the model proxy speaks (OpenAI, Anthropic):
	// the client must read the base URL, or its base URL setting must
	// point at Pansophical.
	KindNative Kind = iota + 1
	// KindCompatible: an OpenAI-compatible provider: set OPENAI_BASE_URL
	// to its address before record, and point the client at Pansophical.
	KindCompatible
	// KindEndpoint: the OpenAI wire format behind the customer's own
	// address (Azure OpenAI). The client ignores OPENAI_BASE_URL, so its
	// endpoint setting must be pointed at Pansophical by hand.
	KindEndpoint
	// KindUnreachable: signed or provider-specific requests the v0.1
	// proxy cannot record (Bedrock, Vertex AI, Gemini API);
	// only the app's traces can show them.
	KindUnreachable
)

// Provider is a model provider recognised by its host.
type Provider struct {
	Name string
	Kind Kind
	// BaseURL is the address to give OPENAI_BASE_URL for a compatible
	// provider.
	BaseURL string
}

// A host matches an exact name; a pattern starting with "." or "-" matches
// any longer name ending so (regional names such as
// us-central1-aiplatform.googleapis.com); a "*" stands for one label.
var providers = []struct {
	pattern string
	p       Provider
}{
	{"api.openai.com", Provider{Name: "OpenAI", Kind: KindNative}},
	{"api.anthropic.com", Provider{Name: "Anthropic", Kind: KindNative}},
	{"api.deepseek.com", Provider{Name: "DeepSeek", Kind: KindCompatible, BaseURL: "https://api.deepseek.com/v1"}},
	{"api.groq.com", Provider{Name: "Groq", Kind: KindCompatible, BaseURL: "https://api.groq.com/openai/v1"}},
	{"api.mistral.ai", Provider{Name: "Mistral", Kind: KindCompatible, BaseURL: "https://api.mistral.ai/v1"}},
	{"api.together.xyz", Provider{Name: "Together AI", Kind: KindCompatible, BaseURL: "https://api.together.xyz/v1"}},
	{"openrouter.ai", Provider{Name: "OpenRouter", Kind: KindCompatible, BaseURL: "https://openrouter.ai/api/v1"}},
	{"api.fireworks.ai", Provider{Name: "Fireworks AI", Kind: KindCompatible, BaseURL: "https://api.fireworks.ai/inference/v1"}},
	{".openai.azure.com", Provider{Name: "Azure OpenAI", Kind: KindEndpoint}},
	{"bedrock-runtime.*.amazonaws.com", Provider{Name: "Amazon Bedrock", Kind: KindUnreachable}},
	{"-aiplatform.googleapis.com", Provider{Name: "Vertex AI", Kind: KindUnreachable}},
	{"aiplatform.googleapis.com", Provider{Name: "Vertex AI", Kind: KindUnreachable}},
	{"generativelanguage.googleapis.com", Provider{Name: "Gemini API", Kind: KindUnreachable}},
}

// Classify names the model provider at host (a host or host:port), if it
// is one doctor knows.
func Classify(host string) (Provider, bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, e := range providers {
		if matchHost(e.pattern, host) {
			return e.p, true
		}
	}
	return Provider{}, false
}

func matchHost(pattern, host string) bool {
	if pattern[0] == '.' || pattern[0] == '-' {
		rest, ok := strings.CutSuffix(host, pattern)
		return ok && rest != "" && !strings.Contains(rest, ".")
	}
	pl, hl := strings.Split(pattern, "."), strings.Split(host, ".")
	if len(pl) != len(hl) {
		return false
	}
	for i := range pl {
		if pl[i] != "*" && pl[i] != hl[i] {
			return false
		}
		if pl[i] == "*" && hl[i] == "" {
			return false
		}
	}
	return true
}
