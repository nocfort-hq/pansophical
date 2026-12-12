// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bytes"
	"strings"
	"testing"
)

func TestWriter_FormatVersion_writes_a_0_2_chain_that_verifies(t *testing.T) {
	var p1, p2 bytes.Buffer
	s := testSigner(t)
	opts := vectorOptions()
	opts.FormatVersion = VersionV02
	w, err := NewWriter(&p1, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := w.Append(Event{Type: "example.decision", Decision: &Decision{Outcome: "allow"}})
	if err != nil {
		t.Fatal(err)
	}
	if dec.V != VersionV02 {
		t.Fatalf("v = %q, want %q", dec.V, VersionV02)
	}
	if w.State().Version != VersionV02 {
		t.Fatalf("state version = %q", w.State().Version)
	}
	// The next part inherits the chain's version when FormatVersion is empty.
	cont := opts
	cont.FormatVersion = ""
	next, err := ContinueWriter(&p2, s, w.State(), cont)
	if err != nil {
		t.Fatal(err)
	}
	res, err := next.Append(Event{
		Type:  "example.result",
		Links: []Link{{Relation: "result_of", ID: dec.ID, Hash: dec.Hash}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.V != VersionV02 {
		t.Fatalf("continued part wrote v = %q", res.V)
	}
	if _, err := next.Erasure(ErasureBody{
		Erased: []ErasedItem{{Hash: h("request-1"), Role: "request"}},
		Method: ErasureDeleted, Reason: "subject_request",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := next.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	rep, err := VerifyParts([]Part{{Name: "p1", R: &p1}, {Name: "p2", R: &p2}}, trusted(s))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Clean() {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Erasures) != 1 {
		t.Fatalf("erasures = %+v, want 1", rep.Erasures)
	}
}

func TestWriter_FormatVersion_defaults_to_0_1(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewWriter(&buf, testSigner(t), vectorOptions())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := w.Append(Event{Type: "example.x"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.V != Version {
		t.Fatalf("v = %q, want %q", rec.V, Version)
	}
	_, err = w.Append(Event{Type: "example.y", Links: []Link{{Relation: "result_of", ID: rec.ID, Hash: rec.Hash}}})
	if err == nil || !strings.Contains(err.Error(), "FormatVersion") {
		t.Fatalf("0.1 writer accepted links or gave an unhelpful error: %v", err)
	}
}

func TestNewWriter_rejects_unknown_FormatVersion(t *testing.T) {
	var buf bytes.Buffer
	opts := vectorOptions()
	opts.FormatVersion = "nocfort-adr/9.9"
	if _, err := NewWriter(&buf, testSigner(t), opts); err == nil {
		t.Fatal("unknown format version accepted")
	}
	if buf.Len() != 0 {
		t.Fatalf("wrote %d bytes before refusing", buf.Len())
	}
}

func TestContinueWriter_refuses_to_mix_versions(t *testing.T) {
	var p1, p2 bytes.Buffer
	s := testSigner(t)
	w, err := NewWriter(&p1, s, vectorOptions()) // 0.1
	if err != nil {
		t.Fatal(err)
	}
	opts := vectorOptions()
	opts.FormatVersion = VersionV02
	if _, err := ContinueWriter(&p2, s, w.State(), opts); err == nil {
		t.Fatal("continued a 0.1 chain as 0.2")
	}
	st := w.State()
	st.Version = "nocfort-adr/9.9"
	if _, err := ContinueWriter(&p2, s, st, vectorOptions()); err == nil {
		t.Fatal("continued a chain of an unknown version")
	}
	// A state saved before ChainState had a version is a 0.1 chain.
	st.Version = ""
	next, err := ContinueWriter(&p2, s, st, vectorOptions())
	if err != nil {
		t.Fatal(err)
	}
	if next.State().Version != Version {
		t.Fatalf("state version = %q", next.State().Version)
	}
}
