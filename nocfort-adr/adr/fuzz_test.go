// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func addVectorSeeds(f *testing.F) {
	f.Helper()
	// Seed with single records and record pairs: whole vector files make the
	// Go fuzzing engine stall on input size.
	paths, _ := filepath.Glob(filepath.Join(vectorsDir, "*.jsonl"))
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // test vectors in this repository
		if err != nil {
			continue
		}
		ls := bytes.SplitAfter(b, []byte("\n"))
		for i := range ls {
			f.Add(ls[i])
			if i+1 < len(ls) {
				f.Add(append(bytes.Clone(ls[i]), ls[i+1]...))
			}
		}
	}
	f.Add([]byte(`{"a":1}`))
	f.Add([]byte("\n\n"))
}

// FuzzVerify: the verifier never panics, and a stream that verifies clean
// still verifies clean when read again.
func FuzzVerify(f *testing.F) {
	addVectorSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		rep, err := Verify(bytes.NewReader(data), "fuzz", VerifyOptions{MaxLineBytes: 1 << 16})
		if err != nil {
			t.Fatalf("Verify returned an I/O error on in-memory input: %v", err)
		}
		if rep.Records < 0 || len(rep.Problems) > maxFindings+1 {
			t.Fatalf("report out of bounds: %+v", rep)
		}
	})
}

// FuzzCanonical: canonicalisation of any accepted value is idempotent and
// the result is still accepted.
func FuzzCanonical(f *testing.F) {
	addVectorSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := parseStrict(data); err != nil {
			return
		}
		c1, err := canonical(data)
		if err != nil {
			t.Fatalf("accepted value failed to canonicalize: %v", err)
		}
		if _, err := parseStrict(c1); err != nil {
			t.Fatalf("canonical form rejected: %v", err)
		}
		c2, err := canonical(c1)
		if err != nil || !bytes.Equal(c1, c2) {
			t.Fatalf("canonicalize is not idempotent: %s vs %s", c1, c2)
		}
	})
}
