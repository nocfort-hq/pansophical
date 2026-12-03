// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nocfort-hq/pansophical/internal/mcp"
	"github.com/nocfort-hq/pansophical/internal/proxy"
	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// parentSessionEnv carries record's session name to an MCP proxy it starts.
const parentSessionEnv = "PANSOPHICAL_PARENT_SESSION"

type mcpFlags struct {
	out, key, httpURL, listen string
	cmd                       []string
}

// mcpCommand runs `pansophical mcp` (decision 0005). For stdio it returns
// the server's exit code.
func mcpCommand(args []string, stdout, stderr io.Writer) int {
	var f mcpFlags
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.out, "out", "", "folder for recordings (default $PANSOPHICAL_OUT or ~/.pansophical/sessions)")
	fs.StringVar(&f.key, "key", "", "private signing key, PEM (default ~/.pansophical/keys/default.key)")
	fs.StringVar(&f.httpURL, "http", "", "URL of a Streamable HTTP MCP server to proxy (instead of a stdio command)")
	fs.StringVar(&f.listen, "listen", "127.0.0.1:0", "local address for the HTTP proxy (loopback only)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	f.cmd = fs.Args()
	if (f.httpURL == "") == (len(f.cmd) == 0) {
		errorf(stderr, "mcp: give either a server command after -- or --http URL")
		return exitUsage
	}
	var upstream *url.URL
	if f.httpURL != "" {
		u, err := httpURL("--http", f.httpURL, "")
		if err != nil {
			errorf(stderr, "mcp: %v", err)
			return exitUsage
		}
		upstream = u
		if err := checkLoopback(f.listen); err != nil {
			errorf(stderr, "mcp: %v", err)
			return exitUsage
		}
	}
	sess, err := openSession(f.out, f.key, stderr)
	if err != nil {
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	rec := mcp.NewRecorder(sess, 0, nil)
	if upstream != nil {
		return mcpHTTP(upstream, f.listen, sess, rec, stdout, stderr)
	}
	return mcpStdio(f.cmd, sess, rec, stderr)
}

// openSession resolves the output folder and key and creates a session.
func openSession(out, key string, stderr io.Writer) (*session.Session, error) {
	if out == "" {
		var err error
		if out, err = session.DefaultOut(); err != nil {
			return nil, err //nolint:wrapcheck // descriptive
		}
	}
	if err := session.CheckWritable(out); err != nil {
		return nil, err //nolint:wrapcheck // descriptive
	}
	signer, err := loadSigner(key, stderr)
	if err != nil {
		return nil, err
	}
	return session.Create(session.Options{Out: out, Signer: signer, Producer: adr.Producer{Name: "pansophical", Version: version}}) //nolint:wrapcheck // prefixed
}

func checkLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--listen %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--listen %q is not a loopback address; the MCP proxy only listens on this machine", addr)
}

func mcpStart(sess *session.Session, mode string, extra map[string]any) error {
	body := map[string]any{"mode": mode, "os": runtime.GOOS + "/" + runtime.GOARCH}
	if p := os.Getenv(parentSessionEnv); p != "" {
		body["parent_session"] = truncateID(scrub.String(p))
	}
	for k, v := range extra {
		body[k] = v
	}
	_, err := sess.Append(adr.Event{
		Type: typeProcessStart, Action: &adr.Action{Kind: "process", Name: "mcp"},
		Decision: &adr.Decision{Outcome: "observed"}, Body: body,
	})
	return err //nolint:wrapcheck // session errors are prefixed
}

func mcpFinish(sess *session.Session, rec *mcp.Recorder, code int, start time.Time, detail string, stderr io.Writer) {
	stats := rec.Close()
	body := map[string]any{
		"exit_code": int64(code), "duration_ms": time.Since(start).Milliseconds(),
		"notifications_counted": mcp.FormatCounts(rec.Counted()),
	}
	if detail != "" {
		body["detail"] = scrub.String(detail)
	}
	_, err := sess.Append(adr.Event{
		Type: typeProcessExit, Action: &adr.Action{Kind: "process", Name: "mcp"},
		Decision: &adr.Decision{Outcome: "observed"}, Body: body,
	})
	if err = errors.Join(err, sess.Close("completed")); err != nil {
		errorf(stderr, "mcp: could not seal the recording: %v", err)
	}
	errorf(stderr, "recorded %d MCP tool call(s) and %d other request(s) in %s", stats.ToolCalls, stats.Requests, sess.Dir())
	if stats.Dropped > 0 {
		errorf(stderr, "warning: %d MCP message(s) could not be recorded (marked as a gap)", stats.Dropped)
	}
}

// mcpStdio runs the server as a child, relaying stdin and stdout unchanged
// and cutting copies into messages for the recorder.
func mcpStdio(argv []string, sess *session.Session, rec *mcp.Recorder, stderr io.Writer) int {
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:gosec // running the user's server is the point
	cmd.Stderr = os.Stderr
	childIn, err := cmd.StdinPipe()
	if err != nil {
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	start := time.Now()
	if err := mcpStart(sess, "stdio", map[string]any{"command": scrub.Args(argv), "server": truncateID(filepath.Base(argv[0]))}); err != nil {
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	if err := cmd.Start(); err != nil {
		mcpFinish(sess, rec, 127, start, err.Error(), stderr)
		errorf(stderr, "mcp: start %s: %v", argv[0], err)
		return 127
	}
	stop := forwardSignals(cmd.Process)

	toServer := &mcp.LineSplitter{Dir: mcp.ClientToServer, Sink: rec.Submit, Clock: time.Now}
	toClient := &mcp.LineSplitter{Dir: mcp.ServerToClient, Sink: rec.Submit, Clock: time.Now}
	go func() {
		// When the client closes stdin, close the server's, as the client would.
		_, _ = io.Copy(childIn, io.TeeReader(os.Stdin, toServer))
		toServer.Flush()
		_ = childIn.Close()
	}()
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.Copy(os.Stdout, io.TeeReader(childOut, toClient))
		toClient.Flush()
	})
	wg.Wait() // the server's stdout ends when it exits
	waitErr := cmd.Wait()
	stop()
	code, detail := exitStatus(cmd.ProcessState, waitErr)
	mcpFinish(sess, rec, code, start, detail, stderr)
	return code
}

// mcpHTTP proxies a Streamable HTTP MCP server until interrupted.
func mcpHTTP(upstream *url.URL, listen string, sess *session.Session, rec *mcp.Recorder, stdout, stderr io.Writer) int {
	var secret [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	sec := hex.EncodeToString(secret[:])
	h, err := proxy.New(proxy.Options{
		Secret: sec,
		Single: &proxy.Route{Provider: "mcp", Upstream: upstream},
		Sink:   func(ex *proxy.Exchange) { submitExchange(rec, ex) },
	})
	if err != nil {
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", listen)
	if err != nil {
		errorf(stderr, "mcp: listen: %v", err)
		return exitUsage
	}
	start := time.Now()
	local := "http://" + l.Addr().String() + "/" + sec
	if err := mcpStart(sess, "http", map[string]any{"upstream": scrub.String(upstream.String()), "listen": l.Addr().String()}); err != nil {
		_ = l.Close()
		errorf(stderr, "mcp: %v", err)
		return exitUsage
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = srv.Serve(l) }()
	_, _ = fmt.Fprintf(stdout, "%s\n", local)
	errorf(stderr, "MCP proxy for %s is at the URL above. Give it to your MCP client in place of the server URL. Press Ctrl-C to stop and seal the recording.", scrub.String(upstream.String()))

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	<-ctx.Done()
	shut, cancelShut := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShut()
	if srv.Shutdown(shut) != nil {
		_ = srv.Close()
	}
	mcpFinish(sess, rec, 0, start, "", stderr)
	return exitOK
}

// submitExchange turns one HTTP exchange into MCP messages: the POST body
// (one message or a batch) and the reply (JSON or an SSE stream).
func submitExchange(rec *mcp.Recorder, ex *proxy.Exchange) {
	if len(ex.ReqBody) > 0 {
		rec.Submit(mcp.Message{Dir: mcp.ClientToServer, Raw: ex.ReqBody, Trunc: ex.ReqTrunc, At: ex.Start})
	}
	if len(ex.RespBody) == 0 {
		return
	}
	end := ex.Start.Add(ex.Duration)
	if strings.HasPrefix(ex.RespHeader.Get("Content-Type"), "text/event-stream") {
		for _, data := range mcp.SSEMessages(ex.RespBody) {
			rec.Submit(mcp.Message{Dir: mcp.ServerToClient, Raw: data, Trunc: ex.RespTrunc, At: end})
		}
		return
	}
	rec.Submit(mcp.Message{Dir: mcp.ServerToClient, Raw: ex.RespBody, Trunc: ex.RespTrunc, At: end})
}
