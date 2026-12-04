// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package forwarder

import (
	"context"
	"encoding/gob"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/nocfort-hq/pansophical/internal/proxy"
)

// Restart backoff (decision 0007).
const (
	readyTimeout   = 10 * time.Second
	firstBackoff   = 100 * time.Millisecond
	maxBackoff     = 5 * time.Second
	quickExit      = time.Second
	stableAfter    = 30 * time.Second
	stopWaitExtra  = 5 * time.Second
	listenLoopback = "127.0.0.1:0"
)

// Options configures a Supervisor.
type Options struct {
	// Command starts the child; it must run Serve with the configuration
	// read from stdin. Usually the pansophical binary with "forward".
	Command []string
	// Config is sent to every child. Inherited and Addrs are filled in.
	Config Config
	// Sink receives each exchange the child copied.
	Sink proxy.Sink
	// Lost records copies that were dropped or in flight when a child died.
	Lost func(start time.Time, n int64, reason string)
	// Warn prints a one-line warning for the user.
	Warn func(format string, a ...any)
	// Rebind makes children bind the ports themselves instead of
	// inheriting the sockets. Always true on Windows.
	Rebind bool
	// Healthy reports whether recording works; with Config.RequireRecord
	// its changes are passed to the child, which then refuses new calls.
	Healthy func() bool
	// Refused receives calls the child refused.
	Refused proxy.Sink
}

// healthPoll is how often Healthy is checked for changes.
const healthPoll = 50 * time.Millisecond

// Supervisor runs the forwarder child and restarts it when it dies.
type Supervisor struct {
	opts      Options
	listeners []net.Listener // held open across restarts unless Rebind
	addrs     []string       // main, ollama

	mu       sync.Mutex
	stopping bool
	child    *child
	pid      int
	restarts int
	stopped  chan struct{} // closed when Stop is called
	done     chan struct{} // closed when the restart loop has ended
}

type child struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	frames chan struct{} // closed when the frame reader has ended
	exited chan struct{} // closed when the process has been waited for
	err    error         // wait result, valid after exited
	ready  chan struct{}
}

// Start opens the ports, starts the first child and waits until it serves.
func Start(opts Options) (*Supervisor, error) {
	if len(opts.Command) == 0 || opts.Sink == nil || opts.Lost == nil {
		return nil, errors.New("forwarder: command, sink and lost are required")
	}
	if opts.Warn == nil {
		opts.Warn = func(string, ...any) {}
	}
	if runtime.GOOS == "windows" {
		opts.Rebind = true
	}
	s := &Supervisor{opts: opts, stopped: make(chan struct{}), done: make(chan struct{})}
	for range 2 {
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", listenLoopback)
		if err != nil {
			closeAll(s.listeners)
			return nil, fmt.Errorf("start proxy: %w", err)
		}
		s.listeners = append(s.listeners, l)
		s.addrs = append(s.addrs, l.Addr().String())
	}
	if opts.Rebind {
		closeAll(s.listeners) // the child binds the same ports
		s.listeners = nil
	}
	c, err := s.spawn()
	if err != nil {
		closeAll(s.listeners)
		return nil, err
	}
	select {
	case <-c.ready:
	case <-c.exited:
		closeAll(s.listeners)
		return nil, fmt.Errorf("start proxy: forwarder exited at start: %w", errOrStatus(c.err))
	case <-time.After(readyTimeout):
		_ = c.cmd.Process.Kill()
		<-c.exited
		closeAll(s.listeners)
		return nil, errors.New("start proxy: forwarder did not become ready")
	}
	go s.loop(c)
	return s, nil
}

// MainAddr and OllamaAddr are where the agent connects.
func (s *Supervisor) MainAddr() string   { return s.addrs[0] }
func (s *Supervisor) OllamaAddr() string { return s.addrs[1] }

// PID is the current child's process ID.
func (s *Supervisor) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pid
}

// Restarts counts children started after the first.
func (s *Supervisor) Restarts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restarts
}

// Stop tells the child to drain and exit, waits for its last copies and
// closes the ports.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		<-s.done
		return
	}
	s.stopping = true
	c := s.child
	close(s.stopped)
	s.mu.Unlock()
	if c != nil {
		_ = c.stdin.Close()
		select {
		case <-c.exited:
		case <-time.After(DrainTimeout + stopWaitExtra):
			_ = c.cmd.Process.Kill()
		}
	}
	<-s.done
	closeAll(s.listeners)
}

func (s *Supervisor) loop(c *child) {
	defer close(s.done)
	backoff := firstBackoff
	for {
		started := time.Now()
		<-c.exited
		<-c.frames
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if stopping {
			return
		}
		ran := time.Since(started)
		s.opts.Warn("the model proxy stopped (%v) and is being restarted; calls in progress were cut off", errOrStatus(c.err))
		if ran >= stableAfter {
			backoff = firstBackoff
		}
		if ran < quickExit {
			select {
			case <-time.After(backoff):
			case <-s.stopped:
				return
			}
			backoff = min(backoff*2, maxBackoff)
		}
		for {
			next, err := s.spawn()
			if err == nil {
				s.mu.Lock()
				s.restarts++
				s.mu.Unlock()
				c = next
				break
			}
			s.opts.Warn("could not restart the model proxy: %v", err)
			select {
			case <-time.After(backoff):
			case <-s.stopped:
				return
			}
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

// spawn starts one child and its frame reader.
func (s *Supervisor) spawn() (*child, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, errors.New("stopping")
	}
	cfg := s.opts.Config
	cfg.Inherited = !s.opts.Rebind
	cfg.Addrs = s.addrs
	line, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("forwarder config: %w", err)
	}
	cmd := exec.CommandContext(context.Background(), s.opts.Command[0], s.opts.Command[1:]...) //nolint:gosec // our own binary
	cmd.Stderr = os.Stderr
	if !s.opts.Rebind {
		files, err := listenerFiles(s.listeners)
		if err != nil {
			return nil, err
		}
		defer func() {
			for _, f := range files {
				_ = f.Close()
			}
		}()
		cmd.ExtraFiles = files
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("forwarder: %w", err)
	}
	// A pipe of our own rather than StdoutPipe: Wait closes StdoutPipe as
	// soon as the child exits, which could lose its last frames.
	stdout, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("forwarder: %w", err)
	}
	cmd.Stdout = pw
	err = cmd.Start()
	_ = pw.Close()
	if err != nil {
		_ = stdout.Close()
		_ = stdin.Close()
		return nil, fmt.Errorf("start forwarder: %w", err)
	}
	c := &child{cmd: cmd, stdin: stdin, frames: make(chan struct{}), exited: make(chan struct{}), ready: make(chan struct{})}
	s.child, s.pid = c, cmd.Process.Pid
	go func() {
		c.err = cmd.Wait()
		close(c.exited)
	}()
	go s.read(c, stdout, time.Now())
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("configure forwarder: %w", err)
	}
	if cfg.RequireRecord && s.opts.Healthy != nil {
		go s.passHealth(c)
	}
	return c, nil
}

// passHealth tells the child, on its stdin, whenever recording breaks or
// works again, until the child exits.
func (s *Supervisor) passHealth(c *child) {
	tick := time.NewTicker(healthPoll)
	defer tick.Stop()
	ok := true
	for {
		if now := s.opts.Healthy(); now != ok {
			ok = now
			msg := ControlUp
			if !ok {
				msg = ControlDown
			}
			if _, err := io.WriteString(c.stdin, msg+"\n"); err != nil {
				return // the child is stopping or gone
			}
		}
		select {
		case <-tick.C:
		case <-c.exited:
			return
		}
	}
}

// read turns the child's frames into exchanges and gaps. When the child
// dies, the requests it was serving are recorded as lost.
func (s *Supervisor) read(c *child, r io.ReadCloser, started time.Time) {
	defer close(c.frames)
	defer func() { _ = r.Close() }()
	dec := gob.NewDecoder(r)
	var inFlight int64
	readyOnce := sync.Once{}
	lastSeen := started
	for {
		var f Frame
		if err := dec.Decode(&f); err != nil {
			break
		}
		lastSeen = time.Now()
		inFlight = f.InFlight
		if f.Ready {
			readyOnce.Do(func() { close(c.ready) })
		}
		if f.Dropped > 0 {
			s.opts.Lost(lastSeen, f.Dropped, "forwarder queue full: model calls dropped")
		}
		if f.Ex != nil {
			s.opts.Sink(f.Ex)
		}
		if f.Refused != nil && s.opts.Refused != nil {
			s.opts.Refused(f.Refused)
		}
	}
	_, _ = io.Copy(io.Discard, r)
	<-c.exited
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if !stopping && inFlight > 0 {
		s.opts.Lost(lastSeen, inFlight, "forwarder restarted ("+errOrStatus(c.err).Error()+"): calls in progress were cut off")
	}
}

func errOrStatus(err error) error {
	if err == nil {
		return errors.New("exited")
	}
	return err
}
