// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/nocfort-hq/pansophical/internal/otel"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/recorder"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// drainTimeout is how long requests in flight may finish after a stop
// signal; Kubernetes allows 30 seconds by default (decision 0006).
const drainTimeout = 25 * time.Second

type proxyFlags struct {
	sessionFlags
	provider, listen, otlp, agent string
	upstreams                     listFlag
	identity                      identityFlag
}

// listFlag is a repeatable string flag.
type listFlag []string

func (f *listFlag) String() string { return strings.Join(*f, ",") }

func (f *listFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// proxyRoute is one upstream of `pansophical proxy`. Name is empty for the
// single unnamed upstream, which is served without a path prefix.
type proxyRoute struct {
	name, provider string
	upstream       *url.URL
}

// routeName matches the NAME= in --upstream NAME=URL (decision note 0012, G2).
var routeName = regexp.MustCompile(`^([a-z][a-z0-9-]{0,31})=(.+)$`)

// providerVar is the variable that points each provider's SDK at a proxy.
var providerVar = map[string]string{
	"openai":    "OPENAI_BASE_URL",
	"anthropic": "ANTHROPIC_BASE_URL",
	"ollama":    "OLLAMA_HOST",
}

// proxyCommand runs `pansophical proxy` until SIGINT or SIGTERM.
func proxyCommand(args []string, stdout, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runProxy(ctx, args, stdout, stderr)
}

func parseProxyFlags(args []string, stderr io.Writer) (proxyFlags, []proxyRoute, bool) {
	var f proxyFlags
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Var(&f.upstreams, "upstream", "provider URL to forward to, for example https://api.openai.com/v1 (required); repeat as NAME=URL to serve several providers, each under /NAME")
	fs.StringVar(&f.provider, "provider", "", "how to read the calls: openai, anthropic or ollama (default: from the upstream URL; one upstream only)")
	fs.StringVar(&f.listen, "listen", "127.0.0.1:7080", "local address to listen on")
	fs.StringVar(&f.otlp, "otlp", "", "also receive OpenTelemetry traces at this address, for example 127.0.0.1:4318")
	fs.StringVar(&f.agent, "agent", "", "name of the agent, written as the actor of each call (default: this machine's or pod's host name)")
	fs.Var(&f.identity, "identity-header", "request header that names who a call is for, as the app reports it (repeatable; also $PANSOPHICAL_IDENTITY_HEADERS)")
	f.register(fs)
	if err := fs.Parse(args); err != nil {
		return f, nil, false
	}
	if fs.NArg() > 0 {
		errorf(stderr, "proxy: unexpected argument %q (proxy wraps no command; use record for that)", fs.Arg(0))
		return f, nil, false
	}
	routes, err := proxyRoutes(f.upstreams, f.provider)
	if err != nil {
		errorf(stderr, "proxy: %v", err)
		return f, nil, false
	}
	return f, routes, true
}

// proxyRoutes checks the --upstream values: one plain URL (today's form, no
// path prefix) or one or more NAME=URL routes served under /NAME.
func proxyRoutes(values []string, provider string) ([]proxyRoute, error) {
	if len(values) == 0 {
		return nil, errors.New("--upstream is required, for example --upstream https://api.openai.com/v1")
	}
	var routes []proxyRoute
	seen := map[string]bool{}
	for _, v := range values {
		name, raw := "", v
		if m := routeName.FindStringSubmatch(v); m != nil && !strings.Contains(m[1], ":") {
			name, raw = m[1], m[2]
		}
		if name == "" && len(values) > 1 {
			return nil, fmt.Errorf("--upstream %q: with several upstreams, name each one, for example --upstream openai=https://api.openai.com/v1", scrub.String(v))
		}
		if name == "healthz" {
			return nil, errors.New("--upstream healthz=...: that name is taken by /healthz")
		}
		if seen[name] {
			return nil, fmt.Errorf("--upstream: the name %q is used twice", name)
		}
		seen[name] = true
		u, err := httpURL("--upstream", raw, "")
		if err != nil {
			return nil, err
		}
		p := provider
		switch {
		case p != "" && len(values) > 1:
			return nil, errors.New("--provider describes one upstream; with several, name each route after its provider (openai=, anthropic=) or let it be inferred from the URL")
		case p == "" && providerVar[name] != "":
			p = name
		case p == "":
			p = inferProvider(u)
		}
		if _, ok := providerVar[p]; !ok {
			return nil, fmt.Errorf("--provider %q: use openai, anthropic or ollama", p)
		}
		if name != "" && p == "ollama" {
			return nil, errors.New("an Ollama upstream needs its own proxy (one plain --upstream): Ollama clients read OLLAMA_HOST as host:port with no path")
		}
		routes = append(routes, proxyRoute{name: name, provider: p, upstream: u})
	}
	return routes, nil
}

// inferProvider guesses how to read calls to u (decision 0006).
func inferProvider(u *url.URL) string {
	switch {
	case strings.EqualFold(u.Hostname(), "api.anthropic.com"):
		return "anthropic"
	case u.Port() == "11434":
		return "ollama"
	default:
		return "openai"
	}
}

func runProxy(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f, routes, ok := parseProxyFlags(args, stderr)
	if !ok {
		return exitUsage
	}
	f.durableCheck = true
	idHeaders, err := f.identity.headers()
	if err != nil {
		errorf(stderr, "proxy: %v", err)
		return exitUsage
	}
	lc := net.ListenConfig{}
	l, err := lc.Listen(ctx, "tcp", f.listen)
	if err != nil {
		errorf(stderr, "proxy: listen: %v", err)
		return exitUsage
	}
	var otlpL net.Listener
	if f.otlp != "" {
		if otlpL, err = lc.Listen(ctx, "tcp", f.otlp); err != nil {
			_ = l.Close()
			errorf(stderr, "proxy: --otlp: %v", err)
			return exitUsage
		}
	}
	closeListeners := func() {
		_ = l.Close()
		if otlpL != nil {
			_ = otlpL.Close()
		}
	}
	for _, addr := range []string{f.listen, f.otlp} {
		if addr != "" && checkLoopback(addr) != nil {
			errorf(stderr, "warning: listening on %s, which is not a loopback address: anything that can reach it can use the proxy and add to the recording", addr)
		}
	}
	sess, err := openRecording(f.sessionFlags, stderr)
	if err != nil {
		closeListeners()
		errorf(stderr, "proxy: %v", err)
		return exitUsage
	}
	actor := adr.Actor{Type: "agent", ID: truncateID(agentName(f.agent))}
	rec := recorder.New(sess, recorder.Options{Actor: actor, IdentityHeaders: idHeaders, QueueSize: sess.queueSize, QueueBytes: sess.queueBytes})
	popts := proxy.Options{Sink: rec.Submit}
	if routes[0].name == "" {
		popts.Single = &proxy.Route{Provider: routes[0].provider, Upstream: routes[0].upstream}
	} else {
		popts.Routes = map[string]proxy.Route{}
		for _, r := range routes {
			popts.Routes[r.name] = proxy.Route{Provider: r.provider, Upstream: r.upstream}
		}
	}
	if f.requireRecord {
		popts.Gate = func() bool { return !rec.Health().Degraded }
		popts.Refused = rec.Refused
	}
	ph, err := proxy.New(popts)
	if err != nil {
		closeListeners()
		rec.Close()
		errorf(stderr, "proxy: %v", errors.Join(err, sess.Close("error")))
		return exitUsage
	}
	hs := &healthState{provider: routes[0].provider, session: filepath.Base(sess.Dir()), rec: rec}
	routeInfo := map[string]any{}
	if routes[0].name != "" {
		hs.provider, hs.routes = "routes", map[string]string{}
		for _, r := range routes {
			hs.routes[r.name] = r.provider
			routeInfo[r.name] = map[string]any{"provider": r.provider, "upstream": scrub.String(r.upstream.String())}
		}
	}
	if otlpL != nil {
		hs.otlp = otlpL.Addr().String()
	}
	start := time.Now()
	_, err = sess.Append(adr.Event{
		Type:     typeProcessStart,
		Actor:    &adr.Actor{Type: "process", ID: actor.ID},
		Action:   &adr.Action{Kind: "process", Name: "proxy"},
		Decision: &adr.Decision{Outcome: "observed"},
		Body: map[string]any{
			"mode":             "proxy",
			"provider":         hs.provider,
			"upstream":         scrub.String(routes[0].upstream.String()),
			"routes":           routeInfo,
			"listen":           l.Addr().String(),
			"otlp":             nonEmptyStr(hs.otlp, "off"),
			"identity_headers": idHeaders,
			"os":               runtime.GOOS + "/" + runtime.GOARCH,
			"encryption":       encryptionInfo(sess.Session),
			"redaction":        scrub.Describe(),
			"require_record":   f.requireRecord,
		},
	})
	if err != nil {
		closeListeners()
		rec.Close()
		errorf(stderr, "proxy: %v", errors.Join(err, sess.Close("error")))
		return exitUsage
	}
	sess.StartStatus(session.Status{Mode: "proxy", Agent: actor.ID, Listen: l.Addr().String()}, rec.Status, testHooks.statusEvery)

	servers := []*http.Server{{Handler: withHealth(ph, hs), ReadHeaderTimeout: 30 * time.Second}}
	var receiver *otel.Receiver
	if otlpL != nil {
		receiver = otel.New(rec.SubmitSpans, nil)
		servers = append(servers, receiver.Server())
	}
	failed := make(chan error, len(servers))
	for i, s := range servers {
		ln := l
		if i == 1 {
			ln = otlpL
		}
		go func() {
			if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}
	base := "http://" + l.Addr().String()
	_, _ = fmt.Fprintln(stdout, base)
	if r := routes[0]; r.name == "" {
		errorf(stderr, "proxy for %s (%s) is at the URL above. In the agent set %s=%s. Ctrl-C or SIGTERM stops it and seals the recording.",
			scrub.String(r.upstream.String()), r.provider, providerVar[r.provider], envValue(r.provider, base))
	} else {
		for _, r := range routes {
			at := base + "/" + r.name
			errorf(stderr, "proxy for %s (%s) is at %s. In the agent set %s=%s.",
				scrub.String(r.upstream.String()), r.provider, at, providerVar[r.provider], envValue(r.provider, at))
		}
		errorf(stderr, "Each route is at the URL above plus /NAME. Ctrl-C or SIGTERM stops the proxy and seals the recording.")
	}

	reason := "signal"
	select {
	case <-ctx.Done():
	case err := <-failed:
		reason = "server error: " + err.Error()
		errorf(stderr, "proxy: %v", err)
	}
	shut, cancelShut := context.WithTimeout(context.Background(), drainTimeout)
	defer cancelShut()
	for _, s := range servers {
		if s.Shutdown(shut) != nil {
			_ = s.Close()
		}
	}
	if receiver != nil {
		receiver.Stop()
	}
	stats := rec.Close()
	code := exitOK
	if reason != "signal" {
		code = 1
	}
	body := map[string]any{
		"exit_code": int64(code), "duration_ms": time.Since(start).Milliseconds(), "reason": scrub.String(reason),
		"model_calls": stats.ModelCalls, "tool_calls": stats.ToolCalls, "spans": stats.Spans, "dropped": stats.Dropped,
	}
	_, err = sess.Append(adr.Event{
		Type:     typeProcessExit,
		Actor:    &adr.Actor{Type: "process", ID: actor.ID},
		Action:   &adr.Action{Kind: "process", Name: "proxy"},
		Decision: &adr.Decision{Outcome: "observed"},
		Body:     body,
	})
	if err = errors.Join(err, sess.Close("completed")); err != nil {
		errorf(stderr, "proxy: could not seal the recording: %v", err)
	}
	errorf(stderr, "recorded %d model call(s), %d tool call(s) and %d OpenTelemetry span(s) in %s",
		stats.ModelCalls, stats.ToolCalls, stats.Spans, sess.Dir())
	if stats.Dropped > 0 {
		errorf(stderr, "warning: %d model call(s) or span(s) could not be recorded (marked as a gap in the recording)", stats.Dropped)
	}
	if err == nil {
		autoReport(sess.Dir(), f.encrypt.noReport, stderr)
	}
	sess.waitSealing()
	return code
}

// agentName is --agent, else the host name (in Kubernetes the pod name), so
// recordings from different sidecars can be told apart (decision 0006).
func agentName(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "proxy"
}

// envValue is what the agent's variable should hold for a proxy at base.
func envValue(provider, base string) string {
	if provider == "ollama" {
		return strings.TrimPrefix(base, "http://")
	}
	return base
}

func nonEmptyStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// healthState answers /healthz.
type healthState struct {
	provider, session, otlp string
	routes                  map[string]string // route name to provider, for named upstreams
	rec                     *recorder.Recorder
}

// healthReply is the /healthz body; `env` reads it too.
type healthReply struct {
	Status    string `json:"status"`
	Provider  string `json:"provider"`
	Session   string `json:"session"`
	Recording string `json:"recording"`
	Dropped   int64  `json:"dropped"`
	OTLP      string `json:"otlp,omitzero"`
	// Routes maps each named upstream to its provider (Provider is then
	// "routes"); the agent uses <proxy URL>/<name>.
	Routes map[string]string `json:"routes,omitempty"`
}

// withHealth answers GET and HEAD /healthz itself and forwards the rest.
func withHealth(next http.Handler, hs *healthState) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		h := hs.rec.Health()
		reply := healthReply{Status: "ok", Provider: hs.provider, Session: hs.session, Recording: "ok", Dropped: h.Dropped, OTLP: hs.otlp, Routes: hs.routes}
		if h.Degraded {
			reply.Recording = "degraded"
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_ = json.MarshalWrite(w, reply)
		}
	})
}
