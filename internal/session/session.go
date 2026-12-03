// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package session stores one recording on disk: a NOCFort ADR chain split
// into parts, plus content-addressed blobs for request and response bodies.
//
//	<out>/<YYYYMMDD-HHMMSS>-<8 hex>/
//	  part-0001.jsonl
//	  part-0002.jsonl        (after rotation)
//	  blobs/<sha256>.gz
package session

import (
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// ErrClosed is returned after Close.
var ErrClosed = errors.New("session: closed")

// Options configures a new session.
type Options struct {
	// Out is the folder that holds sessions.
	Out string
	// Signer signs every record.
	Signer adr.Signer
	// Producer is written to every record.
	Producer adr.Producer
	// RotateEvery starts a new part after this long (0 = never).
	RotateEvery time.Duration
	// RotateBytes starts a new part once the current one reaches this size (0 = never).
	RotateBytes int64
	// Clock defaults to time.Now; Rand defaults to crypto/rand.
	Clock func() time.Time
	Rand  io.Reader
}

// Session is an open recording. It is safe for concurrent use.
type Session struct {
	mu        sync.Mutex
	dir       string
	opts      Options
	part      int
	file      *os.File
	out       io.Writer
	size      int64
	w         *adr.Writer
	partStart time.Time
	closed    bool
}

// Create makes a new session folder under opts.Out and writes the chain's
// first record.
func Create(opts Options) (*Session, error) {
	if opts.Signer == nil || opts.Out == "" {
		return nil, errors.New("session: out folder and signer are required")
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Rand == nil {
		opts.Rand = rand.Reader
	}
	if err := os.MkdirAll(opts.Out, 0o700); err != nil {
		return nil, fmt.Errorf("session: create %s: %w", opts.Out, err)
	}
	var suffix [4]byte
	if _, err := io.ReadFull(opts.Rand, suffix[:]); err != nil {
		return nil, fmt.Errorf("session: random name: %w", err)
	}
	now := opts.Clock()
	name := now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(suffix[:])
	dir := filepath.Join(opts.Out, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("session: create %s: %w", dir, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "blobs"), 0o700); err != nil {
		return nil, fmt.Errorf("session: create blobs folder: %w", err)
	}
	s := &Session{dir: dir, opts: opts}
	if err := s.openPart(); err != nil {
		return nil, err
	}
	w, err := adr.NewWriter(s.out, opts.Signer, s.writerOptions())
	if err != nil {
		return nil, errors.Join(err, s.file.Close())
	}
	s.w = w
	return s, nil
}

// CheckWritable fails early when out cannot hold sessions.
func CheckWritable(out string) error {
	if err := os.MkdirAll(out, 0o700); err != nil {
		return fmt.Errorf("recordings folder %s: %w", out, err)
	}
	f, err := os.CreateTemp(out, ".write-check-*")
	if err != nil {
		return fmt.Errorf("recordings folder %s is not writable: %w", out, err)
	}
	name := f.Name()
	return errors.Join(f.Close(), os.Remove(name))
}

func (s *Session) writerOptions() adr.WriterOptions {
	return adr.WriterOptions{Producer: s.opts.Producer, Clock: s.opts.Clock, Rand: s.opts.Rand}
}

func (s *Session) openPart() error {
	s.part++
	p := filepath.Join(s.dir, PartName(s.part))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path built from our own session folder
	if err != nil {
		return fmt.Errorf("session: create %s: %w", p, err)
	}
	s.file = f
	// No buffering: the ADR writer makes one Write per record and does not
	// advance the chain when it fails, so a full disk loses records (later
	// reported as a gap) without breaking the chain.
	s.out = &countingWriter{w: f, n: &s.size}
	s.size = 0
	s.partStart = s.opts.Clock()
	return nil
}

// PartName is the file name of part n (1-based).
func PartName(n int) string { return fmt.Sprintf("part-%04d.jsonl", n) }

// Dir is the session folder.
func (s *Session) Dir() string { return s.dir }

// Append writes one event, rotating to a new part first when due, and
// returns the record written.
func (s *Session) Append(e adr.Event) (adr.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return adr.Record{}, ErrClosed
	}
	if err := s.rotateIfDue(); err != nil {
		return adr.Record{}, err
	}
	rec, err := s.w.Append(e)
	if err != nil {
		return adr.Record{}, fmt.Errorf("session: append: %w", err)
	}
	return rec, nil
}

// Gap records that recording was incomplete between start and end.
func (s *Session) Gap(start, end time.Time, dropped int64, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if _, err := s.w.Gap(start, end, dropped, reason); err != nil {
		return fmt.Errorf("session: gap: %w", err)
	}
	return nil
}

func (s *Session) rotateIfDue() error {
	due := (s.opts.RotateBytes > 0 && s.size >= s.opts.RotateBytes) ||
		(s.opts.RotateEvery > 0 && s.opts.Clock().Sub(s.partStart) >= s.opts.RotateEvery)
	if !due {
		return nil
	}
	state := s.w.State()
	if err := s.closeFile(); err != nil {
		return err
	}
	if err := s.openPart(); err != nil {
		return err
	}
	w, err := adr.ContinueWriter(s.out, s.opts.Signer, state, s.writerOptions())
	if err != nil {
		return fmt.Errorf("session: start part %d: %w", s.part, err)
	}
	s.w = w
	return nil
}

func (s *Session) closeFile() error {
	if err := s.file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("session: sync: %w", err), s.file.Close())
	}
	if err := s.file.Close(); err != nil {
		return fmt.Errorf("session: close part: %w", err)
	}
	return nil
}

// Close seals the chain with reason and closes the current part.
func (s *Session) Close(reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.closed = true
	_, sealErr := s.w.Seal(reason)
	if sealErr != nil {
		sealErr = fmt.Errorf("session: seal: %w", sealErr)
	}
	return errors.Join(sealErr, s.closeFile())
}

// PutBlob stores data under its SHA-256 and returns the NOCFort ADR blob
// reference. Storing the same bytes twice writes them once.
func (s *Session) PutBlob(role, mediaType string, data []byte) (adr.Blob, error) {
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	ref := adr.Blob{Role: role, Hash: "sha256:" + hexSum, Size: int64(len(data)), MediaType: mediaType}
	final := filepath.Join(s.dir, "blobs", hexSum+".gz")
	if _, err := os.Stat(final); err == nil {
		return ref, nil
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, "blobs"), ".tmp-*")
	if err != nil {
		return adr.Blob{}, fmt.Errorf("session: blob: %w", err)
	}
	zw := gzip.NewWriter(tmp)
	_, werr := zw.Write(data)
	werr = errors.Join(werr, zw.Close(), tmp.Close())
	if werr != nil {
		return adr.Blob{}, errors.Join(fmt.Errorf("session: write blob: %w", werr), os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return adr.Blob{}, errors.Join(fmt.Errorf("session: store blob: %w", err), os.Remove(tmp.Name()))
	}
	return ref, nil
}

type countingWriter struct {
	w io.Writer
	n *int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	*c.n += int64(n)
	if err != nil {
		return n, fmt.Errorf("write: %w", err)
	}
	return n, nil
}
