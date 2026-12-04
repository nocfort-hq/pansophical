// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"sync"
	"time"
)

// Dialer opens a connection for the tunnel; tests replace it so nothing
// reaches the internet.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// Tunnel is the local HTTP proxy doctor gives the app as HTTPS_PROXY and
// HTTP_PROXY, to see calls that do not go through Pansophical (decision
// note 0011, section 3). For HTTPS it reads only the CONNECT line and then
// copies bytes both ways without looking at them; for plain HTTP it
// forwards the request unchanged. It keeps only the host names.
type Tunnel struct {
	ln   net.Listener
	srv  *http.Server
	dial Dialer
	wg   sync.WaitGroup

	mu    sync.Mutex
	hosts map[string]int
	open  map[net.Conn]struct{}
}

// StartTunnel listens on a random loopback port. A nil dial uses the
// system's dialer.
func StartTunnel(dial Dialer) (*Tunnel, error) {
	if dial == nil {
		d := &net.Dialer{Timeout: 10 * time.Second}
		dial = d.DialContext
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("doctor: start the tunnel: %w", err)
	}
	t := &Tunnel{ln: ln, dial: dial, hosts: map[string]int{}, open: map[net.Conn]struct{}{}}
	t.srv = &http.Server{Handler: t, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = t.srv.Serve(ln) }()
	return t, nil
}

// URL is the value for HTTPS_PROXY and HTTP_PROXY.
func (t *Tunnel) URL() string { return "http://" + t.ln.Addr().String() }

// Hosts returns how many times the app connected to each host (host:port
// for CONNECT, host for plain HTTP).
func (t *Tunnel) Hosts() map[string]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]int, len(t.hosts))
	for h, n := range t.hosts {
		out[h] = n
	}
	return out
}

// Close stops the tunnel and cuts any connection still open through it.
func (t *Tunnel) Close() error {
	err := t.srv.Close()
	t.mu.Lock()
	for c := range t.open {
		_ = c.Close()
	}
	t.mu.Unlock()
	t.wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func (t *Tunnel) note(host string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hosts[host]++
}

func (t *Tunnel) track(c net.Conn, add bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if add {
		t.open[c] = struct{}{}
	} else {
		delete(t.open, c)
	}
}

// ServeHTTP handles CONNECT and absolute-URL requests.
func (t *Tunnel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodConnect && r.Host != "":
		t.note(r.Host)
		t.connect(w, r)
	case r.URL.IsAbs() && r.URL.Host != "":
		t.note(r.URL.Host)
		t.forward(w, r)
	default:
		http.Error(w, "pansophical doctor: this is a proxy for the app under test", http.StatusBadRequest)
	}
}

func (t *Tunnel) connect(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot tunnel", http.StatusInternalServerError)
		return
	}
	dst, err := t.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "pansophical doctor: could not reach "+r.Host, http.StatusBadGateway)
		return
	}
	src, buf, err := hj.Hijack()
	if err != nil {
		_ = dst.Close()
		return
	}
	if _, err := io.WriteString(src, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		_, _ = src.Close(), dst.Close()
		return
	}
	t.track(src, true)
	t.track(dst, true)
	var pair sync.WaitGroup
	copyHalf := func(to net.Conn, from io.Reader) {
		defer pair.Done()
		_, _ = io.Copy(to, from)
		// Pass the end on; the other direction may still be sending.
		if cw, ok := to.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = to.Close()
		}
	}
	pair.Add(2)
	t.wg.Add(1)
	go copyHalf(dst, buf) // the client's bytes, including any it sent early
	go copyHalf(src, dst)
	go func() {
		defer t.wg.Done()
		pair.Wait()
		_, _ = src.Close(), dst.Close()
		t.track(src, false)
		t.track(dst, false)
	}()
}

func (t *Tunnel) forward(w http.ResponseWriter, r *http.Request) {
	target := *r.URL
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &target
			pr.Out.Host = target.Host
			pr.Out.RequestURI = ""
		},
		Transport: &http.Transport{DialContext: t.dial, Proxy: nil, ResponseHeaderTimeout: time.Minute},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "pansophical doctor: could not reach "+target.Host, http.StatusBadGateway)
		},
	}
	rp.ServeHTTP(w, r)
}
