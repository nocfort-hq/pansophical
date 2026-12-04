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
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/nocfort-hq/pansophical/internal/otel"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/recorder"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// drainTimeout is how long requests in flight may finish after a stop
// signal; Kubernetes allows 30 seconds by default (decision 0006).
const drainTimeout = 25 * time.Second

type proxyFlags struct {
	sessionFlags
	upstream, provider, listen, otlp, agent string
	identity                                identityFlag
}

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

func parseProxyFlags(args []string, stderr io.Writer) (proxyFlags, *url.URL, bool) {
	var f proxyFlags
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.upstream, "upstream", "", "provider URL to forward to, for example https://api.openai.com/v1 (required)")
	fs.StringVar(&f.provider, "provider", "", "how to read the calls: openai, anthropic or ollama (default: from the upstream URL)")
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
	if f.upstream == "" {
		errorf(stderr, "proxy: --upstream is required, for example --upstream https://api.openai.com/v1")
		return f, nil, false
	}
	u, err := httpURL("--upstream", f.upstream, "")
	if err != nil {
		errorf(stderr, "proxy: %v", err)
		return f, nil, false
	}
	if f.provider == "" {
		f.provider = inferProvider(u)
	}
	if _, ok := providerVar[f.provider]; !ok {
		errorf(stderr, "proxy: --provider %q: use openai, anthropic or ollama", f.provider)
		return f, nil, false
	}
	return f, u, true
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
	f, upstream, ok := parseProxyFlags(args, stderr)
	if !ok {
		return exitUsage
	}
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
	rec := recorder.New(sess, recorder.Options{Actor: actor, IdentityHeaders: idHeaders, QueueSize: testHooks.queueSize})
	popts := proxy.Options{Single: &proxy.Route{Provider: f.provider, Upstream: upstream}, Sink: rec.Submit}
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
	hs := &healthState{provider: f.provider, session: filepath.Base(sess.Dir()), rec: rec}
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
			"provider":         f.provider,
			"upstream":         scrub.String(upstream.String()),
			"listen":           l.Addr().String(),
			"otlp":             nonEmptyStr(hs.otlp, "off"),
			"identity_headers": idHeaders,
			"os":               runtime.GOOS + "/" + runtime.GOARCH,
			"encryption":       encryptionInfo(sess.Session),
			"require_record":   f.requireRecord,
		},
	})
	if err != nil {
		closeListeners()
		rec.Close()
		errorf(stderr, "proxy: %v", errors.Join(err, sess.Close("error")))
		return exitUsage
	}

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
	errorf(stderr, "proxy for %s (%s) is at the URL above. In the agent set %s=%s. Ctrl-C or SIGTERM stops it and seals the recording.",
		scrub.String(upstream.String()), f.provider, providerVar[f.provider], envValue(f.provider, base))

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
}

// withHealth answers GET and HEAD /healthz itself and forwards the rest.
func withHealth(next http.Handler, hs *healthState) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		h := hs.rec.Health()
		reply := healthReply{Status: "ok", Provider: hs.provider, Session: hs.session, Recording: "ok", Dropped: h.Dropped, OTLP: hs.otlp}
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
