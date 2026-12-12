// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rules(t *testing.T, cfg Config, kinds ...string) *Rules {
	t.Helper()
	r, err := Compile(cfg, kinds, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestContentOffByDefault(t *testing.T) {
	SetRules(nil)
	in := []byte("mail jane@example.com card 4111 1111 1111 1111")
	if got := Content(in); string(got) != string(in) {
		t.Fatalf("with no rules Content changed %q to %q", in, got)
	}
}

func TestBuiltinKinds(t *testing.T) {
	r := rules(t, Config{}, "all")
	for _, tc := range []struct{ in, want string }{
		{"write to jane.doe+x@example.co.uk now", "write to [REDACTED:email] now"},
		{"card 4111 1111 1111 1111.", "card [REDACTED:credit_card]."},
		{"card 4111-1111-1111-1111", "card [REDACTED:credit_card]"},
		{"iban GB82 WEST 1234 5698 7654 32 ok", "iban [REDACTED:iban] ok"},
		{"ssn 123-45-6789", "ssn [REDACTED:ssn]"},
		{"call +1 415 555 2671", "call [REDACTED:phone]"},
		{"call (415) 555-2671", "call [REDACTED:phone]"},
		{"call +14155552671", "call [REDACTED:phone]"},
		{"from 203.0.113.7 to", "from [REDACTED:ip_address] to"},
	} {
		if got := string(r.apply([]byte(tc.in))); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuiltinKeepsOrdinaryNumbers(t *testing.T) {
	r := rules(t, Config{}, "all")
	for _, in := range []string{
		"order 1234567890123",                // 13 digits, fails Luhn
		"card 4111 1111 1111 1112",           // one digit off
		"ssn 000-12-3456 and 666-12-3456",    // never issued
		"on 2026-12-11 at 10:15",             // a date and a time
		"version 1.2.3 and 999.1.1.1",        // not an address
		"iban GB82 WEST 1234 5698 7654 33",   // bad check digits
		"tokens 12345 and 678901",            // short numbers
		"price 1,234,567.89 and id 20261211", // money, ids
	} {
		if got := string(r.apply([]byte(in))); got != in {
			t.Errorf("%q was changed to %q", in, got)
		}
	}
}

func TestOnlyChosenKinds(t *testing.T) {
	r := rules(t, Config{}, "email")
	in := "jane@example.com 4111 1111 1111 1111"
	want := "[REDACTED:email] 4111 1111 1111 1111"
	if got := string(r.apply([]byte(in))); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCustomPatterns(t *testing.T) {
	r := rules(t, Config{Patterns: []NamedPattern{{"employee_id", `EMP-\d{6}`}, {"mrn", `\bMRN:? ?\d{7}\b`}}})
	got := string(r.apply([]byte("EMP-004211 saw MRN: 1234567 today")))
	if want := "[REDACTED:employee_id] saw [REDACTED:mrn] today"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFields(t *testing.T) {
	r := rules(t, Config{Fields: []string{"patient_name", "dob"}})
	for _, tc := range []struct{ in, want string }{
		{`{"patient_name":"Jane Doe","age":40}`, `{"patient_name":"[REDACTED:field]","age":40}`},
		{`{"Patient_Name" : "O\"Neil, J", "x":1}`, `{"Patient_Name" : "[REDACTED:field]", "x":1}`},
		{`{"dob":19800101}`, `{"dob":"[REDACTED:field]"}`},
		{`data: {"dob":"1980-01-01"}`, `data: {"dob":"[REDACTED:field]"}`},
		{`{"arguments":"{\"patient_name\":\"Jane Doe\",\"n\":2}"}`, `{"arguments":"{\"patient_name\":\"[REDACTED:field]\",\"n\":2}"}`},
		{`{"name":"Jane Doe"}`, `{"name":"Jane Doe"}`},
	} {
		if got := string(r.apply([]byte(tc.in))); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.in, got, tc.want)
		}
	}
}

func TestContentAlsoScrubsSecrets(t *testing.T) {
	SetRules(rules(t, Config{}, "email"))
	t.Cleanup(func() { SetRules(nil) })
	got := string(Content([]byte("jane@example.com " + fakeOpenAI)))
	if got != "[REDACTED:email] [REDACTED:openai_key]" {
		t.Fatalf("got %q", got)
	}
	if got := ContentString("jane@example.com"); got != "[REDACTED:email]" {
		t.Fatalf("ContentString: %q", got)
	}
	// String stays secrets-only: error messages and URLs keep their host names.
	if got := String("jane@example.com"); got != "jane@example.com" {
		t.Fatalf("String changed %q", got)
	}
}

func TestCompileErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg   Config
		kinds []string
		want  string
	}{
		"unknown kind": {Config{}, []string{"passport"}, "unknown PII kind"},
		"bad name":     {Config{Patterns: []NamedPattern{{"Bad Name", `x`}}}, nil, "pattern name"},
		"bad regex":    {Config{Patterns: []NamedPattern{{"a", `(`}}}, nil, `pattern "a"`},
		"empty match":  {Config{Patterns: []NamedPattern{{"a", `x*`}}}, nil, "empty text"},
		"duplicate":    {Config{Patterns: []NamedPattern{{"a", `x`}, {"a", `y`}}}, nil, "twice"},
		"blank field":  {Config{Fields: []string{" "}}, nil, "field name"},
		"long field":   {Config{Fields: []string{strings.Repeat("a", 201)}}, nil, "field name"},
	} {
		if _, err := Compile(tc.cfg, tc.kinds, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, tc.want)
		}
	}
	if r, err := Compile(Config{}, []string{"", " "}, nil); r != nil || err != nil {
		t.Errorf("nothing asked for: got %v, %v", r, err)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "r.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := LoadConfig(write("pii: [email]\npatterns:\n  - name: emp\n    regex: 'EMP-\\d+'\nfields: [dob]\n"))
	if err != nil || len(c.PII) != 1 || len(c.Patterns) != 1 || c.Patterns[0].Regex != `EMP-\d+` || len(c.Fields) != 1 {
		t.Fatalf("got %+v, %v", c, err)
	}
	if _, err := LoadConfig(write("piii: [email]\n")); err == nil {
		t.Fatal("a misspelled key must be an error, not silently no redaction")
	}
	if _, err := LoadConfig(write("")); err != nil {
		t.Fatalf("an empty file: %v", err)
	}
	if _, err := LoadConfig(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("a missing file must be an error")
	}
}

func BenchmarkContentAllKinds(b *testing.B) {
	r, _ := Compile(Config{}, []string{"all"}, nil)
	body := []byte(strings.Repeat(`{"role":"user","content":"Summarise the quarterly numbers for the board, thanks."}`, 400))
	b.SetBytes(int64(len(body)))
	for i := 0; i < b.N; i++ {
		r.apply(body)
	}
}
