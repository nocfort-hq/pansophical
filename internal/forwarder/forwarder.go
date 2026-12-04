// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package forwarder runs record's model proxies in a child process and
// supervises it (decision 0007). The child forwards and sends a copy of each
// finished exchange back over a pipe; the parent records them and restarts
// the child, on the same ports, if it dies.
package forwarder

import (
	"bufio"
	"context"
	"encoding/gob"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nocfort-hq/pansophical/internal/proxy"
)

// Config is sent to the child on its stdin as one line of JSON.
type Config struct {
	Secret       string   `json:"secret"`
	OpenAI       string   `json:"openai"`
	Anthropic    string   `json:"anthropic"`
	Ollama       string   `json:"ollama"`
	CaptureBytes int      `json:"capture_bytes,omitzero"`
	Inherited    bool     `json:"inherited"`      // listeners are file descriptors 3 and 4
	Addrs        []string `json:"addrs,omitzero"` // otherwise bind these (main, ollama)
	// RequireRecord refuses new calls while recording is known to be
	// broken (decision note 0010): when the parent says so on stdin, or
	// when this process cannot pass copies to the parent.
	RequireRecord bool `json:"require_record,omitzero"`
}

// Control lines the parent writes on the child's stdin after the
// configuration, when RequireRecord is set.
const (
	ControlDown = "down" // recording is broken: refuse new calls
	ControlUp   = "up"   // recording works again
)

// Frame is one message from the child to the parent.
type Frame struct {
	Ready    bool            // sent once, when the child is serving
	Ex       *proxy.Exchange // a finished exchange, or nil for a heartbeat
	Refused  *proxy.Exchange // a call refused under RequireRecord
	Dropped  int64           // copies dropped since the last frame
	InFlight int64           // requests being served when the frame was sent
}

const (
	// QueueFrames bounds the child's queue of frames waiting for the pipe.
	QueueFrames = 64
	// DrainTimeout is how long requests in flight may finish when the
	// child is told to stop.
	DrainTimeout = 5 * time.Second
	// heartbeat is how often the in-flight count is sent when it changed.
	heartbeat = 200 * time.Millisecond
	// bindRetry is how long the child retries binding a port on restart.
	bindRetry = 2 * time.Second
)

// ReadConfig reads the configuration line from r. It returns the reader
// so the caller can wait for the parent to close it.
func ReadConfig(r io.Reader) (Config, *bufio.Reader, error) {
	br := bufio.NewReader(r)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return Config{}, br, errors.New("forward: no configuration on stdin (this command is started by `pansophical record`)")
	}
	var cfg Config
	if err := json.Unmarshal(line, &cfg); err != nil {
		return Config{}, br, fmt.Errorf("forward: bad configuration: %w", err)
	}
	return cfg, br, nil
}

// ServeControlled runs the child with the parent's control stream: the
// rest of stdin after the configuration. Each line updates whether
// recording works; the end of the stream means stop.
func ServeControlled(cfg Config, listeners func(Config) ([]net.Listener, error), out io.Writer, control io.Reader) error {
	stop := make(chan struct{})
	var down atomic.Bool
	go func() {
		defer close(stop)
		sc := bufio.NewScanner(control)
		for sc.Scan() {
			switch sc.Text() {
			case ControlDown:
				down.Store(true)
			case ControlUp:
				down.Store(false)
			}
		}
	}()
	return serve(cfg, listeners, out, stop, func() bool { return !down.Load() })
}

// Serve runs the child: it serves until stop is closed, then drains and
// returns. Frames go to out, which must be the pipe to the parent.
func Serve(cfg Config, listeners func(Config) ([]net.Listener, error), out io.Writer, stop <-chan struct{}) error {
	return serve(cfg, listeners, out, stop, func() bool { return true })
}

func serve(cfg Config, listeners func(Config) ([]net.Listener, error), out io.Writer, stop <-chan struct{}, parentOK func() bool) error {
	routes, ollama, err := cfg.upstreams()
	if err != nil {
		return err
	}
	ls, err := listeners(cfg)
	if err != nil {
		return err
	}
	w := newWriter(out)
	defer w.close()
	mainOpts := proxy.Options{Secret: cfg.Secret, Routes: routes, Sink: w.exchange, CaptureBytes: cfg.CaptureBytes}
	ollamaOpts := proxy.Options{Single: ollama, Sink: w.exchange, CaptureBytes: cfg.CaptureBytes}
	if cfg.RequireRecord {
		gate := func() bool { return parentOK() && w.healthy() }
		mainOpts.Gate, mainOpts.Refused = gate, w.refused
		ollamaOpts.Gate, ollamaOpts.Refused = gate, w.refused
	}
	mainH, err := proxy.New(mainOpts)
	if err != nil {
		return fmt.Errorf("forward: %w", err)
	}
	ollamaH, err := proxy.New(ollamaOpts)
	if err != nil {
		return fmt.Errorf("forward: %w", err)
	}
	servers := []*http.Server{
		{Handler: w.counting(mainH), ReadHeaderTimeout: 30 * time.Second},
		{Handler: w.counting(ollamaH), ReadHeaderTimeout: 30 * time.Second},
	}
	for i, s := range servers {
		go func() { _ = s.Serve(ls[i]) }()
	}
	w.send(Frame{Ready: true})
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), DrainTimeout)
	defer cancel()
	for _, s := range servers {
		if s.Shutdown(ctx) != nil {
			_ = s.Close()
		}
	}
	return nil
}

func (cfg Config) upstreams() (map[string]proxy.Route, *proxy.Route, error) {
	parse := func(name, v string) (*url.URL, error) {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("forward: bad %s upstream", name)
		}
		return u, nil
	}
	oa, err := parse("openai", cfg.OpenAI)
	if err != nil {
		return nil, nil, err
	}
	an, err := parse("anthropic", cfg.Anthropic)
	if err != nil {
		return nil, nil, err
	}
	ol, err := parse("ollama", cfg.Ollama)
	if err != nil {
		return nil, nil, err
	}
	if len(cfg.Secret) < 16 {
		return nil, nil, errors.New("forward: missing path secret")
	}
	routes := map[string]proxy.Route{
		"openai":    {Provider: "openai", Upstream: oa},
		"anthropic": {Provider: "anthropic", Upstream: an},
	}
	return routes, &proxy.Route{Provider: "ollama", Upstream: ol}, nil
}

// BindListeners binds cfg.Addrs, retrying while a previous forwarder's
// socket is being released. It is the default on Windows.
func BindListeners(cfg Config) ([]net.Listener, error) {
	if len(cfg.Addrs) != 2 {
		return nil, errors.New("forward: need two listen addresses")
	}
	var ls []net.Listener
	deadline := time.Now().Add(bindRetry)
	for _, addr := range cfg.Addrs {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || (host != "127.0.0.1" && host != "::1") {
			closeAll(ls)
			return nil, fmt.Errorf("forward: listen address %q is not loopback", addr)
		}
		for {
			l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
			if err == nil {
				ls = append(ls, l)
				break
			}
			if time.Now().After(deadline) {
				closeAll(ls)
				return nil, fmt.Errorf("forward: listen: %w", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return ls, nil
}

func closeAll(ls []net.Listener) {
	for _, l := range ls {
		_ = l.Close()
	}
}

// writer sends frames to the parent without ever blocking a request.
type writer struct {
	queue    chan Frame
	done     chan struct{}
	once     sync.Once
	dropped  atomic.Int64
	inFlight atomic.Int64
	broken   atomic.Bool // the pipe to the parent failed
	mu       sync.Mutex  // guards closed against sends racing close
	closed   bool
}

// healthy reports whether copies can reach the parent: the pipe works and
// the queue has room.
func (w *writer) healthy() bool {
	return !w.broken.Load() && len(w.queue) < cap(w.queue)
}

// refused is the proxy's sink for refused calls.
func (w *writer) refused(ex *proxy.Exchange) {
	if !w.send(Frame{Refused: ex}) {
		w.dropped.Add(1)
	}
}

func newWriter(out io.Writer) *writer {
	w := &writer{queue: make(chan Frame, QueueFrames), done: make(chan struct{})}
	go w.run(out)
	return w
}

// counting tracks requests in flight around h.
func (w *writer) counting(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.inFlight.Add(1)
		defer w.inFlight.Add(-1)
		h.ServeHTTP(rw, r)
	})
}

// exchange is the proxy sink.
func (w *writer) exchange(ex *proxy.Exchange) {
	if !w.send(Frame{Ex: ex}) {
		w.dropped.Add(1)
	}
}

func (w *writer) send(f Frame) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	select {
	case w.queue <- f:
		return true
	default:
		return false
	}
}

func (w *writer) run(out io.Writer) {
	defer close(w.done)
	enc := gob.NewEncoder(out)
	var lastInFlight int64
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	write := func(f Frame) {
		f.Dropped = w.dropped.Swap(0)
		f.InFlight = w.inFlight.Load()
		lastInFlight = f.InFlight
		if w.broken.Load() {
			return // the parent is gone: keep forwarding, discard copies
		}
		if err := enc.Encode(&f); err != nil {
			w.broken.Store(true)
		}
	}
	for {
		select {
		case f, ok := <-w.queue:
			if !ok {
				if w.dropped.Load() > 0 || w.inFlight.Load() != lastInFlight {
					write(Frame{})
				}
				return
			}
			write(f)
		case <-tick.C:
			if w.dropped.Load() > 0 || w.inFlight.Load() != lastInFlight {
				write(Frame{})
			}
		}
	}
}

// close stops accepting frames and waits until the queued ones are written.
func (w *writer) close() {
	w.once.Do(func() {
		w.mu.Lock()
		w.closed = true
		close(w.queue)
		w.mu.Unlock()
	})
	<-w.done
}
