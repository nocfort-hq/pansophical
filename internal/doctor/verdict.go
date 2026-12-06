// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"slices"
	"strings"
)

// Observation is what doctor saw while the app ran.
type Observation struct {
	// Proxied counts model calls that came through Pansophical, by route
	// ("openai", "anthropic", "ollama").
	Proxied map[string]int
	// Direct counts the app's connections that skipped Pansophical, by
	// host, as the tunnel saw them. Nil when the tunnel was off.
	Direct map[string]int
	// ModelSpans are GenAI model-call spans; GenAISpans all GenAI spans
	// (model, tool, agent, retrieval); Spans every span received.
	ModelSpans, GenAISpans, Spans int
	// Languages are the telemetry.sdk.language values of the spans.
	Languages []string
}

// Status names a verdict (decision note 0011, section 5).
type Status string

// The verdicts.
const (
	StatusReady      Status = "ready"        // case 1: recorded as it is
	StatusPartial    Status = "partial"      // some calls skip Pansophical
	StatusSkips      Status = "skips"        // no calls through Pansophical, some skip it
	StatusTraces     Status = "traces_only"  // recorded from GenAI spans
	StatusNoGenAI    Status = "no_genai"     // spans arrive, none is GenAI work
	StatusNothing    Status = "nothing_seen" // no model call seen at all
	rollbackSentence        = "To go back at any time, start the app without `pansophical record --` (or point the setting you changed back at the provider)."
)

// Skipped is a provider whose calls went around Pansophical.
type Skipped struct {
	Provider string `json:"provider"`
	Host     string `json:"host"`
	Case     int    `json:"case"`
	Calls    int    `json:"connections"`
	Advice   string `json:"advice"`
}

// Verdict is doctor's answer.
type Verdict struct {
	Status Status `json:"status"`
	// Ready: `pansophical record` records this app's model calls as it is.
	Ready   bool      `json:"ready"`
	Case    int       `json:"case,omitzero"`
	Summary string    `json:"summary"`
	Advice  []string  `json:"advice,omitempty"`
	Skipped []Skipped `json:"skipped,omitempty"`
	// OtherHosts counts connections to hosts that are not known model
	// providers; they are not listed.
	OtherHosts int    `json:"other_hosts,omitzero"`
	Rollback   string `json:"rollback"`
}

// Diagnose turns an observation into a verdict.
func Diagnose(o Observation) Verdict {
	v := Verdict{Rollback: rollbackSentence}
	proxied := 0
	for _, n := range o.Proxied {
		proxied += n
	}
	v.Skipped, v.OtherHosts = skipped(o.Direct)
	worst := 0
	for _, s := range v.Skipped {
		worst = max(worst, s.Case)
		v.Advice = append(v.Advice, s.Advice)
	}
	traces := ""
	if o.ModelSpans > 0 {
		traces = fmt.Sprintf(" The app also sent %d GenAI model-call span(s), so those calls are recorded from its traces, without the full requests and replies.", o.ModelSpans)
	}
	switch {
	case proxied > 0 && len(v.Skipped) == 0:
		v.Status, v.Ready, v.Case = StatusReady, true, 1
		v.Summary = fmt.Sprintf("Ready: %s reached Pansophical and nothing went around it. Record with: pansophical record -- <your start command>", callList(o.Proxied))
	case proxied > 0:
		v.Status, v.Case = StatusPartial, worst
		v.Summary = fmt.Sprintf("Partly recorded: %s reached Pansophical, but calls to %s went around it.%s", callList(o.Proxied), providerList(v.Skipped), traces)
	case len(v.Skipped) > 0:
		v.Status, v.Case = StatusSkips, worst
		v.Summary = fmt.Sprintf("Not recorded as it is: calls to %s went around Pansophical (case %d).%s", providerList(v.Skipped), worst, traces)
	case o.ModelSpans > 0:
		v.Status, v.Ready, v.Case = StatusTraces, true, 3
		v.Summary = fmt.Sprintf("Recorded from traces: no call came through the model proxy, but the app sent %d GenAI model-call span(s). Pansophical records them with the detail the app's instrumentation includes; full requests and replies need the base URL change.", o.ModelSpans)
	case o.Spans > 0:
		v.Status = StatusNoGenAI
		v.Summary = fmt.Sprintf("Traces arrive (%d span(s)) but none is a model call, and no call came through the model proxy.", o.Spans)
		v.Advice = append(v.Advice, instrumentationAdvice(o.Languages))
	default:
		v.Status = StatusNothing
		v.Summary = "No model call seen: nothing came through Pansophical"
		if o.Direct != nil {
			v.Summary += " or went around it to a known provider"
		}
		v.Summary += "."
		v.Advice = append(v.Advice,
			"If the app made no model call in this run, give it longer (--timeout) or make it do something that calls the model.",
			"If it did, its client ignores both the base URL variables and the proxy variables (for example Java's HTTP client or Node's built-in fetch). Point its base URL setting at Pansophical: LangChain4j `base-url`, Spring AI `spring.ai.openai.base-url`, LiteLLM `api_base`, or the base URL field of an n8n credential. Make it read OPENAI_BASE_URL (or ANTHROPIC_BASE_URL), which `pansophical record` sets for each run; for a long-running service, run `pansophical proxy --upstream URL` and use the URL it prints.")
		if o.Direct == nil {
			v.Advice = append(v.Advice, "HTTPS_PROXY or HTTP_PROXY was already set, so doctor could not watch for calls that go around Pansophical.")
		}
	}
	if v.OtherHosts > 0 && v.Status != StatusReady {
		v.Advice = append(v.Advice, fmt.Sprintf("%d connection(s) went to hosts that are not model providers doctor knows; they are not listed.", v.OtherHosts))
	}
	return v
}

// skipped sorts the tunnel's hosts into known providers and the rest.
func skipped(direct map[string]int) ([]Skipped, int) {
	var out []Skipped
	other := 0
	byName := map[string]int{}
	for host, n := range direct {
		p, ok := Classify(host)
		if !ok {
			other += n
			continue
		}
		if i, seen := byName[p.Name]; seen {
			out[i].Calls += n
			continue
		}
		h := host
		if name, port, found := strings.Cut(host, ":"); found && port == "443" {
			h = name
		}
		byName[p.Name] = len(out)
		out = append(out, Skipped{Provider: p.Name, Host: h, Calls: n, Case: caseOf(p), Advice: advice(p, h)})
	}
	slices.SortFunc(out, func(a, b Skipped) int { return strings.Compare(a.Provider, b.Provider) })
	return out, other
}

func caseOf(p Provider) int {
	if p.Kind == KindUnreachable {
		return 3
	}
	return 2
}

func advice(p Provider, host string) string {
	switch p.Kind {
	case KindNative:
		env, upstream := "OPENAI_BASE_URL", "https://api.openai.com/v1"
		if p.Name == "Anthropic" {
			env, upstream = "ANTHROPIC_BASE_URL", "https://api.anthropic.com"
		}
		return fmt.Sprintf("%s calls went straight to %s, so the app sets that address itself (case 2 if it is a setting, case 3 if it is in the code). Make the client read %s, which `pansophical record` sets for each run, or point its base URL setting at Pansophical; for a long-running service, run `pansophical proxy --upstream %s` and use the URL it prints.", p.Name, host, env, upstream)
	case KindCompatible:
		return fmt.Sprintf("%s calls went straight to %s. Set OPENAI_BASE_URL=%s before `pansophical record`, and make the client read OPENAI_BASE_URL instead of its own address (case 2).", p.Name, host, p.BaseURL)
	case KindEndpoint:
		return fmt.Sprintf("%s calls went straight to %s. Its client ignores OPENAI_BASE_URL, so set OPENAI_BASE_URL=https://%s before `pansophical record`, and give the client the proxy's address (read it from OPENAI_BASE_URL, without a trailing /v1) as its azure_endpoint (case 2). For a long-running service, run `pansophical proxy --upstream https://%s` and use the URL it prints.", p.Name, host, host, host)
	default:
		return fmt.Sprintf("%s calls (%s) cannot go through the model proxy (case 3). They are recorded from the app's traces if it sends GenAI spans.", p.Name, host)
	}
}

func instrumentationAdvice(langs []string) string {
	if slices.Contains(langs, "python") {
		return "Add GenAI instrumentation so the traces carry model calls: pip install opentelemetry-instrumentation-openai-v2 (or the instrumentation for your framework), or point the client at Pansophical's base URL."
	}
	return "Add GenAI instrumentation for your language and framework so the traces carry model calls (see https://opentelemetry.io/docs/specs/semconv/gen-ai/), or point the client at Pansophical's base URL."
}

func callList(proxied map[string]int) string {
	names := map[string]string{"openai": "OpenAI", "anthropic": "Anthropic", "ollama": "Ollama"}
	var parts []string
	for _, route := range []string{"openai", "anthropic", "ollama"} {
		if n := proxied[route]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s call(s)", n, names[route]))
		}
	}
	return strings.Join(parts, ", ")
}

func providerList(s []Skipped) string {
	var names []string
	for _, x := range s {
		names = append(names, x.Provider)
	}
	return strings.Join(names, ", ")
}
