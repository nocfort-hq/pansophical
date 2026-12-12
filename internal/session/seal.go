// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// TypeRecovered is the record a sealer writes before closing a chain whose
// writer died (decision note 0010).
const TypeRecovered = "pansophical.recovered"

// ErrNoLock means a session has no lock file and no closing record: it
// was written before session locks existed, or on a file system without
// locks, so nothing shows that its writer is gone. Seal it only with
// SealOptions.Force, after checking that nothing still writes to it.
var ErrNoLock = errors.New("session has no lock file, so it may still be recording")

// SealOptions configures Seal.
type SealOptions struct {
	// Signer signs the records the sealer adds. It may differ from the key
	// that wrote the session; the new part declares it.
	Signer   adr.Signer
	Producer adr.Producer
	// Decrypt opens an encrypted session. Without it, an encrypted session
	// fails with ErrNeedKey.
	Decrypt *vault.PrivateKey
	// Keys are more recording keys to try: each session is opened with
	// the one it names (rotated keys, decision note 0012). Decrypt, when
	// set, comes first.
	Keys []*vault.PrivateKey
	// Force seals a session that has no lock file.
	Force bool
	// Clock defaults to time.Now.
	Clock func() time.Time
}

// SealResult says what Seal did.
type SealResult struct {
	// AlreadySealed: the chain was already closed; nothing was written.
	AlreadySealed bool
	// LastSeq is the last complete record before the sealer's records.
	LastSeq int64
	// TornBytes is the number of bytes after the last complete record that
	// do not form a record (a write cut short by the crash).
	TornBytes int64
	// Part is the file the sealer wrote.
	Part string
}

// Seal closes the chain of a session whose writer died. It never changes
// existing bytes: it adds a part that continues the chain from the last
// complete record, with a pansophical.recovered record and an
// adr.chain.end record with reason ended_unexpectedly, then removes the
// lock file. It returns ErrLive when another process holds the lock.
func Seal(dir string, opts SealOptions) (SealResult, error) {
	if opts.Signer == nil {
		return SealResult{}, errors.New("seal: a signing key is required")
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	l, err := openLock(dir)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		l = nil
	default:
		return SealResult{}, err
	}
	res, err := seal(dir, l != nil, opts)
	if err != nil {
		// Keep the lock file: the session still needs sealing.
		return res, errors.Join(err, l.release(false))
	}
	return res, l.release(true)
}

func seal(dir string, locked bool, opts SealOptions) (SealResult, error) {
	keyID, _, _ := IsEncrypted(dir)
	r, err := Open(dir, vault.Pick(append([]*vault.PrivateKey{opts.Decrypt}, opts.Keys...), keyID))
	if err != nil {
		return SealResult{}, err
	}
	datas, _, err := r.readAll()
	if err != nil {
		return SealResult{}, err
	}
	state, sealed, err := chainTail(datas)
	if err != nil {
		return SealResult{}, fmt.Errorf("seal %s: %w", filepath.Base(dir), err)
	}
	res := SealResult{AlreadySealed: sealed, LastSeq: state.NextSeq - 1}
	if sealed {
		return res, nil
	}
	if !locked && !opts.Force {
		return res, ErrNoLock
	}
	if res.TornBytes, err = r.tornBytes(datas); err != nil {
		return res, err
	}
	res.Part, err = r.appendSeal(state, res, opts)
	return res, err
}

// chainTail returns the state to continue the chain from its last
// complete record, and whether the chain is already closed.
func chainTail(datas [][]byte) (adr.ChainState, bool, error) {
	var last *adr.Record
	var part int64
	sealed := false
	eachRecord(datas, func(rec adr.Record) bool {
		switch rec.Type {
		case adr.TypeChainPart:
			var b struct {
				Part int64 `json:"part"`
			}
			if json.Unmarshal(rec.Body, &b) == nil {
				part = b.Part
			}
		case adr.TypeChainEnd:
			sealed = true
		}
		last = &rec
		return true
	})
	if last == nil {
		return adr.ChainState{}, false, errors.New("no complete record to continue from")
	}
	return adr.ChainState{ChainID: last.ChainID, NextSeq: last.Seq + 1, LastHash: last.Hash, Part: part, Version: last.V}, sealed, nil
}

// tornBytes counts the bytes at the end of the last part that do not form
// a record: a torn line (plain) or a torn frame (encrypted).
func (r *Recording) tornBytes(datas [][]byte) (int64, error) {
	i := len(r.parts) - 1
	if r.sk == nil {
		d := datas[i]
		tail := d[bytes.LastIndexByte(d, '\n')+1:]
		if len(tail) == 0 || jsontext.Value(tail).IsValid() {
			return 0, nil
		}
		return int64(len(tail)), nil
	}
	_, err := r.ReadPart(i)
	var fe *vault.FrameError
	if !errors.As(err, &fe) || !fe.Torn {
		return 0, nil
	}
	st, err := os.Stat(r.parts[i])
	if err != nil {
		return 0, fmt.Errorf("seal: %w", err)
	}
	return st.Size() - fe.Offset, nil
}

// appendSeal writes the sealer's part and returns its file name.
func (r *Recording) appendSeal(state adr.ChainState, res SealResult, opts SealOptions) (string, error) {
	name := PartName(len(r.parts) + 1)
	if r.sk != nil {
		name = EncPartName(len(r.parts) + 1)
	}
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return "", fmt.Errorf("seal: %w", err)
	}
	defer func() { _ = root.Close() }()
	// The part is written under a temporary name and renamed into place once
	// it is complete and on disk. A sealer killed half way (an out-of-memory
	// kill, a power cut) then leaves no part at all, never half of one: a
	// part cut off in its header or first records would show as damage in
	// every later verify, and sealing again would not repair it (decision
	// note 0018). The caller holds the session lock, so a leftover temporary
	// file is a dead sealer's and is replaced.
	tmp := name + ".sealing"
	if err := root.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("seal: remove the leftover %s: %w", tmp, err)
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("seal: create %s: %w", tmp, err)
	}
	var out io.Writer = f
	if r.sk != nil {
		pw, err := vault.NewPartWriter(f, r.sk, name)
		if err != nil {
			return "", errors.Join(fmt.Errorf("seal: %w", err), f.Close(), root.Remove(tmp))
		}
		out = pw
	}
	wopts := adr.WriterOptions{Producer: opts.Producer, Clock: opts.Clock}
	err = func() error {
		w, err := adr.ContinueWriter(out, opts.Signer, state, wopts)
		if err != nil {
			return fmt.Errorf("continue chain: %w", err)
		}
		if _, err := w.Append(adr.Event{Type: TypeRecovered, Body: map[string]any{
			"last_seq":       res.LastSeq,
			"torn_bytes":     res.TornBytes,
			"found":          opts.Clock().UTC().Format(time.RFC3339Nano),
			"sealer_version": opts.Producer.Version,
		}}); err != nil {
			return fmt.Errorf("recovered record: %w", err)
		}
		if _, err := w.Seal(adr.EndEndedUnexpectedly); err != nil {
			return fmt.Errorf("closing record: %w", err)
		}
		return nil
	}()
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		// Nothing was moved into place: the next attempt starts again from
		// the last complete record.
		return "", errors.Join(fmt.Errorf("seal: write %s: %w", name, err), root.Remove(tmp))
	}
	if err := root.Rename(tmp, name); err != nil {
		return "", errors.Join(fmt.Errorf("seal: move %s into place: %w", name, err), root.Remove(tmp))
	}
	return name, nil
}

// SealAbandoned seals the sessions in out whose writer died, newest first:
// at most maxSessions folders are looked at, and no new seal starts after
// the deadline. A session whose lock is held is live or being sealed by
// another process and is skipped. report is called for each session
// sealed or that could not be sealed.
func SealAbandoned(out string, opts SealOptions, maxSessions int, deadline time.Time, report func(name string, res SealResult, err error)) {
	entries, err := os.ReadDir(out)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && sessionNameRe.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	slices.Reverse(names)
	if len(names) > maxSessions {
		names = names[:maxSessions]
	}
	for _, name := range names {
		if time.Now().After(deadline) {
			return
		}
		dir := filepath.Join(out, name)
		if _, err := os.Stat(filepath.Join(dir, LockFile)); err != nil {
			continue
		}
		res, err := Seal(dir, opts)
		if errors.Is(err, ErrLive) {
			continue
		}
		report(name, res, err)
	}
}
