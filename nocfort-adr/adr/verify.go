// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// Problem codes: the chain is not intact.
const (
	CodeEmpty            = "empty"
	CodeLineTooLong      = "line_too_long"
	CodeParseError       = "parse_error"
	CodeInvalidRecord    = "invalid_record"
	CodeBadVersion       = "bad_version"
	CodeHashMismatch     = "hash_mismatch"
	CodeUnsupportedAlg   = "unsupported_alg"
	CodeUnknownKey       = "unknown_key"
	CodeBadSignature     = "bad_signature"
	CodeChainIDMismatch  = "chain_id_mismatch"
	CodeSeqBreak         = "seq_break"
	CodePrevHashMismatch = "prev_hash_mismatch"
	CodeBadStart         = "bad_start"
	CodeMisplacedType    = "misplaced_reserved_type"
	CodeAfterEnd         = "record_after_end"
	CodeEndCount         = "end_count_mismatch"
	CodeBadKeyDecl       = "bad_key_declaration"
	CodeAlgKeyMismatch   = "alg_key_mismatch"
	CodeTooManyProblems  = "too_many_problems"
)

// Warning codes: the chain is intact, but the verdict is weaker.
const (
	WarnUnsealed      = "unsealed"
	WarnKeysFromFile  = "keys_from_file"
	WarnMissingStart  = "missing_earlier_parts"
	WarnTimeBackwards = "time_backwards"
	WarnGap           = "gap"
	// WarnLinkUnresolved: a 0.2 link names a record id not found earlier in
	// the verified chain (it may be in an earlier part that was not given).
	WarnLinkUnresolved = "link_unresolved"
	// WarnLinkHashMismatch: a 0.2 link names a record whose hash differs.
	WarnLinkHashMismatch = "link_hash_mismatch"
	// WarnTornLine: a file ends with bytes that are not a whole record and
	// have no "\n" (a write cut off by a crash or a full disk).
	WarnTornLine = "torn_line"
)

const maxFindings = 100

// VerifyOptions configures verification.
type VerifyOptions struct {
	// TrustedKeys maps key ID to public key. When empty, keys declared inside
	// the chain are used and a keys_from_file warning is reported. A key
	// accepts only records whose alg is the key's own algorithm.
	TrustedKeys map[string]PublicKey
	// MaxLineBytes is the per-record size limit. Zero means DefaultMaxLineBytes.
	MaxLineBytes int
}

// Finding is one problem or warning.
type Finding struct {
	Code    string `json:"code"`
	File    string `json:"file,omitzero"`
	Line    int    `json:"line,omitzero"`
	Seq     *int64 `json:"seq,omitzero"`
	Message string `json:"message"`
}

func (f Finding) String() string {
	loc := f.File
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	if f.Seq != nil {
		loc = fmt.Sprintf("%s seq %d", loc, *f.Seq)
	}
	if loc != "" {
		return fmt.Sprintf("%s: %s: %s", loc, f.Code, f.Message)
	}
	return fmt.Sprintf("%s: %s", f.Code, f.Message)
}

// Gap is an adr.gap record found in the chain.
type Gap struct {
	Seq     int64  `json:"seq"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Dropped int64  `json:"dropped"`
	Reason  string `json:"reason"`
}

// Erasure is an adr.erasure record found in the chain (0.2).
type Erasure struct {
	Seq    int64  `json:"seq"`
	Method string `json:"method"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Report is the result of verifying a chain.
type Report struct {
	ChainID      string    `json:"chain_id,omitzero"`
	Records      int       `json:"records"`
	FirstSeq     int64     `json:"first_seq"`
	LastSeq      int64     `json:"last_seq"`
	Parts        int       `json:"parts"`
	Sealed       bool      `json:"sealed"`
	EndReason    string    `json:"end_reason,omitzero"`
	Signers      []string  `json:"signers,omitzero"`
	KeysFromFile bool      `json:"keys_from_file"`
	Producers    []string  `json:"producers,omitzero"`
	Gaps         []Gap     `json:"gaps,omitzero"`
	Version      string    `json:"version,omitzero"`
	Erasures     []Erasure `json:"erasures,omitzero"`
	Problems     []Finding `json:"problems,omitzero"`
	Warnings     []Finding `json:"warnings,omitzero"`
}

// Intact reports whether no problems were found.
func (r *Report) Intact() bool { return len(r.Problems) == 0 }

// Clean reports whether the chain is intact, sealed and signed by a trusted
// key, with no warnings at all.
func (r *Report) Clean() bool { return r.Intact() && len(r.Warnings) == 0 }

// VerifyFiles verifies the given files, in order, as the parts of one chain.
// The error is non-nil only when a file cannot be read; a tampered chain is
// reported in Report.Problems.
func VerifyFiles(paths []string, opts VerifyOptions) (*Report, error) {
	v := newVerifier(opts)
	for _, p := range paths {
		f, err := os.Open(p) //nolint:gosec // paths are chosen by the user running the verifier
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", p, err)
		}
		err = v.feed(f, p)
		closeErr := f.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close %s: %w", p, closeErr)
		}
	}
	return v.finish(), nil
}

// Part is one named stream of a chain, such as a part file that was
// decrypted in memory.
type Part struct {
	Name string
	R    io.Reader
}

// VerifyParts verifies the given streams, in order, as the parts of one
// chain. Like VerifyFiles, the error is non-nil only when a stream cannot be
// read.
func VerifyParts(parts []Part, opts VerifyOptions) (*Report, error) {
	v := newVerifier(opts)
	for _, p := range parts {
		if err := v.feed(p.R, p.Name); err != nil {
			return nil, err
		}
	}
	return v.finish(), nil
}

// Verify verifies one stream holding a whole chain (or its parts, in order).
// name labels findings.
func Verify(r io.Reader, name string, opts VerifyOptions) (*Report, error) {
	v := newVerifier(opts)
	if err := v.feed(r, name); err != nil {
		return nil, err
	}
	return v.finish(), nil
}

type verifier struct {
	opts      VerifyOptions
	keys      map[string]PublicKey
	fromFile  bool
	rep       Report
	started   bool
	prevSeq   int64
	prevHash  string
	prevTS    time.Time
	part      int64
	ended     bool
	signers   map[string]bool
	producers map[string]bool
	truncated bool
	ver       string            // format version of the chain, set by its first record
	seen      map[string]string // record id to hash, for 0.2 links
}

func newVerifier(opts VerifyOptions) *verifier {
	if opts.MaxLineBytes <= 0 {
		opts.MaxLineBytes = DefaultMaxLineBytes
	}
	v := &verifier{opts: opts, signers: map[string]bool{}, producers: map[string]bool{}}
	if len(opts.TrustedKeys) > 0 {
		v.keys = opts.TrustedKeys
	} else {
		v.keys = map[string]PublicKey{}
		v.fromFile = true
	}
	v.rep.KeysFromFile = v.fromFile
	return v
}

func (v *verifier) problem(f Finding) {
	if v.truncated {
		return
	}
	if len(v.rep.Problems) >= maxFindings {
		v.truncated = true
		v.rep.Problems = append(v.rep.Problems, Finding{Code: CodeTooManyProblems, Message: fmt.Sprintf("stopped listing after %d problems", maxFindings)})
		return
	}
	v.rep.Problems = append(v.rep.Problems, f)
}

func (v *verifier) warn(f Finding) {
	if len(v.rep.Warnings) < maxFindings {
		v.rep.Warnings = append(v.rep.Warnings, f)
	}
}

func (v *verifier) feed(r io.Reader, name string) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for lineNo := 1; ; lineNo++ {
		line, tooLong, err := readLine(br, v.opts.MaxLineBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read %s: %w", name, err)
		}
		atEOF := errors.Is(err, io.EOF)
		if tooLong {
			v.problem(Finding{Code: CodeLineTooLong, File: name, Line: lineNo, Message: fmt.Sprintf("line longer than %d bytes", v.opts.MaxLineBytes)})
		} else if atEOF && len(line) > 0 && !jsontext.Value(line).IsValid() {
			// The last line has no "\n" and is not a whole JSON value: a
			// write that stopped partway. It is not a record, so it is not
			// checked as one; whatever followed it in the chain still has to
			// link to the last whole record.
			v.warn(Finding{Code: WarnTornLine, File: name, Line: lineNo, Message: fmt.Sprintf("file ends with %d bytes of an unfinished record", len(line))})
		} else if len(line) > 0 || !atEOF {
			v.record(name, lineNo, line)
		}
		if atEOF {
			return nil
		}
	}
}

// readLine returns the next line without its "\n". At most max bytes are kept;
// a longer line is consumed and reported as tooLong.
func readLine(br *bufio.Reader, maxBytes int) (line []byte, tooLong bool, err error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(buf)+len(chunk) > maxBytes+1 {
			tooLong = true
		} else {
			buf = append(buf, chunk...)
		}
		switch {
		case err == nil:
			if tooLong {
				return nil, true, nil
			}
			return bytes.TrimSuffix(buf, []byte("\n")), false, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			if tooLong {
				return nil, true, err //nolint:wrapcheck // io.EOF must reach the caller unwrapped
			}
			return buf, false, err //nolint:wrapcheck // io.EOF must reach the caller unwrapped
		}
	}
}

func (v *verifier) record(file string, lineNo int, line []byte) {
	at := func(code, msg string, seq *int64) Finding {
		return Finding{Code: code, File: file, Line: lineNo, Seq: seq, Message: msg}
	}
	if v.ended {
		v.problem(at(CodeAfterEnd, "data after the adr.chain.end record", nil))
		return
	}
	if len(line) == 0 {
		v.problem(at(CodeParseError, "empty line", nil))
		return
	}
	if line[len(line)-1] == '\r' {
		v.problem(at(CodeParseError, "line ends with a carriage return", nil))
		return
	}
	tree, err := parseStrict(line)
	if err != nil {
		v.problem(at(CodeParseError, err.Error(), nil))
		return
	}
	if m, ok := tree.(map[string]any); ok {
		if ver, ok := m["v"].(string); ok {
			switch {
			case !knownVersion(ver):
				v.problem(at(CodeBadVersion, fmt.Sprintf("version %q is not %q or %q", ver, Version, VersionV02), nil))
				return
			case v.ver != "" && ver != v.ver:
				v.problem(at(CodeBadVersion, fmt.Sprintf("version %q in a chain that began as %q: a chain never mixes versions", ver, v.ver), nil))
				return
			}
		}
	}
	if err := validateTree(tree); err != nil {
		v.problem(at(CodeInvalidRecord, err.Error(), nil))
		return
	}
	var rec Record
	if err := json.Unmarshal(line, &rec, json.RejectUnknownMembers(true)); err != nil {
		v.problem(at(CodeInvalidRecord, err.Error(), nil))
		return
	}
	seq := rec.Seq
	sp := &seq
	if v.ver == "" {
		v.ver = rec.V
		v.rep.Version = rec.V
	}
	v.rep.Records++
	v.producers[rec.Producer.Name+"/"+rec.Producer.Version] = true

	// Chain position and reserved types.
	switch {
	case !v.started:
		v.started = true
		v.rep.ChainID = rec.ChainID
		v.rep.FirstSeq = rec.Seq
		switch {
		case rec.Type == TypeChainStart && rec.Seq == 0:
			if rec.PrevHash != ZeroHash {
				v.problem(at(CodeBadStart, "first record's prev_hash is not the zero hash", sp))
			}
		case rec.Type == TypeChainPart:
			v.warn(at(WarnMissingStart, "the chain starts at a later part; earlier parts were not checked", sp))
		default:
			v.problem(at(CodeBadStart, "the first record must be adr.chain.start with seq 0 (or adr.chain.part)", sp))
		}
	default:
		if rec.ChainID != v.rep.ChainID {
			v.problem(at(CodeChainIDMismatch, fmt.Sprintf("chain_id %q differs from %q", rec.ChainID, v.rep.ChainID), sp))
		}
		if rec.Seq != v.prevSeq+1 {
			v.problem(at(CodeSeqBreak, fmt.Sprintf("expected seq %d, got %d (records missing, duplicated or reordered)", v.prevSeq+1, rec.Seq), sp))
		} else if rec.PrevHash != v.prevHash {
			v.problem(at(CodePrevHashMismatch, "prev_hash does not match the previous record's hash", sp))
		}
		if rec.Type == TypeChainStart {
			v.problem(at(CodeMisplacedType, "adr.chain.start may only be the first record", sp))
		}
	}

	// Key declarations come before the signature check, so a self-declared
	// key can verify its own declaring record.
	if rec.Type == TypeChainStart || rec.Type == TypeChainPart {
		v.declareKeys(rec, at(CodeBadKeyDecl, "", sp))
	}
	switch rec.Type {
	case TypeChainPart:
		var body chainPartBody
		if err := json.Unmarshal(rec.Body, &body); err == nil {
			if v.part != 0 && body.Part != v.part+1 {
				v.problem(at(CodeSeqBreak, fmt.Sprintf("expected part %d, got part %d", v.part+1, body.Part), sp))
			}
			v.part = body.Part
		}
		v.rep.Parts++
	case TypeChainStart:
		v.rep.Parts++
	}

	// Hash and signature.
	// The signature covers the claimed hash and the hash covers the content,
	// so an edit shows as hash_mismatch and a forged hash as bad_signature.
	if _, hash, err := hashRecord(line); err != nil {
		v.problem(at(CodeInvalidRecord, err.Error(), sp))
	} else if hash != rec.Hash {
		v.problem(at(CodeHashMismatch, "content does not match its hash (the record was edited)", sp))
	}
	claimed, _ := hex.DecodeString(strings.TrimPrefix(rec.Hash, "sha256:")) // format checked by the schema
	switch pub, known := v.keys[rec.KID]; {
	case rec.Alg != AlgEd25519 && rec.Alg != AlgHybrid:
		v.problem(at(CodeUnsupportedAlg, fmt.Sprintf("algorithm %q is not supported", rec.Alg), sp))
	case !known:
		v.problem(at(CodeUnknownKey, fmt.Sprintf("signed by key %q, which is not trusted", rec.KID), sp))
	case rec.Alg != pub.Alg():
		// A hybrid key never accepts an Ed25519-only record, so stripping
		// the ML-DSA half is not a way around it (SPEC section 6).
		v.problem(at(CodeAlgKeyMismatch, fmt.Sprintf("record says %q but key %q is %q", rec.Alg, rec.KID, pub.Alg()), sp))
	default:
		sig, err := base64.RawURLEncoding.DecodeString(rec.Sig)
		if err != nil || !pub.verify(signingInput(claimed), sig) {
			v.problem(at(CodeBadSignature, "signature does not verify", sp))
		} else {
			v.signers[rec.KID] = true
		}
	}

	// Time order and special bodies.
	if ts, err := time.Parse(time.RFC3339Nano, rec.TS); err == nil {
		if !v.prevTS.IsZero() && ts.Before(v.prevTS) {
			v.warn(at(WarnTimeBackwards, "timestamp is earlier than the previous record's", sp))
		}
		v.prevTS = ts
	}
	if rec.V == VersionV02 {
		v.checkLinks(rec, at, sp)
	}
	switch rec.Type {
	case TypeErasure:
		var e ErasureBody
		if err := json.Unmarshal(rec.Body, &e); err == nil {
			v.rep.Erasures = append(v.rep.Erasures, Erasure{Seq: rec.Seq, Method: e.Method, Reason: e.Reason, Count: len(e.Erased)})
		}
	case TypeGap:
		var g GapBody
		if err := json.Unmarshal(rec.Body, &g); err == nil {
			v.rep.Gaps = append(v.rep.Gaps, Gap{Seq: rec.Seq, Start: g.Start, End: g.End, Dropped: g.Dropped, Reason: g.Reason})
			v.warn(at(WarnGap, fmt.Sprintf("recording incomplete from %s to %s (%d dropped): %s", g.Start, g.End, g.Dropped, g.Reason), sp))
		}
	case TypeChainEnd:
		var e chainEndBody
		if err := json.Unmarshal(rec.Body, &e); err == nil {
			if e.Records != rec.Seq+1 {
				v.problem(at(CodeEndCount, fmt.Sprintf("end record says %d records, but its seq implies %d", e.Records, rec.Seq+1), sp))
			}
			v.rep.EndReason = e.Reason
		}
		v.ended = true
	}

	v.prevSeq = rec.Seq
	v.prevHash = rec.Hash
	v.rep.LastSeq = rec.Seq
}

// checkLinks warns, and never fails, when a link does not resolve: the target
// may sit in an earlier part that was not given.
func (v *verifier) checkLinks(rec Record, at func(code, msg string, seq *int64) Finding, sp *int64) {
	if v.seen == nil {
		v.seen = map[string]string{}
	}
	for _, l := range rec.Links {
		hash, found := v.seen[l.ID]
		switch {
		case !found:
			v.warn(at(WarnLinkUnresolved, fmt.Sprintf("link %s names record %q, which is not earlier in the chain given", l.Relation, l.ID), sp))
		case hash != l.Hash:
			v.warn(at(WarnLinkHashMismatch, fmt.Sprintf("link %s names record %q with a hash that is not that record's", l.Relation, l.ID), sp))
		}
	}
	v.seen[rec.ID] = rec.Hash
}

func (v *verifier) declareKeys(rec Record, f Finding) {
	var body chainStartBody
	if err := json.Unmarshal(rec.Body, &body); err != nil {
		return // already reported by schema validation
	}
	for _, k := range body.Keys {
		pub, err := decodeKey(k.Alg, k.PublicKey)
		if err != nil {
			f.Message = fmt.Sprintf("key %q: unsupported algorithm or bad public key", k.KID)
			v.problem(f)
			continue
		}
		if !v.fromFile {
			if trusted, ok := v.keys[k.KID]; ok && !trusted.Equal(pub) {
				f.Message = fmt.Sprintf("key %q declared in the file differs from the trusted key with that ID", k.KID)
				v.problem(f)
			}
			continue
		}
		if prev, ok := v.keys[k.KID]; ok && !prev.Equal(pub) {
			f.Message = fmt.Sprintf("key %q is declared twice with different public keys", k.KID)
			v.problem(f)
			continue
		}
		v.keys[k.KID] = pub
	}
}

func (v *verifier) finish() *Report {
	r := &v.rep
	if r.Records == 0 && len(r.Problems) == 0 {
		v.problem(Finding{Code: CodeEmpty, Message: "no records found"})
	}
	if r.Records > 0 && !v.ended {
		v.warn(Finding{Code: WarnUnsealed, Message: "no adr.chain.end record: the chain is still being written, its writer crashed, or records were cut off the end"})
	}
	r.Sealed = v.ended && r.Intact()
	if v.fromFile && r.Records > 0 {
		v.warn(Finding{Code: WarnKeysFromFile, Message: "no trusted key given: signatures were checked against keys declared in the file, which proves integrity but not who signed; pass --key"})
	}
	for k := range v.signers {
		r.Signers = append(r.Signers, k)
	}
	for p := range v.producers {
		r.Producers = append(r.Producers, p)
	}
	slices.Sort(r.Signers)
	slices.Sort(r.Producers)
	return r
}
