// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"encoding/json/v2"
	"os"
	"slices"
	"testing"
)

// The published JSON Schema must list the same top-level members, and the
// same required ones, as the Go rules that verify records.
func TestPublishedSchema_matches_record_rules(t *testing.T) {
	b, err := os.ReadFile("../schema/record.schema.json")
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
	for _, f := range recordFields {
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
