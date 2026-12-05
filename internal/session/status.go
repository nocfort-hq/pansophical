// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// StatusFile is the small file a running session rewrites every couple of
// seconds with counts only, for `pansophical status` (decision note 0013).
// It holds no content and is removed when the session closes cleanly.
const StatusFile = "status.json"

// StatusVersion is the version of the StatusFile format.
const StatusVersion = 1

// DefaultStatusEvery is how often a running session rewrites StatusFile.
const DefaultStatusEvery = 2 * time.Second

// Status is the content of StatusFile.
type Status struct {
	Version    int       `json:"status"`
	Session    string    `json:"session"`
	Mode       string    `json:"mode"`
	Agent      string    `json:"agent,omitempty"`
	Command    string    `json:"command,omitempty"`
	PID        int       `json:"pid"`
	Listen     string    `json:"listen,omitempty"`
	Started    time.Time `json:"started"`
	Updated    time.Time `json:"updated"`
	Records    int64     `json:"records"`
	Bytes      int64     `json:"bytes"`
	QueueUsed  int64     `json:"queue_used"`
	QueueLimit int64     `json:"queue_limit"`
	Dropped    int64     `json:"dropped"`
	Encrypted  bool      `json:"encrypted"`
}

// StatusProbe returns the recorder's queue fill and the copies lost so far.
type StatusProbe func() (queueUsed, queueLimit, dropped int64)

type statusWriter struct {
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// StartStatus starts rewriting StatusFile every `every` (DefaultStatusEvery
// when 0) from base, the session's own counts and probe. Close stops it and
// removes the file. Calling it twice replaces nothing: the second call is
// ignored.
func (s *Session) StartStatus(base Status, probe StatusProbe, every time.Duration) {
	if every <= 0 {
		every = DefaultStatusEvery
	}
	s.mu.Lock()
	if s.closed || s.status != nil {
		s.mu.Unlock()
		return
	}
	sw := &statusWriter{stop: make(chan struct{}), done: make(chan struct{})}
	s.status = sw
	s.mu.Unlock()

	base.Version = StatusVersion
	base.Session = filepath.Base(s.dir)
	if base.PID == 0 {
		base.PID = os.Getpid()
	}
	if base.Started.IsZero() {
		base.Started = s.opts.Clock().UTC()
	}
	_, base.Encrypted = s.Encrypted()
	write := func() {
		st := base
		st.Updated = s.opts.Clock().UTC()
		st.Records, st.Bytes = s.Counts()
		if probe != nil {
			st.QueueUsed, st.QueueLimit, st.Dropped = probe()
		}
		_ = writeStatus(s.dir, st) // best effort: status never affects recording
	}
	write()
	go func() {
		defer close(sw.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-sw.stop:
				return
			case <-t.C:
				write()
			}
		}
	}()
}

// close stops the status writer, if any, and removes StatusFile.
func (sw *statusWriter) close(dir string) {
	if sw == nil {
		return
	}
	sw.once.Do(func() { close(sw.stop) })
	<-sw.done
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	_ = root.Remove(StatusFile)
	_ = root.Close()
}

// writeStatus writes st to dir's StatusFile through a temporary file and a
// rename, so a reader never sees half a file.
func writeStatus(dir string, st Status) error {
	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	defer func() { _ = root.Close() }()
	tmp := ".status.json.tmp"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	_, werr := f.Write(data)
	if werr = errors.Join(werr, f.Close()); werr != nil {
		return errors.Join(fmt.Errorf("status: %w", werr), root.Remove(tmp))
	}
	if err := root.Rename(tmp, StatusFile); err != nil {
		return errors.Join(fmt.Errorf("status: %w", err), root.Remove(tmp))
	}
	return nil
}

// ReadStatus reads dir's StatusFile. It returns an error wrapping
// os.ErrNotExist when there is none.
func ReadStatus(dir string) (Status, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Status{}, fmt.Errorf("status: %w", err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(StatusFile)
	if err != nil {
		return Status{}, fmt.Errorf("status: %w", err)
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		return Status{}, fmt.Errorf("status: %s: %w", StatusFile, err)
	}
	if st.Version != StatusVersion {
		return Status{}, fmt.Errorf("status: %s has version %d, want %d", StatusFile, st.Version, StatusVersion)
	}
	return st, nil
}

// LiveState is how a session folder looks to `pansophical status`.
type LiveState int

const (
	// Done: no lock file, so the session was sealed or never locked.
	Done LiveState = iota
	// Running: a process holds the session's lock.
	Running
	// Stopped: the lock file is there but nobody holds it, so the writer
	// died before sealing.
	Stopped
)

// State reports whether dir's session is running, stopped without being
// sealed, or done. It never takes a lock it keeps.
func State(dir string) LiveState {
	l, err := openLock(dir)
	switch {
	case err == nil:
		_ = l.release(false)
		return Stopped
	case errors.Is(err, ErrLive):
		return Running
	default:
		return Done
	}
}

// Live is one session that is running or stopped without being sealed.
type Live struct {
	Name   string
	Dir    string
	State  LiveState
	Status Status
	// HasStatus is false when the session has no StatusFile (an older
	// writer, or the first write has not happened yet).
	HasStatus bool
}

// ListLive returns the sessions under out that are running or stopped
// without being sealed, newest first. Sealed sessions are left out.
func ListLive(out string) ([]Live, error) {
	entries, err := os.ReadDir(out)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", out, err)
	}
	var live []Live
	for _, e := range entries {
		if !e.IsDir() || !sessionNameRe.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(out, e.Name())
		state := State(dir)
		if state == Done {
			continue
		}
		l := Live{Name: e.Name(), Dir: dir, State: state}
		if st, err := ReadStatus(dir); err == nil {
			l.Status, l.HasStatus = st, true
		}
		live = append(live, l)
	}
	sort.Slice(live, func(i, j int) bool { return live[i].Name > live[j].Name })
	return live, nil
}
