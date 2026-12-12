// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nocfort-hq/pansophical/internal/scrub"
)

func TestRedactFlags(t *testing.T) {
	t.Cleanup(func() { scrub.SetRules(nil) })
	cfg := filepath.Join(t.TempDir(), "redact.yaml")
	if err := os.WriteFile(cfg, []byte("patterns:\n  - name: employee_id\n    regex: 'EMP-\\d{6}'\nfields: [dob]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := (redactFlags{pii: "email, card", config: cfg}).apply(&stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "email") || !strings.Contains(stderr.String(), "employee_id") {
		t.Fatalf("the start-up line should say what is on, got %q", stderr.String())
	}
	got := string(scrub.Content([]byte(`jane@example.com EMP-123456 {"dob":"1980-01-01"}`)))
	if want := `[REDACTED:email] [REDACTED:employee_id] {"dob":"[REDACTED:field]"}`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// The environment is the fallback, and nothing asked for switches it all off.
	t.Setenv("PANSOPHICAL_REDACT_PII", "ip")
	if err := (redactFlags{}).apply(&stderr); err != nil {
		t.Fatal(err)
	}
	if got := string(scrub.Content([]byte("jane@example.com 203.0.113.7"))); got != "jane@example.com [REDACTED:ip_address]" {
		t.Fatalf("env fallback: got %q", got)
	}
	t.Setenv("PANSOPHICAL_REDACT_PII", "")
	if err := (redactFlags{}).apply(&stderr); err != nil {
		t.Fatal(err)
	}
	if got := string(scrub.Content([]byte("jane@example.com"))); got != "jane@example.com" {
		t.Fatalf("with nothing asked for, got %q", got)
	}
}

func TestRedactFlagsErrors(t *testing.T) {
	t.Cleanup(func() { scrub.SetRules(nil) })
	var stderr bytes.Buffer
	if err := (redactFlags{pii: "passport"}).apply(&stderr); err == nil || !strings.Contains(err.Error(), "unknown PII kind") {
		t.Fatalf("got %v", err)
	}
	if err := (redactFlags{config: filepath.Join(t.TempDir(), "nope.yaml")}).apply(&stderr); err == nil || !strings.Contains(err.Error(), "--redact-config") {
		t.Fatalf("got %v", err)
	}
}
