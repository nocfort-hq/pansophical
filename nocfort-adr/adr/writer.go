// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// ErrSealed is returned when appending to a chain that has been sealed.
var ErrSealed = errors.New("adr: chain is sealed")

// WriterOptions configures a Writer.
type WriterOptions struct {
	// Producer is written to every record. Name and Version are required.
	Producer Producer
	// ChainID is the chain ID for a new chain. Empty means a new UUIDv7.
	ChainID string
	// Clock returns the current time. Defaults to time.Now.
	Clock func() time.Time
	// Rand supplies random bits for record IDs. Defaults to crypto/rand.
	Rand io.Reader
	// FormatVersion is the format version to write: Version (0.1) or
	// VersionV02 (0.2). Empty means Version for a new chain, and the chain's
	// own version for ContinueWriter. Only 0.2 chains can carry Links,
	// Delegation, Repro and erasure records. Verifiers released before
	// Pansophical v0.2.0 reject 0.2 chains.
	FormatVersion string
}

// ChainState is what a new part needs to continue a chain.
type ChainState struct {
	ChainID  string
	NextSeq  int64
	LastHash string
	Part     int64 // part number of the part being written (0 for the first)
	// Version is the chain's format version. Empty means Version (0.1).
	Version string
}

// Event is what callers append. Envelope fields are filled in by the Writer.
type Event struct {
	// Type is the dot-namespaced record type, for example
	// "pansophical.model_call". Types starting with "adr." are reserved.
	Type        string
	Actor       *Actor
	OnBehalfOf  *Identity
	Tenant      *Tenant
	Action      *Action
	Decision    *Decision
	Context     []ContextItem
	Blobs       []Blob
	PII         []PIILabel
	Correlation *Correlation
	// Links, Delegation and Repro are 0.2 members; appending them to a 0.1
	// chain is an error.
	Links      []Link
	Delegation []Delegate
	Repro      *Repro
	// Body is producer-defined content: any value that marshals to a JSON
	// object. Numbers must be integers within ±(2^53-1); write fractions as
	// strings.
	Body any
}

// Writer appends signed, chained records to an io.Writer, one line each.
// It is safe for concurrent use.
type Writer struct {
	mu     sync.Mutex
	out    io.Writer
	signer Signer
	opts   WriterOptions
	state  ChainState
	sealed bool
}

// NewWriter starts a new chain and writes its adr.chain.start record.
func NewWriter(out io.Writer, signer Signer, opts WriterOptions) (*Writer, error) {
	w, err := newWriter(out, signer, opts)
	if err != nil {
		return nil, err
	}
	chainID := opts.ChainID
	if chainID == "" {
		chainID, err = newUUIDv7(w.opts.Clock(), w.opts.Rand)
		if err != nil {
			return nil, err
		}
	}
	if !chainIDRe.MatchString(chainID) {
		return nil, fmt.Errorf("adr: chain ID %q must be 1-64 characters from [A-Za-z0-9._:-]", chainID)
	}
	w.state = ChainState{ChainID: chainID, NextSeq: 0, LastHash: ZeroHash, Version: w.version()}
	if _, err := w.appendLocked(Event{Type: TypeChainStart, Body: chainStartBody{Keys: w.keys()}}); err != nil {
		return nil, err
	}
	return w, nil
}

// ContinueWriter starts the next part of an existing chain (for rotation)
// and writes its adr.chain.part record. state is the previous Writer's State().
func ContinueWriter(out io.Writer, signer Signer, state ChainState, opts WriterOptions) (*Writer, error) {
	w, err := newWriter(out, signer, opts)
	if err != nil {
		return nil, err
	}
	if !chainIDRe.MatchString(state.ChainID) || !hashRe.MatchString(state.LastHash) || state.NextSeq < 1 {
		return nil, errors.New("adr: invalid chain state to continue from")
	}
	chainVer := cmpOr(state.Version, Version)
	if !knownVersion(chainVer) {
		return nil, fmt.Errorf("adr: chain format version %q is not one this package writes", state.Version)
	}
	if opts.FormatVersion != "" && opts.FormatVersion != chainVer {
		return nil, fmt.Errorf("adr: chain is %s, cannot continue it as %s (a chain never mixes versions)", chainVer, opts.FormatVersion)
	}
	w.opts.FormatVersion = chainVer
	w.state = state
	w.state.Version = chainVer
	w.state.Part++
	body := chainPartBody{Part: w.state.Part, Keys: w.keys()}
	if _, err := w.appendLocked(Event{Type: TypeChainPart, Body: body}); err != nil {
		return nil, err
	}
	return w, nil
}

func newWriter(out io.Writer, signer Signer, opts WriterOptions) (*Writer, error) {
	if out == nil || signer == nil {
		return nil, errors.New("adr: writer needs an output and a signer")
	}
	if alg := signer.Alg(); (alg != AlgEd25519 && alg != AlgHybrid) || signer.PublicKey().Alg() != alg {
		return nil, fmt.Errorf("adr: unsupported signature algorithm %q", signer.Alg())
	}
	if opts.Producer.Name == "" || opts.Producer.Version == "" {
		return nil, errors.New("adr: producer name and version are required")
	}
	if opts.FormatVersion != "" && !knownVersion(opts.FormatVersion) {
		return nil, fmt.Errorf("adr: unknown format version %q (want %q or %q)", opts.FormatVersion, Version, VersionV02)
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Rand == nil {
		opts.Rand = rand.Reader
	}
	return &Writer{out: out, signer: signer, opts: opts}, nil
}

// version is the format version this writer emits.
func (w *Writer) version() string { return cmpOr(w.opts.FormatVersion, Version) }

func (w *Writer) keys() []KeyInfo {
	return []KeyInfo{{KID: w.signer.KeyID(), Alg: w.signer.Alg(), PublicKey: w.signer.PublicKey().encode()}}
}

// Append writes one record for e and returns it.
func (w *Writer) Append(e Event) (Record, error) {
	if strings.HasPrefix(e.Type, "adr.") {
		return Record{}, fmt.Errorf("adr: record type %q is reserved", e.Type)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendLocked(e)
}

// Gap records that recording was incomplete between start and end.
func (w *Writer) Gap(start, end time.Time, dropped int64, reason string) (Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendLocked(Event{Type: TypeGap, Body: GapBody{
		Start:   formatTS(start),
		End:     formatTS(end),
		Dropped: dropped,
		Reason:  reason,
	}})
}

// Erasure records that data kept outside the chain was deleted. It needs a
// 0.2 chain (WriterOptions.FormatVersion = VersionV02); on 0.1 it returns an
// error.
func (w *Writer) Erasure(b ErasureBody) (Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendLocked(Event{Type: TypeErasure, Body: b})
}

// Seal writes the adr.chain.end record. No records can follow it.
func (w *Writer) Seal(reason string) (Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendLocked(Event{Type: TypeChainEnd, Body: chainEndBody{Records: w.state.NextSeq + 1, Reason: reason}})
}

// State returns what ContinueWriter needs to start the next part.
func (w *Writer) State() ChainState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

func (w *Writer) appendLocked(e Event) (Record, error) {
	if w.sealed {
		return Record{}, ErrSealed
	}
	ver := w.version()
	if ver == Version && (len(e.Links) > 0 || len(e.Delegation) > 0 || e.Repro != nil || e.Type == TypeErasure) {
		return Record{}, errors.New("adr: links, delegation, repro and erasure need format 0.2 (set WriterOptions.FormatVersion to VersionV02)")
	}
	now := w.opts.Clock()
	id, err := newUUIDv7(now, w.opts.Rand)
	if err != nil {
		return Record{}, err
	}
	rec := Record{
		V:           ver,
		ID:          id,
		ChainID:     w.state.ChainID,
		Seq:         w.state.NextSeq,
		TS:          formatTS(now),
		Type:        e.Type,
		Producer:    w.opts.Producer,
		Actor:       e.Actor,
		OnBehalfOf:  e.OnBehalfOf,
		Tenant:      e.Tenant,
		Action:      e.Action,
		Decision:    e.Decision,
		Context:     e.Context,
		Blobs:       e.Blobs,
		PII:         e.PII,
		Correlation: e.Correlation,
		Links:       e.Links,
		Delegation:  e.Delegation,
		Repro:       e.Repro,
		PrevHash:    w.state.LastHash,
		Alg:         w.signer.Alg(),
		KID:         w.signer.KeyID(),
	}
	if e.Body != nil {
		b, err := json.Marshal(e.Body, json.Deterministic(true))
		if err != nil {
			return Record{}, fmt.Errorf("adr: encode body: %w", err)
		}
		rec.Body = jsontext.Value(b)
	}

	unsigned, err := json.Marshal(rec)
	if err != nil {
		return Record{}, fmt.Errorf("adr: encode record: %w", err)
	}
	if _, err := parseStrict(unsigned); err != nil {
		return Record{}, fmt.Errorf("adr: record breaks the format rules: %w", err)
	}
	digest, hash, err := hashRecord(unsigned)
	if err != nil {
		return Record{}, err
	}
	sig, err := w.signer.Sign(signingInput(digest))
	if err != nil {
		return Record{}, fmt.Errorf("adr: sign record: %w", err)
	}
	rec.Hash = hash
	rec.Sig = base64.RawURLEncoding.EncodeToString(sig)

	full, err := json.Marshal(rec)
	if err != nil {
		return Record{}, fmt.Errorf("adr: encode record: %w", err)
	}
	line, err := canonical(full)
	if err != nil {
		return Record{}, err
	}
	// Self-check: never write a record the verifier would reject.
	tree, err := parseStrict(line)
	if err != nil {
		return Record{}, fmt.Errorf("adr: record breaks the format rules: %w", err)
	}
	if err := validateTree(tree); err != nil {
		return Record{}, fmt.Errorf("adr: record breaks the format rules: %w", err)
	}
	line = append(line, '\n')
	// One Write call per record. On error the chain does not advance, so the
	// next successful record still links to the last one written.
	if _, err := w.out.Write(line); err != nil {
		return Record{}, fmt.Errorf("adr: write record: %w", err)
	}
	w.state.NextSeq++
	w.state.LastHash = hash
	if e.Type == TypeChainEnd {
		w.sealed = true
	}
	return rec, nil
}

func formatTS(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func cmpOr(a, b string) string { return cmp.Or(a, b) }
