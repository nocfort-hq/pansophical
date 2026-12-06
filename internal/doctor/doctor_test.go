// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	for host, want := range map[string]string{
		"api.openai.com":                          "OpenAI",
		"API.OpenAI.com.":                         "OpenAI",
		"api.openai.com:443":                      "OpenAI",
		"api.anthropic.com":                       "Anthropic",
		"api.deepseek.com":                        "DeepSeek",
		"myco.openai.azure.com":                   "Azure OpenAI",
		"bedrock-runtime.us-east-1.amazonaws.com": "Amazon Bedrock",
		"us-central1-aiplatform.googleapis.com":   "Vertex AI",
		"aiplatform.googleapis.com":               "Vertex AI",
		"generativelanguage.googleapis.com:443":   "Gemini API",
		"api.openai.com.example.net":              "",
		"openai.azure.com":                        "",
		"evilapi.openai.com":                      "",
		"bedrock-runtime.amazonaws.com":           "",
		"bedrock-runtime..amazonaws.com":          "",
		"s3.us-east-1.amazonaws.com":              "",
		"example.com":                             "",
	} {
		p, ok := Classify(host)
		if ok != (want != "") || p.Name != want {
			t.Errorf("Classify(%q) = %q, %v; want %q", host, p.Name, ok, want)
		}
	}
}

func TestDiagnose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		o      Observation
		status Status
		ready  bool
		cas    int
		want   []string
	}{
		{"ready", Observation{Proxied: map[string]int{"openai": 2}, Direct: map[string]int{"pypi.org:443": 3}}, StatusReady, true, 1,
			[]string{"Ready: 2 OpenAI call(s)", "pansophical record --"}},
		{"partial", Observation{Proxied: map[string]int{"anthropic": 1}, Direct: map[string]int{"api.openai.com:443": 2}}, StatusPartial, false, 2,
			[]string{"Partly recorded", "OpenAI", "OPENAI_BASE_URL", "pansophical proxy --upstream https://api.openai.com/v1"}},
		{"hard-coded", Observation{Proxied: map[string]int{}, Direct: map[string]int{"api.anthropic.com:443": 1, "api.anthropic.com": 1}}, StatusSkips, false, 2,
			[]string{"went around Pansophical (case 2)", "ANTHROPIC_BASE_URL", "straight to api.anthropic.com"}},
		{"compatible", Observation{Direct: map[string]int{"api.deepseek.com:443": 1}}, StatusSkips, false, 2,
			[]string{"OPENAI_BASE_URL=https://api.deepseek.com/v1"}},
		{"azure openai", Observation{Direct: map[string]int{"myco.openai.azure.com:443": 2}}, StatusSkips, false, 2,
			[]string{"Azure OpenAI", "OPENAI_BASE_URL=https://myco.openai.azure.com", "azure_endpoint"}},
		{"bedrock with traces", Observation{Direct: map[string]int{"bedrock-runtime.eu-west-1.amazonaws.com:443": 4}, ModelSpans: 3, GenAISpans: 5, Spans: 9}, StatusSkips, false, 3,
			[]string{"case 3", "3 GenAI model-call span(s)", "cannot go through the model proxy"}},
		{"traces only", Observation{Direct: map[string]int{}, ModelSpans: 2, GenAISpans: 2, Spans: 2}, StatusTraces, true, 3,
			[]string{"Recorded from traces"}},
		{"spans, no GenAI", Observation{Direct: map[string]int{}, Spans: 4, Languages: []string{"python"}}, StatusNoGenAI, false, 0,
			[]string{"none is a model call", "opentelemetry-instrumentation-openai-v2"}},
		{"nothing", Observation{Direct: map[string]int{"example.com:443": 1}}, StatusNothing, false, 0,
			[]string{"No model call seen", "--timeout", "spring.ai.openai.base-url", "1 connection(s) went to hosts"}},
		{"nothing, not watched", Observation{}, StatusNothing, false, 0,
			[]string{"HTTPS_PROXY or HTTP_PROXY was already set"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Diagnose(tc.o)
			text := v.Summary + "\n" + strings.Join(v.Advice, "\n")
			if v.Status != tc.status || v.Ready != tc.ready || v.Case != tc.cas || v.Rollback == "" {
				t.Errorf("verdict = %+v", v)
			}
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("missing %q in:\n%s", w, text)
				}
			}
			if strings.Contains(text, "pypi.org") || strings.Contains(text, "example.com") {
				t.Errorf("non-provider host listed:\n%s", text)
			}
		})
	}
	// Two ports of one provider count as one entry.
	if v := Diagnose(Observation{Direct: map[string]int{"api.anthropic.com:443": 1, "api.anthropic.com": 2}}); len(v.Skipped) != 1 || v.Skipped[0].Calls != 3 {
		t.Errorf("skipped = %+v", v.Skipped)
	}
}

// echoServer answers every line it reads with the same line.
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestTunnel(t *testing.T) {
	echo := echoServer(t)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Path", r.URL.Path)
		_, _ = io.WriteString(w, "plain")
	}))
	defer plain.Close()
	var dialed []string
	tun, err := StartTunnel(func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		target := echo
		if strings.HasPrefix(addr, "plain.test") {
			target = strings.TrimPrefix(plain.URL, "http://")
		}
		if strings.HasPrefix(addr, "down.test") {
			return nil, &net.OpError{Op: "dial", Err: io.EOF}
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tun.Close() }()
	addr := strings.TrimPrefix(tun.URL(), "http://")

	// CONNECT: the bytes after the reply pass through untouched.
	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "CONNECT api.openai.com:443 HTTP/1.1\r\nHost: api.openai.com:443\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v", resp.Status)
	}
	_, _ = io.WriteString(c, "\x16\x03\x01 not really TLS\n")
	if line, err := br.ReadString('\n'); err != nil || line != "\x16\x03\x01 not really TLS\n" {
		t.Errorf("echo = %q, %v", line, err)
	}
	_ = c.Close()

	// Plain HTTP through the proxy.
	pu, _ := url.Parse(tun.URL())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://plain.test/v1/x", nil)
	r2, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r2.Body)
	_ = r2.Body.Close()
	if string(body) != "plain" || r2.Header.Get("X-Path") != "/v1/x" {
		t.Errorf("plain = %q", body)
	}

	// A host that cannot be reached gets a 502 and is still counted.
	c2, _ := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	_, _ = io.WriteString(c2, "CONNECT down.test:443 HTTP/1.1\r\nHost: down.test:443\r\n\r\n")
	r3, err := http.ReadResponse(bufio.NewReader(c2), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusBadGateway {
		t.Errorf("unreachable: %v", r3.Status)
	}
	_ = c2.Close()

	// Anything else is refused.
	r4, err := http.Get(tun.URL() + "/") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = r4.Body.Close()
	if r4.StatusCode != http.StatusBadRequest {
		t.Errorf("direct request = %d", r4.StatusCode)
	}

	hosts := tun.Hosts()
	if hosts["api.openai.com:443"] != 1 || hosts["plain.test"] != 1 || hosts["down.test:443"] != 1 || len(hosts) != 3 {
		t.Errorf("hosts = %v", hosts)
	}
}
