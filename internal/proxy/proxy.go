// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package proxy forwards an agent's model traffic to the real provider and
// hands a copy of each finished exchange to a recorder. Forwarding comes
// first: the agent always gets the upstream's bytes unchanged, streamed as
// they arrive, and the proxy never waits on the recorder.
package proxy

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultCaptureBytes caps how much of each body is copied for the record.
const DefaultCaptureBytes = 32 << 20

// Exchange is one finished request and response, as copied for the record.
type Exchange struct {
	Provider   string // "openai", "anthropic" or "ollama"
	Method     string
	Path       string // upstream path (without the proxy's secret prefix), with query
	Upstream   string // upstream base URL
	ReqHeader  http.Header
	ReqBody    []byte
	ReqTrunc   bool
	Status     int // 0 when no response was received
	RespHeader http.Header
	RespBody   []byte
	RespTrunc  bool
	Start      time.Time
	FirstByte  time.Duration // time to the first response byte written to the agent
	Duration   time.Duration
	Err        string // upstream or client error, if any
}

// Sink receives finished exchanges. It must not block.
type Sink func(*Exchange)

// Route sends requests for one provider to its upstream.
type Route struct {
	Provider string
	Upstream *url.URL
}

// Options configures a Handler.
type Options struct {
	// Secret is the first path segment required on every request. Empty
	// means no secret (used for the Ollama listener, see decision 0003).
	Secret string
	// Routes maps the path segment after the secret ("openai", "anthropic")
	// to its upstream. With Single set, Routes is ignored.
	Routes map[string]Route
	// Single sends every request to one upstream with no path prefix.
	Single *Route
	// Sink receives each finished exchange.
	Sink Sink
	// CaptureBytes caps each copied body (0 = DefaultCaptureBytes).
	CaptureBytes int
	// Transport defaults to http.DefaultTransport.
	Transport http.RoundTripper
	// Clock defaults to time.Now.
	Clock func() time.Time
	// Gate, when set, is asked before each request is forwarded. When it
	// returns false the request is not forwarded: the client gets
	// RefusedStatus with RefusedBody, and Refused (if set) gets the
	// exchange, without bodies or query string (--require-record,
	// decision note 0010).
	Gate    func() bool
	Refused Sink
}

// The reply to a request that Gate refused.
const (
	RefusedStatus = http.StatusServiceUnavailable
	RefusedBody   = `{"error":{"type":"pansophical_recording_unavailable","code":"recording_unavailable","message":"Pansophical did not forward this call: recording is not working right now and --require-record is set. Retry shortly; the Pansophical output names the cause."}}`
)

// WriteRefused writes the reply to a refused request.
func WriteRefused(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Retry-After", "1")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Pansophical-Refused", "require-record")
	w.WriteHeader(RefusedStatus)
	_, _ = io.WriteString(w, RefusedBody)
}

// Handler is the proxy's http.Handler.
type Handler struct {
	opts    Options
	proxies map[string]*httputil.ReverseProxy
	single  *httputil.ReverseProxy
}

type ctxKey struct{}

// state follows one request through the reverse proxy.
type state struct {
	mu   sync.Mutex
	ex   *Exchange
	resp *capture
	err  error
}

// New builds a Handler.
func New(opts Options) (*Handler, error) {
	if opts.Sink == nil {
		return nil, errors.New("proxy: sink is required")
	}
	if opts.Single == nil && len(opts.Routes) == 0 {
		return nil, errors.New("proxy: no routes")
	}
	if opts.CaptureBytes <= 0 {
		opts.CaptureBytes = DefaultCaptureBytes
	}
	if opts.Transport == nil {
		opts.Transport = http.DefaultTransport
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	h := &Handler{opts: opts, proxies: map[string]*httputil.ReverseProxy{}}
	if opts.Single != nil {
		h.single = h.reverseProxy(*opts.Single)
	}
	for name, r := range opts.Routes {
		h.proxies[name] = h.reverseProxy(r)
	}
	return h, nil
}

func (h *Handler) reverseProxy(r Route) *httputil.ReverseProxy {
	target := r.Upstream
	return &httputil.ReverseProxy{
		// Rewrite (not Director) adds no X-Forwarded-* headers of its own.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			if pr.In.URL.Path == "" {
				// SetURL would join an empty path to "/mcp" as "/mcp/"; many servers answer that
				// with a redirect that sends the client around the recorder.
				pr.Out.URL.Path, pr.Out.URL.RawPath = target.Path, target.RawPath
			}
			// SetURL sets Host to the upstream's; keep the client's other headers as sent.
		},
		Transport:     h.opts.Transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			st, _ := resp.Request.Context().Value(ctxKey{}).(*state)
			if st == nil {
				return nil
			}
			c := &capture{limit: h.opts.CaptureBytes}
			st.mu.Lock()
			st.ex.Status = resp.StatusCode
			st.ex.RespHeader = resp.Header.Clone()
			st.resp = c
			st.mu.Unlock()
			resp.Body = &teeBody{rc: resp.Body, c: c}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			if st, _ := req.Context().Value(ctxKey{}).(*state); st != nil {
				st.mu.Lock()
				st.err = err
				st.mu.Unlock()
			}
			// A canceled client gets nothing; otherwise answer like the
			// standard library's default handler.
			if errors.Is(err, context.Canceled) {
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// ServeHTTP strips the secret and route prefix, forwards the request and,
// once the response has been sent, passes the exchange to the sink.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Dot segments would let a request climb out of the upstream's path
	// prefix once the upstream tidies the path (decision note 0019). No
	// model or MCP endpoint needs them, so the call is refused, not tidied.
	if hasDotSegment(r.URL.Path) {
		http.Error(w, "Pansophical does not forward paths with . or .. segments", http.StatusBadRequest)
		return
	}
	rp, provider, upstream, rest, ok := h.match(r.URL)
	if !ok {
		http.NotFound(w, r)
		return
	}
	start := h.opts.Clock()
	if h.opts.Gate != nil && !h.opts.Gate() {
		WriteRefused(w)
		if h.opts.Refused != nil {
			h.opts.Refused(&Exchange{Provider: provider, Method: r.Method, Path: cmp.Or(rest, "/"), Upstream: upstream.String(), Start: start, Status: RefusedStatus})
		}
		return
	}
	ex := &Exchange{
		Provider:  provider,
		Method:    r.Method,
		Path:      cmp.Or(rest, "/"),
		Upstream:  upstream.String(),
		ReqHeader: r.Header.Clone(),
		Start:     start,
	}
	if r.URL.RawQuery != "" {
		ex.Path += "?" + r.URL.RawQuery
	}
	// Without full duplex, Go's HTTP/1 server closes the request body when
	// the response starts before the body was read to its end. The
	// transport reads past the last byte to check for EOF while sending the
	// request upstream, so that race cut off about one streamed reply in a
	// thousand under load. HTTP/2 is always full duplex.
	_ = http.NewResponseController(w).EnableFullDuplex()
	st := &state{ex: ex}
	reqCap := &capture{limit: h.opts.CaptureBytes}
	out := r.Clone(context.WithValue(r.Context(), ctxKey{}, st))
	out.URL.Path = rest
	out.URL.RawPath = ""
	if r.Body != nil && r.Body != http.NoBody {
		out.Body = &teeBody{rc: r.Body, c: reqCap}
	}
	rw := &watchWriter{ResponseWriter: w, clock: h.opts.Clock, start: start}
	// The reverse proxy panics with http.ErrAbortHandler when the agent goes
	// away mid-response; record the exchange anyway, then let it unwind.
	defer func() {
		p := recover()
		// The same panic also means the provider cut the stream off: then the
		// capture holds the read error, finish records that, and blaming the
		// agent would be wrong.
		if p == http.ErrAbortHandler && st.err == nil && (st.resp == nil || st.resp.readErr() == nil) { //nolint:errorlint // sentinel compared as the stdlib does
			st.err = errors.New("client went away during the response")
		}
		h.finish(st, reqCap, rw)
		if p != nil {
			panic(p)
		}
	}()
	rp.ServeHTTP(rw, out)
}

func (h *Handler) finish(st *state, reqCap *capture, rw *watchWriter) {
	st.mu.Lock()
	defer st.mu.Unlock()
	ex := st.ex
	start := ex.Start
	ex.Duration = h.opts.Clock().Sub(start)
	ex.FirstByte = rw.firstByte
	ex.ReqBody, ex.ReqTrunc = reqCap.bytes()
	if st.resp != nil {
		ex.RespBody, ex.RespTrunc = st.resp.bytes()
		if err := st.resp.readErr(); err != nil && st.err == nil {
			st.err = err
		}
	}
	if st.err != nil {
		ex.Err = st.err.Error()
		if errors.Is(st.err, context.Canceled) {
			ex.Err = "client canceled the request"
		}
	}
	h.opts.Sink(ex)
}

// hasDotSegment reports whether a decoded URL path has a "." or ".."
// segment, however it was written ("%2e%2e", "..%2f" and so on).
func hasDotSegment(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// match picks the reverse proxy for u and returns the upstream path.
func (h *Handler) match(u *url.URL) (*httputil.ReverseProxy, string, *url.URL, string, bool) {
	p := u.Path
	if h.opts.Secret != "" {
		rest, ok := strings.CutPrefix(p, "/"+h.opts.Secret)
		if !ok || (rest != "" && rest[0] != '/') {
			return nil, "", nil, "", false
		}
		p = rest
	}
	if h.single != nil {
		// p is empty when the client used the proxy's own URL as the endpoint:
		// the request then goes to the upstream's URL as written.
		return h.single, h.opts.Single.Provider, h.opts.Single.Upstream, p, true
	}
	seg, rest, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	rp, ok := h.proxies[seg]
	if !ok {
		return nil, "", nil, "", false
	}
	r := h.opts.Routes[seg]
	return rp, r.Provider, r.Upstream, "/" + rest, true
}

// capture keeps up to limit bytes of what passes through it.
type capture struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	trunc bool
	err   error
}

func (c *capture) write(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.limit - len(c.buf)
	if room <= 0 {
		if len(p) > 0 {
			c.trunc = true
		}
		return
	}
	if len(p) > room {
		p = p[:room]
		c.trunc = true
	}
	c.buf = append(c.buf, p...)
}

func (c *capture) bytes() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf, c.trunc
}

func (c *capture) readErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// teeBody copies what is read from rc into c.
type teeBody struct {
	rc io.ReadCloser
	c  *capture
}

func (t *teeBody) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		t.c.write(p[:n])
	}
	if err != nil && !errors.Is(err, io.EOF) {
		t.c.mu.Lock()
		if t.c.err == nil {
			t.c.err = err
		}
		t.c.mu.Unlock()
	}
	return n, err //nolint:wrapcheck // the reverse proxy needs the reader's own errors (io.EOF)
}

func (t *teeBody) Close() error { return t.rc.Close() } //nolint:wrapcheck // pass-through

// watchWriter notes when the first response byte reaches the agent.
type watchWriter struct {
	http.ResponseWriter
	clock     func() time.Time
	start     time.Time
	firstByte time.Duration
	wrote     bool
}

func (w *watchWriter) Write(p []byte) (int, error) {
	if !w.wrote && len(p) > 0 {
		w.wrote = true
		w.firstByte = w.clock().Sub(w.start)
	}
	return w.ResponseWriter.Write(p) //nolint:wrapcheck // pass-through
}

// Unwrap lets http.ResponseController reach Flush on the real writer.
func (w *watchWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush sends buffered bytes to the agent now.
func (w *watchWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
