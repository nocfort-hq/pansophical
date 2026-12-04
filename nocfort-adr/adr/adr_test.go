// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testSigner(t *testing.T) *KeySigner {
	t.Helper()
	s, err := NewEd25519Signer(seededKey(testKeySeedText))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func trusted(s Signer) VerifyOptions {
	return VerifyOptions{TrustedKeys: map[string]PublicKey{s.KeyID(): s.PublicKey()}}
}

func newTestWriter(t *testing.T, out *bytes.Buffer) (*Writer, *KeySigner) {
	t.Helper()
	s := testSigner(t)
	w, err := NewWriter(out, s, vectorOptions())
	if err != nil {
		t.Fatal(err)
	}
	return w, s
}

func verifyBytes(t *testing.T, b []byte, opts VerifyOptions) *Report {
	t.Helper()
	rep, err := Verify(bytes.NewReader(b), "test", opts)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func hasCode(fs []Finding, code string) bool {
	for _, f := range fs {
		if f.Code == code {
			return true
		}
	}
	return false
}

// --- Writer ---

func TestWriter_sealed_chain_verifies_clean(t *testing.T) {
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	mustAppend(t, w, Event{Type: "example.step", Body: map[string]any{"n": 1}})
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	rep := verifyBytes(t, buf.Bytes(), trusted(s))
	if !rep.Clean() || !rep.Sealed || rep.Records != 3 || rep.EndReason != EndCompleted {
		t.Fatalf("report = %+v", rep)
	}
}

func TestWriter_rejects_reserved_types(t *testing.T) {
	var buf bytes.Buffer
	w, _ := newTestWriter(t, &buf)
	for _, typ := range []string{TypeChainStart, TypeChainEnd, TypeGap, "adr.anything"} {
		if _, err := w.Append(Event{Type: typ}); err == nil {
			t.Errorf("Append(%q) succeeded, want error", typ)
		}
	}
}

func TestWriter_rejects_records_breaking_the_format(t *testing.T) {
	cases := map[string]Event{
		"float_in_body":       {Type: "example.x", Body: map[string]any{"temperature": 0.7}},
		"integer_too_large":   {Type: "example.x", Body: map[string]any{"n": int64(1) << 53}},
		"body_not_object":     {Type: "example.x", Body: []int{1, 2}},
		"bad_type_name":       {Type: "Example X"},
		"empty_type":          {Type: ""},
		"bad_actor_type":      {Type: "example.x", Actor: &Actor{Type: "robot", ID: "a"}},
		"context_bad_hash":    {Type: "example.x", Context: []ContextItem{{SourceType: "chunk", SourceID: "d", ContentHash: "md5:abc"}}},
		"pii_zero_count":      {Type: "example.x", PII: []PIILabel{{Type: "email", Count: 0}}},
		"bad_decision":        {Type: "example.x", Decision: &Decision{Outcome: "maybe"}},
		"args_redacted_array": {Type: "example.x", Action: &Action{Kind: "tool_call", ArgsRedacted: []byte(`[1]`)}},
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			w, s := newTestWriter(t, &buf)
			before := buf.Len()
			if _, err := w.Append(e); err == nil {
				t.Fatal("Append succeeded, want error")
			}
			if buf.Len() != before {
				t.Fatal("a rejected record was written")
			}
			// The chain is unharmed: the next good record still links.
			mustAppend(t, w, Event{Type: "example.ok"})
			if _, err := w.Seal(EndCompleted); err != nil {
				t.Fatal(err)
			}
			if rep := verifyBytes(t, buf.Bytes(), trusted(s)); !rep.Clean() {
				t.Fatalf("report = %+v", rep)
			}
		})
	}
}

func TestWriter_refuses_appends_after_seal(t *testing.T) {
	var buf bytes.Buffer
	w, _ := newTestWriter(t, &buf)
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(Event{Type: "example.x"}); !errors.Is(err, ErrSealed) {
		t.Fatalf("err = %v, want ErrSealed", err)
	}
	if _, err := w.Seal(EndCompleted); !errors.Is(err, ErrSealed) {
		t.Fatalf("second seal err = %v, want ErrSealed", err)
	}
}

type failingWriter struct{ fail bool }

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.fail {
		return 0, errors.New("disk full")
	}
	return len(p), nil
}

func TestWriter_write_error_does_not_advance_chain(t *testing.T) {
	fw := &failingWriter{}
	w, err := NewWriter(fw, testSigner(t), vectorOptions())
	if err != nil {
		t.Fatal(err)
	}
	before := w.State()
	fw.fail = true
	if _, err := w.Append(Event{Type: "example.x"}); err == nil {
		t.Fatal("Append succeeded on a failing writer")
	}
	if w.State() != before {
		t.Fatalf("state advanced after a failed write: %+v -> %+v", before, w.State())
	}
}

func TestNewWriter_validates_options(t *testing.T) {
	s := testSigner(t)
	var buf bytes.Buffer
	if _, err := NewWriter(&buf, s, WriterOptions{}); err == nil {
		t.Error("missing producer accepted")
	}
	if _, err := NewWriter(nil, s, vectorOptions()); err == nil {
		t.Error("nil output accepted")
	}
	if _, err := NewWriter(&buf, nil, vectorOptions()); err == nil {
		t.Error("nil signer accepted")
	}
	opts := vectorOptions()
	opts.ChainID = "has spaces"
	if _, err := NewWriter(&buf, s, opts); err == nil {
		t.Error("bad chain ID accepted")
	}
	opts.ChainID = "session-1"
	if _, err := NewWriter(&buf, s, opts); err != nil {
		t.Errorf("explicit chain ID rejected: %v", err)
	}
}

func TestNewWriter_defaults_clock_and_rand(t *testing.T) {
	var buf bytes.Buffer
	s := testSigner(t)
	w, err := NewWriter(&buf, s, WriterOptions{Producer: Producer{Name: "p", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	if rep := verifyBytes(t, buf.Bytes(), trusted(s)); !rep.Clean() {
		t.Fatalf("report = %+v", rep)
	}
}

func TestContinueWriter_rejects_invalid_state(t *testing.T) {
	var buf bytes.Buffer
	for _, st := range []ChainState{
		{},
		{ChainID: "c", NextSeq: 0, LastHash: ZeroHash},
		{ChainID: "c", NextSeq: 2, LastHash: "sha256:xyz"},
	} {
		if _, err := ContinueWriter(&buf, testSigner(t), st, vectorOptions()); err == nil {
			t.Errorf("state %+v accepted", st)
		}
	}
}

func TestWriter_is_safe_for_concurrent_use(t *testing.T) {
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	done := make(chan error)
	for i := range 8 {
		go func() {
			var err error
			for range 10 {
				if _, e := w.Append(Event{Type: "example.x", Body: map[string]any{"worker": i}}); e != nil {
					err = e
				}
			}
			done <- err
		}()
	}
	for range 8 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	if rep := verifyBytes(t, buf.Bytes(), trusted(s)); !rep.Clean() || rep.Records != 82 {
		t.Fatalf("report = %+v", rep)
	}
}

// --- Verifier ---

func TestVerify_reports_empty_input(t *testing.T) {
	rep := verifyBytes(t, nil, VerifyOptions{})
	if !hasCode(rep.Problems, CodeEmpty) {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

func TestVerify_rejects_empty_lines_and_carriage_returns(t *testing.T) {
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	ls := lines(buf.Bytes())
	for name, b := range map[string][]byte{
		"empty_line": []byte(ls[0] + "\n" + ls[1]),
		"crlf":       []byte(strings.TrimSuffix(ls[0], "\n") + "\r\n" + ls[1]),
	} {
		t.Run(name, func(t *testing.T) {
			if rep := verifyBytes(t, b, trusted(s)); !hasCode(rep.Problems, CodeParseError) {
				t.Fatalf("problems = %v", rep.Problems)
			}
		})
	}
}

func TestVerify_accepts_missing_final_newline(t *testing.T) {
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if rep := verifyBytes(t, b, trusted(s)); !rep.Clean() {
		t.Fatalf("report = %+v", rep)
	}
}

func TestVerify_flags_line_too_long_and_continues(t *testing.T) {
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	mustAppend(t, w, Event{Type: "example.big", Body: map[string]any{"pad": strings.Repeat("a", 5000)}})
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	opts := trusted(s)
	opts.MaxLineBytes = 2000
	rep := verifyBytes(t, buf.Bytes(), opts)
	if !hasCode(rep.Problems, CodeLineTooLong) || !hasCode(rep.Problems, CodeSeqBreak) {
		t.Fatalf("problems = %v", rep.Problems)
	}
	if rep.Records != 2 {
		t.Fatalf("records = %d, want the 2 short records still checked", rep.Records)
	}
}

func TestReadLine_handles_lines_longer_than_the_buffer(t *testing.T) {
	long := strings.Repeat("x", 200_000)
	br := bufio.NewReaderSize(strings.NewReader(long+"\nnext\n"), 16)
	got, tooLong, err := readLine(br, 300_000)
	if err != nil || tooLong || string(got) != long {
		t.Fatalf("got len %d, tooLong %v, err %v", len(got), tooLong, err)
	}
	got, _, err = readLine(br, 10)
	if err != nil || string(got) != "next" {
		t.Fatalf("second line = %q, %v", got, err)
	}
}

func TestVerify_rejects_chain_not_starting_at_start(t *testing.T) {
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	mustAppend(t, w, Event{Type: "example.x"})
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	ls := lines(buf.Bytes())
	rep := verifyBytes(t, join(ls[1:]), trusted(s))
	if !hasCode(rep.Problems, CodeBadStart) {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

func TestVerify_detects_mixed_chains(t *testing.T) {
	var a, b bytes.Buffer
	wa, s := newTestWriter(t, &a)
	opts := vectorOptions()
	opts.ChainID = "other-chain"
	wb, err := NewWriter(&b, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, wa, Event{Type: "example.x"})
	mustAppend(t, wb, Event{Type: "example.x"})
	mixed := join([]string{lines(a.Bytes())[0], lines(b.Bytes())[1]})
	rep := verifyBytes(t, mixed, trusted(s))
	if !hasCode(rep.Problems, CodeChainIDMismatch) {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

func TestVerify_flags_declared_key_that_differs_from_trusted_key(t *testing.T) {
	// A chain whose start record declares the trusted kid with a different key.
	var buf bytes.Buffer
	w, s := newTestWriter(t, &buf)
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	other := seededKey(otherKeySeedText)
	otherPub, _ := other.Public().(ed25519.PublicKey)
	opts := VerifyOptions{TrustedKeys: map[string]PublicKey{s.KeyID(): {Ed25519: otherPub}}}
	rep := verifyBytes(t, buf.Bytes(), opts)
	if !hasCode(rep.Problems, CodeBadKeyDecl) || !hasCode(rep.Problems, CodeBadSignature) {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

func TestVerify_warns_when_time_goes_backwards(t *testing.T) {
	times := []time.Time{
		time.Date(2026, 12, 1, 10, 0, 2, 0, time.UTC), // chain ID
		time.Date(2026, 12, 1, 10, 0, 2, 0, time.UTC),
		time.Date(2026, 12, 1, 10, 0, 1, 0, time.UTC),
		time.Date(2026, 12, 1, 10, 0, 3, 0, time.UTC),
	}
	i := 0
	opts := vectorOptions()
	opts.Clock = func() time.Time { t := times[i]; i++; return t }
	var buf bytes.Buffer
	s := testSigner(t)
	w, err := NewWriter(&buf, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, w, Event{Type: "example.x"})
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	rep := verifyBytes(t, buf.Bytes(), trusted(s))
	if !rep.Intact() || !hasCode(rep.Warnings, WarnTimeBackwards) {
		t.Fatalf("report = %+v", rep)
	}
}

func TestVerify_caps_the_number_of_problems(t *testing.T) {
	var b strings.Builder
	for range 500 {
		b.WriteString("not json\n")
	}
	rep := verifyBytes(t, []byte(b.String()), VerifyOptions{})
	if len(rep.Problems) != maxFindings+1 || rep.Problems[maxFindings].Code != CodeTooManyProblems {
		t.Fatalf("got %d problems", len(rep.Problems))
	}
}

func TestVerifyFiles_reports_unreadable_file(t *testing.T) {
	if _, err := VerifyFiles([]string{filepath.Join(t.TempDir(), "missing.jsonl")}, VerifyOptions{}); err == nil {
		t.Fatal("missing file did not return an error")
	}
}

func TestFinding_String(t *testing.T) {
	seq := int64(4)
	cases := map[string]Finding{
		"f.jsonl:3 seq 4: hash_mismatch: edited": {Code: CodeHashMismatch, File: "f.jsonl", Line: 3, Seq: &seq, Message: "edited"},
		"unsealed: no end":                       {Code: WarnUnsealed, Message: "no end"},
	}
	for want, f := range cases {
		if got := f.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

// --- Canonical JSON and strict parsing ---

func TestParseStrict(t *testing.T) {
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{"object", `{"a":1,"b":[true,false,null,"x"]}`, true},
		{"negative_integer", `{"a":-9007199254740991}`, true},
		{"max_integer", `{"a":9007199254740991}`, true},
		{"too_large", `{"a":9007199254740992}`, false},
		{"fraction", `{"a":1.5}`, false},
		{"exponent", `{"a":1e3}`, false},
		{"negative_zero", `{"a":-0}`, false},
		{"duplicate_name", `{"a":1,"a":2}`, false},
		{"nested_duplicate", `{"o":{"a":1,"a":1}}`, false},
		{"invalid_utf8", "{\"a\":\"\xff\"}", false},
		{"lone_surrogate", `{"a":"\ud800"}`, false},
		{"trailing_data", `{"a":1} {"b":2}`, false},
		{"truncated", `{"a":`, false},
		{"too_deep", strings.Repeat("[", 40) + strings.Repeat("]", 40), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseStrict([]byte(c.in))
			if (err == nil) != c.ok {
				t.Fatalf("parseStrict(%q) err = %v, want ok=%v", c.in, err, c.ok)
			}
		})
	}
}

func TestCanonical_follows_RFC8785(t *testing.T) {
	// Member order by UTF-16 code units, minimal string escapes, no whitespace.
	in := `{ "b" : 2, "a" : [ "é", "€" ], "é": 1, "c": "\u000a\"" }`
	want := `{"a":["é","€"],"b":2,"c":"\n\"","é":1}`
	got, err := canonical([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("canonical = %s, want %s", got, want)
	}
}

func TestHash_ignores_member_order_and_whitespace(t *testing.T) {
	a := []byte(`{"v":"x","hash":"h1","sig":"s1","seq":1}`)
	b := []byte(`{ "seq" : 1 , "v" : "x" , "sig":"other", "hash":"other" }`)
	_, ha, err := hashRecord(a)
	if err != nil {
		t.Fatal(err)
	}
	_, hb, err := hashRecord(b)
	if err != nil {
		t.Fatal(err)
	}
	if ha != hb {
		t.Fatalf("hashes differ: %s vs %s", ha, hb)
	}
}

// --- Keys and IDs ---

func TestKeys_round_trip_through_PEM(t *testing.T) {
	for _, priv := range []PrivateKey{{Ed25519: seededKey(testKeySeedText)}, seededHybridKey(testKeySeedText)} {
		testKeyPEMRoundTrip(t, priv)
	}
}

func testKeyPEMRoundTrip(t *testing.T, priv PrivateKey) {
	t.Helper()
	pub := priv.Public()
	privPEM, err := MarshalPrivateKeyPEM(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM, err := MarshalPublicKeyPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	gotPriv, err := ParsePrivateKeyPEM(privPEM)
	if err != nil || !gotPriv.Public().Equal(pub) || !gotPriv.Ed25519.Equal(priv.Ed25519) {
		t.Fatalf("private key round trip failed: %v", err)
	}
	gotPub, err := ParsePublicKeyPEM(pubPEM)
	if err != nil || !gotPub.Equal(pub) {
		t.Fatalf("public key round trip failed: %v", err)
	}
	if _, err := ParsePublicKeyPEM(privPEM); err == nil {
		t.Error("private PEM accepted as public key")
	}
	if _, err := ParsePrivateKeyPEM(pubPEM); err == nil {
		t.Error("public PEM accepted as private key")
	}
	if _, err := ParsePrivateKeyPEM([]byte("junk")); err == nil {
		t.Error("junk accepted as private key")
	}
}

func TestKeyID_format(t *testing.T) {
	pub, _ := seededKey(testKeySeedText).Public().(ed25519.PublicKey)
	if !regexp.MustCompile(`^ed25519:[0-9a-f]{32}$`).MatchString(KeyID(pub)) {
		t.Fatalf("KeyID = %q", KeyID(pub))
	}
}

func TestWriteKeyPair_creates_private_file_and_never_overwrites(t *testing.T) {
	dir := t.TempDir()
	privPath, pubPath := filepath.Join(dir, "k.key"), filepath.Join(dir, "k.pub")
	priv := seededHybridKey(testKeySeedText)
	if err := WriteKeyPair(privPath, pubPath, priv); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(privPath)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("private key mode = %v, want 0600", fi.Mode().Perm())
		}
	}
	got, err := ReadPrivateKeyFile(privPath)
	if err != nil || !got.Public().Equal(priv.Public()) {
		t.Fatalf("ReadPrivateKeyFile: %v", err)
	}
	if _, err := ReadPublicKeyFile(pubPath); err != nil {
		t.Fatal(err)
	}
	if err := WriteKeyPair(privPath, pubPath, priv); err == nil {
		t.Fatal("existing key files were overwritten")
	}
}

func TestNewEd25519Signer_rejects_bad_key(t *testing.T) {
	if _, err := NewEd25519Signer(ed25519.PrivateKey{1, 2, 3}); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestUUIDv7_format(t *testing.T) {
	id, err := newUUIDv7(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(bytes.Repeat([]byte{0xff}, 10)))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("UUID = %q", id)
	}
	if _, err := newUUIDv7(time.Now(), bytes.NewReader(nil)); err == nil {
		t.Fatal("empty random source accepted")
	}
}

// --- Benchmarks (framework 5.1 performance; Pansophical budget 5 ms per call) ---

func BenchmarkAppend(b *testing.B) {
	s, err := NewEd25519Signer(seededKey(testKeySeedText))
	if err != nil {
		b.Fatal(err)
	}
	w, err := NewWriter(discard{}, s, WriterOptions{Producer: Producer{Name: "bench", Version: "1"}})
	if err != nil {
		b.Fatal(err)
	}
	e := vectorEvents()[1]
	b.ReportAllocs()
	for b.Loop() {
		if _, err := w.Append(e); err != nil {
			b.Fatal(err)
		}
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
