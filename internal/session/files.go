// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bufio"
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

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

var (
	sessionNameRe = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)
	partNameRe    = regexp.MustCompile(`^part-\d{4}\.jsonl$`)
	hexHashRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// maxBlobBytes bounds decompression so a hostile blob cannot exhaust memory.
const maxBlobBytes = 256 << 20

// PartFiles returns the part files of a session folder, in order.
func PartFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read session %s: %w", dir, err)
	}
	var parts []string
	for _, e := range entries {
		if !e.IsDir() && partNameRe.MatchString(e.Name()) {
			parts = append(parts, filepath.Join(dir, e.Name()))
		}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%s has no part-NNNN.jsonl files: not a Pansophical session", dir)
	}
	slices.Sort(parts)
	return parts, nil
}

// ReadBlob returns the bytes stored for "sha256:<hex>", checking the hash.
func ReadBlob(dir, hash string) ([]byte, error) {
	hexSum, ok := strings.CutPrefix(hash, "sha256:")
	if !ok || !hexHashRe.MatchString(hexSum) {
		return nil, fmt.Errorf("bad blob hash %q", hash)
	}
	f, err := os.Open(filepath.Join(dir, "blobs", hexSum+".gz")) //nolint:gosec // name is a validated hex hash
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", hash, err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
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

// BlobRefs lists every blob hash referenced by the records in parts.
func BlobRefs(parts []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	err := eachRecord(parts, func(r adr.Record) bool {
		for _, b := range r.Blobs {
			if !seen[b.Hash] {
				seen[b.Hash] = true
				out = append(out, b.Hash)
			}
		}
		return true
	})
	return out, err
}

// eachRecord calls fn for every record that decodes; it skips lines that do
// not (the verifier reports those). fn returns false to stop.
func eachRecord(parts []string, fn func(adr.Record) bool) error {
	for _, p := range parts {
		f, err := os.Open(p) //nolint:gosec // part paths come from PartFiles
		if err != nil {
			return fmt.Errorf("open %s: %w", p, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), adr.DefaultMaxLineBytes)
		for sc.Scan() {
			var r adr.Record
			if json.Unmarshal(sc.Bytes(), &r) != nil {
				continue
			}
			if !fn(r) {
				return f.Close() //nolint:wrapcheck // close error of a read-only file
			}
		}
		err = errors.Join(sc.Err(), f.Close())
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
	}
	return nil
}

// Info summarises one session for `pansophical sessions`.
type Info struct {
	Name     string
	Dir      string
	Started  time.Time
	Records  int
	Parts    int
	Sealed   bool
	Command  string
	ExitCode *int64
	Problem  string
}

// List returns the sessions in out, newest first.
func List(out string) ([]Info, error) {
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
		infos = append(infos, describe(filepath.Join(out, e.Name())))
	}
	slices.SortFunc(infos, func(a, b Info) int { return strings.Compare(b.Name, a.Name) })
	return infos, nil
}

func describe(dir string) Info {
	info := Info{Name: filepath.Base(dir), Dir: dir}
	if t, err := time.Parse("20060102-150405", info.Name[:15]); err == nil {
		info.Started = t
	}
	parts, err := PartFiles(dir)
	if err != nil {
		info.Problem = err.Error()
		return info
	}
	info.Parts = len(parts)
	_ = eachRecord(parts, func(r adr.Record) bool {
		info.Records++
		switch r.Type {
		case adr.TypeChainEnd:
			info.Sealed = true
		case "pansophical.process_start":
			var b struct {
				Command []string `json:"command"`
			}
			if json.Unmarshal(r.Body, &b) == nil {
				info.Command = strings.Join(b.Command, " ")
			}
		case "pansophical.process_exit":
			var b struct {
				ExitCode int64 `json:"exit_code"`
			}
			if json.Unmarshal(r.Body, &b) == nil {
				info.ExitCode = &b.ExitCode
			}
		}
		return true
	})
	return info
}

// Prune deletes sessions in out that started before now-olderThan and
// returns their names. Only folders named like sessions are touched.
func Prune(out string, olderThan time.Duration, now time.Time) ([]string, error) {
	if olderThan <= 0 {
		return nil, errors.New("prune: age must be positive")
	}
	infos, err := List(out)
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
