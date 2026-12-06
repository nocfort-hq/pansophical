// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package session stores one recording on disk: a NOCFort ADR chain split
// into parts, plus content-addressed blobs for request and response bodies.
//
//	<out>/<YYYYMMDD-HHMMSS>-<8 hex>/
//	  part-0001.jsonl
//	  part-0002.jsonl        (after rotation)
//	  blobs/<sha256>.gz
//	  session.lock           (while the session is open, decision note 0010)
//
// An encrypted session (decision note 0008) holds instead:
//
//	session.key.enc        recording key ID, session nonce, sealed naming key
//	part-0001.jsonl.enc
//	blobs/<HMAC of sha256>.gz.enc
package session

import (
	"bytes"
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
	"sync/atomic"
	"time"

	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// SessionKeyFile is the file in an encrypted session folder that holds its
// session key, sealed to the recording key.
const SessionKeyFile = "session.key.enc"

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
	// EncryptTo, when set, encrypts every part and blob to this recording
	// key. Only the public key is needed to write.
	EncryptTo *vault.PublicKey
	// WrapPart, when set, wraps the writes to each part file. Tests use it
	// to stand in for a full or slow disk (decision note 0010).
	WrapPart func(io.Writer) io.Writer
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
	sk        *vault.SessionKey
	pw        *vault.PartWriter
	plain     *plainWriter
	out       io.Writer
	size      int64
	w         *adr.Writer
	partStart time.Time
	closed    bool
	lock      *sessionLock
	lockErr   error
	status    *statusWriter
	// records and written count what the session wrote, for StatusFile.
	records atomic.Int64
	written atomic.Int64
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
	// Without a lock (some network file systems) the session still runs,
	// but it can never be sealed automatically after a crash.
	s.lock, s.lockErr = createLock(dir, opts.Producer.Version)
	if err := s.start(); err != nil {
		return nil, errors.Join(err, s.lock.release(true))
	}
	return s, nil
}

func (s *Session) start() error {
	if s.opts.EncryptTo != nil {
		sk, file, err := vault.NewSessionKey(s.opts.EncryptTo)
		if err != nil {
			return fmt.Errorf("session: %w", err)
		}
		if err := writeNewFile(filepath.Join(s.dir, SessionKeyFile), file); err != nil {
			return err
		}
		s.sk = sk
	}
	if err := s.openPart(); err != nil {
		return err
	}
	w, err := adr.NewWriter(s.out, s.opts.Signer, s.writerOptions())
	if err != nil {
		return errors.Join(err, s.file.Close())
	}
	s.w = w
	return nil
}

// LockError is why the session could not take its lock, or nil. A session
// without a lock is never sealed automatically after a crash.
func (s *Session) LockError() error { return s.lockErr }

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

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path built from our own session folder
	if err != nil {
		return fmt.Errorf("session: create %s: %w", path, err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		return fmt.Errorf("session: write %s: %w", path, err)
	}
	return nil
}

// Encrypted reports whether the session is encrypted, and to which
// recording key.
func (s *Session) Encrypted() (keyID string, ok bool) {
	if s.sk == nil {
		return "", false
	}
	return s.sk.KeyID(), true
}

func (s *Session) partName(n int) string {
	if s.sk != nil {
		return EncPartName(n)
	}
	return PartName(n)
}

// openPart creates the next part file. On failure no part is open and the
// part number is unchanged, so the next attempt reuses it.
func (s *Session) openPart() error {
	p := filepath.Join(s.dir, s.partName(s.part+1))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path built from our own session folder
	if err != nil {
		return fmt.Errorf("session: create %s: %w", p, err)
	}
	// No buffering: the ADR writer makes one Write per record and does not
	// advance the chain when it fails, so a full disk loses records (later
	// reported as a gap) without breaking the chain. After a failed write
	// the part is retired and the next record starts a new part
	// (rotateIfDue): a write that stopped halfway leaves torn bytes at the
	// end of the part, and nothing may follow them on the same line.
	// Encrypted, each record is one frame and the vault's PartWriter
	// retires itself; plain, plainWriter does the same.
	var dst vault.File = f
	if s.opts.WrapPart != nil {
		dst = wrappedFile{Writer: s.opts.WrapPart(f), f: f}
	}
	var w io.Writer
	if s.sk == nil {
		s.plain = &plainWriter{w: dst}
		w = s.plain
	} else {
		pw, err := vault.NewPartWriter(dst, s.sk, filepath.Base(p))
		if err != nil {
			return errors.Join(fmt.Errorf("session: %w", err), f.Close(), os.Remove(p))
		}
		s.pw, w = pw, pw
	}
	s.part++
	s.file = f
	s.out = &countingWriter{w: w, n: &s.size, total: &s.written}
	s.size = 0
	s.partStart = s.opts.Clock()
	return nil
}

// PartName is the file name of part n (1-based).
func PartName(n int) string { return fmt.Sprintf("part-%04d.jsonl", n) }

// EncPartName is the file name of encrypted part n (1-based).
func EncPartName(n int) string { return PartName(n) + ".enc" }

// Dir is the session folder.
func (s *Session) Dir() string { return s.dir }

// Counts returns the records this session wrote and the bytes it wrote to
// parts and blobs. Safe to call at any time.
func (s *Session) Counts() (records, bytes int64) {
	return s.records.Load(), s.written.Load()
}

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
	s.records.Add(1)
	return rec, nil
}

// Gap records that recording was incomplete between start and end.
func (s *Session) Gap(start, end time.Time, dropped int64, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if err := s.rotateIfDue(); err != nil {
		return err
	}
	if _, err := s.w.Gap(start, end, dropped, reason); err != nil {
		return fmt.Errorf("session: gap: %w", err)
	}
	s.records.Add(1)
	return nil
}

// needsPart reports that no part can take records: none is open (an
// earlier rotation failed) or the part was retired after a failed write.
func (s *Session) needsPart() bool {
	return s.file == nil || (s.pw != nil && s.pw.Broken()) || (s.plain != nil && s.plain.broken)
}

// rotateIfDue starts a new part when one is due or needed. If that fails,
// the chain state is kept and the next call tries again.
func (s *Session) rotateIfDue() error {
	if s.opts.RotateEvery > 0 {
		// A clock that went back (an error corrected after it ran years
		// ahead) would otherwise hold rotation off until it passed the old
		// time again: count from the corrected time. With time.Now the
		// monotonic reading already prevents this; a clock without one does not.
		if now := s.opts.Clock(); now.Before(s.partStart) {
			s.partStart = now
		}
	}
	due := s.needsPart() ||
		(s.opts.RotateBytes > 0 && s.size >= s.opts.RotateBytes) ||
		(s.opts.RotateEvery > 0 && s.opts.Clock().Sub(s.partStart) >= s.opts.RotateEvery)
	if !due {
		return nil
	}
	state := s.w.State()
	retired := (s.pw != nil && s.pw.Broken()) || (s.plain != nil && s.plain.broken)
	if err := s.closeFile(); err != nil && !retired {
		// A retired part already failed; its close error adds nothing, and
		// returning it would stop the session from recovering.
		return err
	}
	if err := s.openPart(); err != nil {
		return err
	}
	w, err := adr.ContinueWriter(s.out, s.opts.Signer, state, s.writerOptions())
	if err != nil {
		// Not even the part_start record fits (a full disk): drop the new
		// file so a later attempt reuses its number instead of leaving a
		// trail of empty parts.
		name := s.file.Name()
		s.part--
		return errors.Join(fmt.Errorf("session: start part %d: %w", s.part+1, err), s.closeFile(), os.Remove(name))
	}
	s.w = w
	return nil
}

// closeFile closes the open part, if any. Afterwards no part is open.
func (s *Session) closeFile() error {
	f := s.file
	if f == nil {
		return nil
	}
	s.file, s.pw, s.plain, s.out = nil, nil, nil, nil
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("session: sync: %w", err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("session: close part: %w", err)
	}
	return nil
}

// Close seals the chain with reason, closes the current part and removes
// the lock file. If sealing fails, the lock file stays, so the next start
// seals the session as ended unexpectedly.
func (s *Session) Close(reason string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	s.closed = true
	sw := s.status
	s.mu.Unlock()
	// Stop the status writer before sealing; it never takes s.mu while
	// writing, but its last counts are of no use once the session ends.
	sw.close(s.dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	var sealErr error
	if s.needsPart() {
		sealErr = s.rotateIfDue()
	}
	if sealErr == nil {
		_, sealErr = s.w.Seal(reason)
	}
	if sealErr != nil {
		sealErr = fmt.Errorf("session: seal: %w", sealErr)
	}
	err := errors.Join(sealErr, s.closeFile())
	return errors.Join(err, s.lock.release(err == nil))
}

// PutBlob stores data under its SHA-256 and returns the NOCFort ADR blob
// reference. Storing the same bytes twice writes them once.
func (s *Session) PutBlob(role, mediaType string, data []byte) (adr.Blob, error) {
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	ref := adr.Blob{Role: role, Hash: "sha256:" + hexSum, Size: int64(len(data)), MediaType: mediaType}
	final := filepath.Join(s.dir, "blobs", hexSum+".gz")
	if s.sk != nil {
		final = filepath.Join(s.dir, "blobs", s.sk.BlobName(hexSum)+".gz.enc")
	}
	if _, err := os.Stat(final); err == nil {
		return ref, nil
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, werr := zw.Write(data)
	if werr = errors.Join(werr, zw.Close()); werr != nil {
		return adr.Blob{}, fmt.Errorf("session: compress blob: %w", werr)
	}
	stored := gz.Bytes()
	if s.sk != nil {
		var err error
		if stored, err = s.sk.SealBlob(hexSum, stored); err != nil {
			return adr.Blob{}, fmt.Errorf("session: %w", err)
		}
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, "blobs"), ".tmp-*")
	if err != nil {
		return adr.Blob{}, fmt.Errorf("session: blob: %w", err)
	}
	_, werr = tmp.Write(stored)
	werr = errors.Join(werr, tmp.Close())
	if werr != nil {
		return adr.Blob{}, errors.Join(fmt.Errorf("session: write blob: %w", werr), os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return adr.Blob{}, errors.Join(fmt.Errorf("session: store blob: %w", err), os.Remove(tmp.Name()))
	}
	s.written.Add(int64(len(stored)))
	return ref, nil
}

// wrappedFile is a part file whose writes go through Options.WrapPart.
type wrappedFile struct {
	io.Writer
	f *os.File
}

func (w wrappedFile) Truncate(size int64) error {
	return w.f.Truncate(size) //nolint:wrapcheck // the vault adds context
}

type countingWriter struct {
	w     io.Writer
	n     *int64
	total *atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	*c.n += int64(n)
	if c.total != nil {
		c.total.Add(int64(n))
	}
	if err != nil {
		return n, fmt.Errorf("write: %w", err)
	}
	return n, nil
}

// errRetired is returned by a part writer after an earlier write failed.
var errRetired = errors.New("part retired after a failed write")

// plainWriter writes a plain part and refuses every write after one fails,
// so a record is never appended after torn bytes.
type plainWriter struct {
	w      io.Writer
	broken bool
}

func (p *plainWriter) Write(b []byte) (int, error) {
	if p.broken {
		return 0, errRetired
	}
	n, err := p.w.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		p.broken = true
		return n, err
	}
	return n, nil
}
