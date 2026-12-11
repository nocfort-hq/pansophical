// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"slices"
	"strings"
	"testing"
)

// The published JSON Schema must list the same top-level members, and the
// same required ones, as the Go rules that verify records.
func TestPublishedSchema_matches_record_rules(t *testing.T) {
	checkSchema(t, "../schema/record.schema.json", recordFields)
}

func TestPublishedSchemaV02_matches_record_rules(t *testing.T) {
	checkSchema(t, "../schema/record-0.2.schema.json", recordFieldsV02)
}

func checkSchema(t *testing.T, path string, fields []field) {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // fixed path in this repository

	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string       `json:"required"`
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	var wantAll, wantReq []string
	for _, f := range fields {
		wantAll = append(wantAll, f.name)
		if f.required {
			wantReq = append(wantReq, f.name)
		}
	}
	var gotAll []string
	for k := range s.Properties {
		gotAll = append(gotAll, k)
	}
	slices.Sort(wantAll)
	slices.Sort(gotAll)
	slices.Sort(wantReq)
	gotReq := slices.Sorted(slices.Values(s.Required))
	if !slices.Equal(gotAll, wantAll) {
		t.Errorf("schema properties = %v, want %v", gotAll, wantAll)
	}
	if !slices.Equal(gotReq, wantReq) {
		t.Errorf("schema required = %v, want %v", gotReq, wantReq)
	}
}

func TestV02Rules(t *testing.T) {
	good := map[string]any{"erased": []any{map[string]any{"hash": h("x"), "role": "request"}}, "method": "deleted", "reason": "retention"}
	if err := reservedBodyRulesV02[TypeErasure]("b", good); err != nil {
		t.Fatalf("good erasure body rejected: %v", err)
	}
	for name, mut := range map[string]func(map[string]any){
		"no items":       func(m map[string]any) { m["erased"] = []any{} },
		"bad method":     func(m map[string]any) { m["method"] = "shredded" },
		"missing reason": func(m map[string]any) { delete(m, "reason") },
		"extra member":   func(m map[string]any) { m["name"] = "someone" },
	} {
		m := map[string]any{"erased": good["erased"], "method": "deleted", "reason": "retention"}
		mut(m)
		if err := reservedBodyRulesV02[TypeErasure]("b", m); err == nil {
			t.Errorf("%s: erasure body accepted", name)
		}
	}
	p := paramsRule()
	if err := p("p", map[string]any{"t": "0.2", "n": number("256")}); err != nil {
		t.Errorf("params rejected: %v", err)
	}
	if err := p("p", map[string]any{"t": true}); err == nil {
		t.Error("boolean param accepted")
	}
	if err := p("p", map[string]any{"t": number("1.5")}); err == nil {
		t.Error("fractional param accepted")
	}
}

func TestWriterRefusesV02Members(t *testing.T) {
	s := vectorSigner(t, PrivateKey{Ed25519: seededKey(testKeySeedText)})
	var buf bytes.Buffer
	w, err := NewWriter(&buf, s, vectorOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func() error{
		"links": func() error {
			_, e := w.Append(Event{Type: "x.y", Links: []Link{{Relation: RelResultOf, ID: "a", Hash: h("a")}}})
			return e
		},
		"delegation": func() error {
			_, e := w.Append(Event{Type: "x.y", Delegation: []Delegate{{ID: "a", Type: "user"}}})
			return e
		},
		"repro": func() error { _, e := w.Append(Event{Type: "x.y", Repro: &Repro{Class: ReproNone}}); return e },
		"erasure": func() error {
			_, e := w.Erasure(ErasureBody{Erased: []ErasedItem{{Hash: h("a"), Role: "other"}}, Method: ErasureDeleted, Reason: "retention"})
			return e
		},
	} {
		if err := f(); err == nil {
			t.Errorf("%s: a 0.1 writer accepted a 0.2 member", name)
		}
	}
	if strings.Contains(buf.String(), nocfortV02) {
		t.Error("0.2 written by a default writer")
	}
}

const nocfortV02 = "nocfort-adr/0.2"
