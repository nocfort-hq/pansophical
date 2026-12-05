// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

var (
	sessionNameRe = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)
	partNameRe    = regexp.MustCompile(`^part-\d{4}\.jsonl$`)
	encPartNameRe = regexp.MustCompile(`^part-\d{4}\.jsonl\.enc$`)
	hexHashRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// maxBlobBytes bounds decompression so a hostile blob cannot exhaust memory.
const maxBlobBytes = 256 << 20

// Finding codes added by Recording.Verify to the NOCFort ADR report.
const (
	CodeBadBlob   = "bad_blob"
	CodeBadFrame  = "bad_frame"  // an encrypted record was altered, removed, repeated or moved
	CodeTornFrame = "torn_frame" // an encrypted part ends inside a record (crash or cut)
)

// ErrNeedKey means a recording is encrypted and no decryption key was given.
var ErrNeedKey = errors.New("recording is encrypted")

// PartFiles returns the plain part files of a session folder, in order.
func PartFiles(dir string) ([]string, error) {
	return listParts(dir, partNameRe, "part-NNNN.jsonl")
}

func listParts(dir string, re *regexp.Regexp, what string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read session %s: %w", dir, err)
	}
	var parts []string
	for _, e := range entries {
		if !e.IsDir() && re.MatchString(e.Name()) {
			parts = append(parts, filepath.Join(dir, e.Name()))
		}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%s has no %s files: not a Pansophical session", dir, what)
	}
	slices.Sort(parts)
	return parts, nil
}

// ReadBlob returns the bytes stored for "sha256:<hex>" in a plain session,
// checking the hash.
func ReadBlob(dir, hash string) ([]byte, error) {
	hexSum, err := blobHex(hash)
	if err != nil {
		return nil, err
	}
	gz, err := os.ReadFile(filepath.Join(dir, "blobs", hexSum+".gz")) //nolint:gosec // name is a validated hex hash
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", hash, err)
	}
	return gunzipChecked(gz, hash, hexSum)
}

func blobHex(hash string) (string, error) {
	hexSum, ok := strings.CutPrefix(hash, "sha256:")
	if !ok || !hexHashRe.MatchString(hexSum) {
		return "", fmt.Errorf("bad blob hash %q", hash)
	}
	return hexSum, nil
}

func gunzipChecked(gz []byte, hash, hexSum string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", hash, err)
	}
	data, err := io.ReadAll(io.LimitReader(zr, maxBlobBytes+1))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", hash, err)
	}
	if len(data) > maxBlobBytes {
		return nil, fmt.Errorf("blob %s is larger than %d bytes", hash, maxBlobBytes)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != hexSum {
		return nil, fmt.Errorf("blob %s: content does not match its hash", hash)
	}
	return data, nil
}

// BlobRefs lists every blob hash referenced by the records in plain parts.
func BlobRefs(parts []string) ([]string, error) {
	var datas [][]byte
	for _, p := range parts {
		b, err := os.ReadFile(p) //nolint:gosec // part paths come from PartFiles
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		datas = append(datas, b)
	}
	return blobRefs(datas), nil
}

func blobRefs(datas [][]byte) []string {
	seen := map[string]bool{}
	var out []string
	eachRecord(datas, func(r adr.Record) bool {
		for _, b := range r.Blobs {
			if !seen[b.Hash] {
				seen[b.Hash] = true
				out = append(out, b.Hash)
			}
		}
		return true
	})
	return out
}

// eachRecord calls fn for every record that decodes; it skips lines that do
// not (the verifier reports those). fn returns false to stop.
func eachRecord(datas [][]byte, fn func(adr.Record) bool) {
	for _, d := range datas {
		sc := bufio.NewScanner(bytes.NewReader(d))
		sc.Buffer(make([]byte, 64*1024), adr.DefaultMaxLineBytes)
		for sc.Scan() {
			var r adr.Record
			if json.Unmarshal(sc.Bytes(), &r) != nil {
				continue
			}
			if !fn(r) {
				return
			}
		}
	}
}

// Recording is a session folder opened for reading. An encrypted one is
// decrypted in memory; plaintext is never written to disk.
type Recording struct {
	Dir string
	// KeyID is the recording key an encrypted session is encrypted to.
	KeyID string
	parts []string
	sk    *vault.SessionKey
}

// IsEncrypted reports whether dir holds an encrypted session, and the
// recording key it is encrypted to.
func IsEncrypted(dir string) (keyID string, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, SessionKeyFile)) //nolint:gosec // fixed name in a session folder
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", SessionKeyFile, err)
	}
	keyID, err = vault.SessionKeyID(b)
	if err != nil {
		return "", true, fmt.Errorf("%s: %w", SessionKeyFile, err)
	}
	return keyID, true, nil
}

// Open opens a session folder. priv decrypts an encrypted session and is
// ignored for a plain one; without it, an encrypted session fails with
// ErrNeedKey, and with another key with vault.ErrWrongKey.
func Open(dir string, priv *vault.PrivateKey) (*Recording, error) {
	r := &Recording{Dir: dir}
	keyID, encrypted, err := IsEncrypted(dir)
	if err != nil {
		return nil, err
	}
	if !encrypted {
		if r.parts, err = PartFiles(dir); err != nil {
			return nil, err
		}
		return r, nil
	}
	r.KeyID = keyID
	if priv == nil {
		return nil, fmt.Errorf("%w with recording key %s; pass --decrypt-key", ErrNeedKey, keyID)
	}
	file, err := os.ReadFile(filepath.Join(dir, SessionKeyFile)) //nolint:gosec // fixed name in a session folder
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", SessionKeyFile, err)
	}
	if r.sk, err = vault.OpenSessionKey(file, priv); err != nil {
		if errors.Is(err, vault.ErrWrongKey) {
			return nil, fmt.Errorf("%w: this recording is encrypted with recording key %s, not %s", vault.ErrWrongKey, keyID, priv.Public().KeyID())
		}
		return nil, fmt.Errorf("%s: %w", SessionKeyFile, err)
	}
	if r.parts, err = listParts(dir, encPartNameRe, "part-NNNN.jsonl.enc"); err != nil {
		return nil, err
	}
	return r, nil
}

// Encrypted reports whether the recording is stored encrypted.
func (r *Recording) Encrypted() bool { return r.sk != nil }

// Parts returns the part file paths, in order.
func (r *Recording) Parts() []string { return slices.Clone(r.parts) }

// ReadPart returns the records of part i as JSON Lines. For an encrypted
// part with a damaged frame, it returns the records before the damage and a
// *vault.FrameError.
func (r *Recording) ReadPart(i int) ([]byte, error) {
	b, err := os.ReadFile(r.parts[i])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", r.parts[i], err)
	}
	if r.sk == nil {
		return b, nil
	}
	pt, err := vault.DecryptPart(b, r.sk, filepath.Base(r.parts[i]))
	if err != nil {
		var fe *vault.FrameError
		if errors.As(err, &fe) {
			return pt, err //nolint:wrapcheck // callers inspect the *vault.FrameError
		}
		return nil, fmt.Errorf("%s: %w", r.parts[i], err)
	}
	return pt, nil
}

// readAll returns the readable records of every part and a finding for each
// part that is damaged.
func (r *Recording) readAll() ([][]byte, []adr.Finding, error) {
	var datas [][]byte
	var findings []adr.Finding
	for i, p := range r.parts {
		d, err := r.ReadPart(i)
		var fe *vault.FrameError
		switch {
		case errors.As(err, &fe):
			code := CodeBadFrame
			if fe.Torn {
				code = CodeTornFrame
			}
			findings = append(findings, adr.Finding{Code: code, File: p, Message: fe.Error()})
		case err != nil && (r.sk == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission)):
			return nil, nil, err
		case err != nil:
			// A part whose header does not decrypt: none of its records can be
			// read, which the chain then reports as missing.
			findings = append(findings, adr.Finding{Code: CodeBadFrame, File: p, Message: err.Error()})
		}
		datas = append(datas, d)
	}
	return datas, findings, nil
}

// ReadBlob returns the bytes stored for "sha256:<hex>", checking the hash.
func (r *Recording) ReadBlob(hash string) ([]byte, error) {
	if r.sk == nil {
		return ReadBlob(r.Dir, hash)
	}
	gz, err := r.readSealedBlob(hash)
	if err != nil {
		return nil, err
	}
	hexSum, _ := blobHex(hash)
	return gunzipChecked(gz, hash, hexSum)
}

// readSealedBlob returns the gzip bytes of an encrypted blob.
func (r *Recording) readSealedBlob(hash string) ([]byte, error) {
	hexSum, err := blobHex(hash)
	if err != nil {
		return nil, err
	}
	sealed, err := os.ReadFile(filepath.Join(r.Dir, "blobs", r.sk.BlobName(hexSum)+".gz.enc"))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", hash, err)
	}
	gz, err := r.sk.OpenBlob(hexSum, sealed)
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", hash, err)
	}
	return gz, nil
}

// Verify checks the chain with opts, then every blob it references. Damaged
// encrypted frames and blobs are added to the report's problems, a torn
// last frame to its warnings. blobs is
// the number of blobs referenced.
func (r *Recording) Verify(opts adr.VerifyOptions) (rep *adr.Report, blobs int, err error) {
	datas, findings, err := r.readAll()
	if err != nil {
		return nil, 0, err
	}
	if r.sk == nil {
		rep, err = adr.VerifyFiles(r.parts, opts)
	} else {
		parts := make([]adr.Part, len(datas))
		for i, d := range datas {
			parts[i] = adr.Part{Name: r.parts[i], R: bytes.NewReader(d)}
		}
		rep, err = adr.VerifyParts(parts, opts)
	}
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // names the file
	}
	// A torn last frame is a write that stopped partway (crash, full disk),
	// like a torn plain line (NOCFort ADR torn_line): a warning. Any other
	// damaged frame is a problem.
	var problems, warnings []adr.Finding
	for _, f := range findings {
		if f.Code == CodeTornFrame {
			warnings = append(warnings, f)
		} else {
			problems = append(problems, f)
		}
	}
	rep.Problems = append(problems, rep.Problems...)
	rep.Warnings = append(warnings, rep.Warnings...)
	refs := blobRefs(datas)
	for _, h := range refs {
		if _, err := r.ReadBlob(h); err != nil {
			rep.Problems = append(rep.Problems, adr.Finding{Code: CodeBadBlob, File: filepath.Join(r.Dir, "blobs"), Message: err.Error()})
		}
	}
	return rep, len(refs), nil
}

// Records returns every record that decodes, in order.
func (r *Recording) Records() ([]adr.Record, error) {
	datas, _, err := r.readAll()
	if err != nil {
		return nil, err
	}
	var out []adr.Record
	eachRecord(datas, func(rec adr.Record) bool {
		out = append(out, rec)
		return true
	})
	return out, nil
}

// Decrypt writes a plain copy of an encrypted recording to a new folder
// dest: part-NNNN.jsonl files and blobs/<sha256>.gz, which any build and
// `nocfort-adr verify` can read. Damaged frames are skipped and returned as
// problems; the copy then fails verification where the records are missing.
func (r *Recording) Decrypt(dest string) (problems []adr.Finding, err error) {
	if r.sk == nil {
		return nil, errors.New("recording is not encrypted")
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", dest, err)
	}
	if err := os.Mkdir(filepath.Join(dest, "blobs"), 0o700); err != nil {
		return nil, fmt.Errorf("create blobs folder: %w", err)
	}
	datas, problems, err := r.readAll()
	if err != nil {
		return nil, err
	}
	for i, d := range datas {
		name := strings.TrimSuffix(filepath.Base(r.parts[i]), ".enc")
		if err := writeNewFile(filepath.Join(dest, name), d); err != nil {
			return problems, err
		}
	}
	for _, h := range blobRefs(datas) {
		gz, err := r.readSealedBlob(h)
		if err != nil {
			problems = append(problems, adr.Finding{Code: CodeBadBlob, File: filepath.Join(r.Dir, "blobs"), Message: err.Error()})
			continue
		}
		hexSum, _ := blobHex(h)
		if err := writeNewFile(filepath.Join(dest, "blobs", hexSum+".gz"), gz); err != nil {
			return problems, err
		}
	}
	return problems, nil
}

// Info summarises one session for `pansophical sessions`.
type Info struct {
	Name    string
	Dir     string
	Started time.Time
	Records int
	Parts   int
	Sealed  bool
	// EndReason is the closing record's reason, such as completed or
	// ended_unexpectedly.
	EndReason string
	// Abandoned: the writer died before sealing (an unheld lock file), and
	// no sealer has closed the chain yet.
	Abandoned bool
	Command   string
	// Agent is the actor of process_start: the agent name for proxy, the
	// command's base name for record, the server for mcp.
	Agent     string
	ExitCode  *int64
	Encrypted bool
	// Locked: encrypted, and the decryption key was not given or does not fit.
	Locked  bool
	Problem string
}

// List returns the sessions in out, newest first. keys, when given,
// decrypt encrypted sessions (each session uses the key it names, so keys
// rotated over time all work); without one they are listed with times only.
func List(out string, keys ...*vault.PrivateKey) ([]Info, error) {
	entries, err := os.ReadDir(out)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", out, err)
	}
	var infos []Info
	for _, e := range entries {
		if !e.IsDir() || !sessionNameRe.MatchString(e.Name()) {
			continue
		}
		infos = append(infos, describe(filepath.Join(out, e.Name()), keys))
	}
	slices.SortFunc(infos, func(a, b Info) int { return strings.Compare(b.Name, a.Name) })
	return infos, nil
}

func describe(dir string, keys []*vault.PrivateKey) Info {
	info := Info{Name: filepath.Base(dir), Dir: dir}
	if t, err := time.Parse("20060102-150405", info.Name[:15]); err == nil {
		info.Started = t
	}
	var keyID string
	keyID, info.Encrypted, _ = IsEncrypted(dir)
	info.Abandoned = abandoned(dir)
	r, err := Open(dir, vault.Pick(keys, keyID))
	if err != nil {
		info.Locked = errors.Is(err, ErrNeedKey) || errors.Is(err, vault.ErrWrongKey)
		info.Problem = err.Error()
		if info.Locked {
			info.Problem = "encrypted"
		}
		return info
	}
	info.Parts = len(r.parts)
	recs, _ := r.Records()
	for _, rec := range recs {
		info.Records++
		switch rec.Type {
		case adr.TypeChainEnd:
			info.Sealed = true
			var b struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal(rec.Body, &b) == nil {
				info.EndReason = b.Reason
			}
		case "pansophical.process_start":
			if rec.Actor != nil {
				info.Agent = rec.Actor.ID
			}
			var b struct {
				Command []string `json:"command"`
			}
			if json.Unmarshal(rec.Body, &b) == nil {
				info.Command = strings.Join(b.Command, " ")
			}
		case "pansophical.process_exit":
			var b struct {
				ExitCode int64 `json:"exit_code"`
			}
			if json.Unmarshal(rec.Body, &b) == nil {
				info.ExitCode = &b.ExitCode
			}
		}
	}
	return info
}

// Prune deletes sessions in out that started before now-olderThan and
// returns their names. Only folders named like sessions are touched; no
// key is needed.
func Prune(out string, olderThan time.Duration, now time.Time) ([]string, error) {
	if olderThan <= 0 {
		return nil, errors.New("prune: age must be positive")
	}
	infos, err := List(out, nil)
	if err != nil {
		return nil, err
	}
	var removed []string
	cutoff := now.Add(-olderThan)
	for _, in := range infos {
		if in.Started.IsZero() || !in.Started.Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(in.Dir); err != nil {
			return removed, fmt.Errorf("remove %s: %w", in.Dir, err)
		}
		removed = append(removed, in.Name)
	}
	return removed, nil
}
