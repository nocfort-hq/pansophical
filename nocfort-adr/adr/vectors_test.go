// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Regenerate with: go test ./nocfort-adr/adr -run TestVectors -update
var update = flag.Bool("update", false, "rewrite nocfort-adr/testvectors")

const vectorsDir = "../testvectors"

// Test-only keys. The seeds are derived from public strings so anyone can
// reproduce the vectors; never use these keys for real records.
const (
	testKeySeedText   = "nocfort-adr test vector key 1 (public; never use for real records)"
	otherKeySeedText  = "nocfort-adr test vector key 2 (public; never use for real records)"
	hybridKeySeedText = "nocfort-adr test vector hybrid key 3 (public; never use for real records)"
)

func seededKey(text string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte(text))
	return ed25519.NewKeyFromSeed(seed[:])
}

// seededHybridKey derives both halves from text: the Ed25519 seed is
// SHA-256(text) and the ML-DSA-87 seed is SHA-256(text + " ml-dsa").
func seededHybridKey(text string) PrivateKey {
	pqSeed := sha256.Sum256([]byte(text + " ml-dsa"))
	pq, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), pqSeed[:])
	if err != nil {
		panic(err)
	}
	return PrivateKey{Ed25519: seededKey(text), MLDSA: pq}
}

// vectorSigner signs deterministically so the vectors are reproducible.
func vectorSigner(t *testing.T, k PrivateKey) *KeySigner {
	t.Helper()
	s, err := NewSigner(k)
	if err != nil {
		t.Fatal(err)
	}
	s.deterministic = true
	return s
}

// fixedClock returns 2026-12-01T10:00:00Z and steps 1.5 s per call.
func fixedClock() func() time.Time {
	t := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return func() time.Time {
		now := t
		t = t.Add(1500 * time.Millisecond)
		return now
	}
}

func vectorOptions() WriterOptions {
	return WriterOptions{
		Producer: Producer{Name: "nocfort-adr-testvectors", Version: "0.1.0"},
		Clock:    fixedClock(),
		Rand:     rand.NewChaCha8([32]byte{'n', 'o', 'c', 'f', 'o', 'r', 't'}),
	}
}

func h(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hexString(sum[:])
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0x0f])
	}
	return string(out)
}

// Synthetic events: no real people, systems or data.
func vectorEvents() []Event {
	return []Event{
		{
			Type:        "example.model_call",
			Actor:       &Actor{Type: "agent", ID: "refund-agent", Verified: false},
			Action:      &Action{Kind: "model_call", Name: "chat.completions", Target: "api.example-llm.test"},
			Decision:    &Decision{Outcome: "observed"},
			Blobs:       []Blob{{Role: "request", Hash: h("request-1"), Size: 812, MediaType: "application/json"}, {Role: "response", Hash: h("response-1"), Size: 433, MediaType: "application/json"}},
			PII:         []PIILabel{{Type: "email", Count: 1}},
			Correlation: &Correlation{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", SpanID: "00f067aa0ba902b7"},
			Body:        map[string]any{"provider": "example-llm", "model": "example-model-1", "tokens_in": 120, "tokens_out": 42, "latency_ms": 850, "temperature": "0.2"},
		},
		{
			Type:       "example.tool_call",
			Actor:      &Actor{Type: "agent", ID: "refund-agent", Verified: false},
			OnBehalfOf: &Identity{ID: "user-42", Verified: false},
			Tenant:     &Tenant{ID: "tenant-acme", EndCustomer: "customer-7"},
			Action: &Action{
				Kind: "tool_call", Name: "issue_refund", Target: "mcp:billing",
				ArgsRawHash: h(`{"order_id":"ORD-1001","amount":"49.99"}`), ArgsDecodedHash: h(`{"order_id":"ORD-1001","amount":"49.99"}`),
				ArgsRedacted: []byte(`{"amount":"49.99","email":"[EMAIL]","order_id":"ORD-1001"}`),
			},
			Decision: &Decision{Outcome: "observed"},
			Context: []ContextItem{{
				SourceType: "chunk", SourceID: "doc-refund-policy", ItemID: "chunk-3",
				ContentHash: h("refund policy chunk 3"), Trust: "trusted", RetrievedAt: "2026-12-01T09:59:58Z",
			}},
		},
		{
			Type:     "example.decision",
			Actor:    &Actor{Type: "agent", ID: "refund-agent", Verified: false},
			Action:   &Action{Kind: "tool_call", Name: "delete_customer", Target: "mcp:crm"},
			Decision: &Decision{Outcome: "deny", Reason: "delete needs approval", PolicyVersion: "rules-7", PolicyLayer: "end_customer"},
		},
	}
}

func writeChain(t *testing.T, key ed25519.PrivateKey) []byte {
	t.Helper()
	return writeChainWith(t, vectorSigner(t, PrivateKey{Ed25519: key}))
}

func writeChainWith(t *testing.T, s Signer) []byte {
	t.Helper()
	opts := vectorOptions()
	var buf bytes.Buffer
	w, err := NewWriter(&buf, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	ev := vectorEvents()
	mustAppend(t, w, ev[0])
	mustAppend(t, w, ev[1])
	start := time.Date(2026, 12, 1, 10, 0, 5, 0, time.UTC)
	if _, err := w.Gap(start, start.Add(2*time.Second), 3, "recorder queue full"); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, w, ev[2])
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// linkMode says what the result record's link points at.
type linkMode int

const (
	linkOK linkMode = iota
	linkWrongHash
	linkUnknownID
)

// writeV02 writes a 0.2 chain: a decision, its result, a hosted-model step
// with delegation and repro members, an erasure marker, and the end record.
// With split true the chain is cut after the decision, so the result record
// starts a second part whose link points into the first.
func writeV02(t *testing.T, key ed25519.PrivateKey, mode linkMode, split bool) (p1, p2 []byte) {
	t.Helper()
	s := vectorSigner(t, PrivateKey{Ed25519: key})
	opts := vectorOptions()
	opts.FormatVersion = VersionV02
	var b1, b2 bytes.Buffer
	w, err := NewWriter(&b1, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	actor := &Actor{Type: "agent", ID: "refund-agent", Verified: false}
	dec, err := w.Append(Event{
		Type:   "example.decision",
		Actor:  actor,
		Tenant: &Tenant{ID: "tenant-acme", EndCustomer: "customer-7"},
		Action: &Action{Kind: "tool_call", Name: "issue_refund", Target: "mcp:billing", ArgsRawHash: h(`{"order_id":"ORD-1001","amount":"49.99"}`)},
		Decision: &Decision{
			Outcome: "allow", Reason: "under the refund limit", PolicyVersion: "rules-7", PolicyLayer: "end_customer",
		},
		Delegation: []Delegate{{ID: "user-42", Type: "user", Verified: false}, {ID: "refund-agent", Type: "agent", Verified: false}},
		Repro:      &Repro{Class: ReproExact, EngineBuildDigest: h("engine build 1"), PolicyDigest: h("policy bundle rules-7")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if split {
		w, err = ContinueWriter(&b2, s, w.State(), opts)
		if err != nil {
			t.Fatal(err)
		}
	}
	link := Link{Relation: RelResultOf, ID: dec.ID, Hash: dec.Hash}
	switch mode {
	case linkOK:
	case linkWrongHash:
		link.Hash = h("some other record")
	case linkUnknownID:
		link.ID = "01900000-0000-7000-8000-000000000000"
	}
	if _, err := w.Append(Event{
		Type:        "example.result",
		Actor:       actor,
		Action:      &Action{Kind: "tool_call", Name: "issue_refund", Target: "mcp:billing"},
		Decision:    &Decision{Outcome: "observed"},
		Links:       []Link{link},
		Correlation: &Correlation{RequestID: "req-1001"},
		Body:        map[string]any{"status": 200, "bytes": 212, "duration_ms": 140},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(Event{
		Type:     "example.model_call",
		Actor:    actor,
		Action:   &Action{Kind: "model_call", Name: "chat.completions", Target: "api.example-llm.test"},
		Decision: &Decision{Outcome: "observed"},
		Repro: &Repro{
			Class:                  ReproExact,
			TokenizerDigest:        h("tokenizer 1"),
			ChatTemplateDigest:     h("chat template 1"),
			EnvironmentAttestation: &Attestation{Type: "example-enclave", Digest: h("enclave measurement 1")},
			Model:                  &ReproModel{ID: "example-model-1", Params: map[string]any{"temperature": "0.2", "max_tokens": 256}, RequestHash: h("request-2"), BodyHash: h("response-2")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Erasure(ErasureBody{
		Erased: []ErasedItem{{Hash: h("request-2"), Role: "request"}, {Hash: h("response-2"), Role: "response"}},
		Method: ErasureDeleted, Reason: "subject_request", RequestRef: "dsr-2026-0007",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	return b1.Bytes(), b2.Bytes()
}

func writeTwoParts(t *testing.T, key ed25519.PrivateKey) ([]byte, []byte) {
	t.Helper()
	s, err := NewEd25519Signer(key)
	if err != nil {
		t.Fatal(err)
	}
	opts := vectorOptions()
	var p1, p2 bytes.Buffer
	w1, err := NewWriter(&p1, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	ev := vectorEvents()
	mustAppend(t, w1, ev[0])
	mustAppend(t, w1, ev[1])
	w2, err := ContinueWriter(&p2, s, w1.State(), opts)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, w2, ev[2])
	if _, err := w2.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	return p1.Bytes(), p2.Bytes()
}

// writeTorn returns a part that ends in half a record, the part that seals
// it after a crash, and the broken file a writer makes when it appends the
// next record straight after the torn bytes.
func writeTorn(t *testing.T, key ed25519.PrivateKey) (part1, part2, appended []byte) {
	t.Helper()
	s, err := NewEd25519Signer(key)
	if err != nil {
		t.Fatal(err)
	}
	opts := vectorOptions()
	var p1 bytes.Buffer
	w1, err := NewWriter(&p1, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	ev := vectorEvents()
	mustAppend(t, w1, ev[0])
	state := w1.State()
	var next bytes.Buffer
	wn, err := ContinueWriter(&next, s, state, opts)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, wn, ev[1])
	nextLines := lines(next.Bytes()) // 0 chain.part, 1 the record
	torn := nextLines[1][:len(nextLines[1])/2]
	part1 = append(bytes.Clone(p1.Bytes()), torn...)

	// The torn record never counted: the chain continues from state.
	var p2 bytes.Buffer
	w2, err := ContinueWriter(&p2, s, state, opts)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, w2, Event{Type: "example.recovered", Body: map[string]any{"last_seq": state.NextSeq - 1, "torn_bytes": len(torn)}})
	if _, err := w2.Seal(EndEndedUnexpectedly); err != nil {
		t.Fatal(err)
	}
	part2 = p2.Bytes()

	// What a writer without the fix produces: the next record on the torn line.
	var p3 bytes.Buffer
	w3, err := ContinueWriter(&p3, s, state, opts)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, w3, ev[2])
	appended = append(append(bytes.Clone(part1), lines(p3.Bytes())[1]...), '\n')
	return part1, part2, appended
}

func mustAppend(t *testing.T, w *Writer, e Event) {
	t.Helper()
	if _, err := w.Append(e); err != nil {
		t.Fatal(err)
	}
}

// lines splits a chain into records, each keeping its "\n".
func lines(b []byte) []string {
	return strings.SplitAfter(strings.TrimSuffix(string(b), "\n"), "\n")
}

func join(ls []string) []byte {
	var b strings.Builder
	for _, l := range ls {
		b.WriteString(l)
		if !strings.HasSuffix(l, "\n") {
			b.WriteString("\n")
		}
	}
	return []byte(b.String())
}

func replaceOnce(t *testing.T, s, old, repl string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("vector edit: %q not found", old)
	}
	return strings.Replace(s, old, repl, 1)
}

// vectorCase is one manifest entry.
type vectorCase struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Files       []string `json:"files"`
	TrustedKeys []string `json:"trusted_keys"`
	Expect      string   `json:"expect"` // "verified", "warnings" or "invalid"
	Problems    []string `json:"problems"`
	Warnings    []string `json:"warnings"`
}

type manifest struct {
	Format   string       `json:"format"`
	Keys     []vectorKey  `json:"keys"`
	Clock    string       `json:"clock"`
	Cases    []vectorCase `json:"cases"`
	Comments []string     `json:"comments"`
}

type vectorKey struct {
	File     string `json:"file"`
	KID      string `json:"kid"`
	SeedText string `json:"seed_text"`
}

func buildVectors(t *testing.T) (map[string][]byte, manifest) {
	t.Helper()
	files := map[string][]byte{}
	testKey, otherKey := seededKey(testKeySeedText), seededKey(otherKeySeedText)
	testPub, _ := testKey.Public().(ed25519.PublicKey)
	otherPub, _ := otherKey.Public().(ed25519.PublicKey)
	for name, pub := range map[string]PublicKey{"test-key.pub": {Ed25519: testPub}, "other-key.pub": {Ed25519: otherPub}} {
		b, err := MarshalPublicKeyPEM(pub)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = b
	}

	valid := writeChain(t, testKey)
	files["valid.jsonl"] = valid
	p1, p2 := writeTwoParts(t, testKey)
	files["part-1.jsonl"], files["part-2.jsonl"] = p1, p2
	files["resigned-other-key.jsonl"] = writeChain(t, otherKey)

	l := lines(valid) // 0 start, 1 model_call, 2 tool_call, 3 gap, 4 decision, 5 end
	edit := func(i int, f func(string) string) []byte {
		c := slices.Clone(l)
		c[i] = f(c[i])
		return join(c)
	}
	files["edited-field.jsonl"] = edit(2, func(s string) string { return replaceOnce(t, s, `"order_id":"ORD-1001"`, `"order_id":"ORD-9999"`) })
	files["edited-rehashed.jsonl"] = edit(2, func(s string) string {
		s = replaceOnce(t, s, `"order_id":"ORD-1001"`, `"order_id":"ORD-9999"`)
		var rec Record
		if err := json.Unmarshal([]byte(strings.TrimSuffix(s, "\n")), &rec); err != nil {
			t.Fatal(err)
		}
		_, newHash, err := hashRecord([]byte(strings.TrimSuffix(s, "\n")))
		if err != nil {
			t.Fatal(err)
		}
		return replaceOnce(t, s, `"hash":"`+rec.Hash+`"`, `"hash":"`+newHash+`"`)
	})
	files["deleted-record.jsonl"] = join(slices.Delete(slices.Clone(l), 2, 3))
	files["inserted-record.jsonl"] = join(slices.Insert(slices.Clone(l), 3, l[1]))
	reordered := slices.Clone(l)
	reordered[1], reordered[2] = reordered[2], reordered[1]
	files["reordered.jsonl"] = join(reordered)
	files["truncated-end.jsonl"] = join(l[:5])
	cut := slices.Clone(l[:6])
	cut[5] = cut[5][:len(cut[5])/2]
	files["truncated-line.jsonl"] = []byte(strings.Join(cut, ""))
	files["torn-part-1.jsonl"], files["torn-part-2.jsonl"], files["torn-then-appended.jsonl"] = writeTorn(t, testKey)
	files["alg-swapped.jsonl"] = edit(1, func(s string) string { return replaceOnce(t, s, `"alg":"Ed25519"`, `"alg":"none"`) })
	files["unknown-field.jsonl"] = edit(1, func(s string) string { return replaceOnce(t, s, `"body":`, `"note":"x","body":`) })
	files["float-number.jsonl"] = edit(1, func(s string) string { return replaceOnce(t, s, `"tokens_in":120`, `"tokens_in":120.5`) })
	files["duplicate-name.jsonl"] = edit(1, func(s string) string { return replaceOnce(t, s, `"seq":1,`, `"seq":1,"seq":1,`) })
	files["wrong-version.jsonl"] = edit(1, func(s string) string { return replaceOnce(t, s, `"v":"nocfort-adr/0.1"`, `"v":"nocfort-adr/9.9"`) })
	files["record-after-end.jsonl"] = join(append(slices.Clone(l), l[1]))

	// Hybrid (post-quantum) vectors.
	hybridKey := seededHybridKey(hybridKeySeedText)
	hybridPub := hybridKey.Public()
	hb, err := MarshalPublicKeyPEM(hybridPub)
	if err != nil {
		t.Fatal(err)
	}
	files["hybrid-key.pub"] = hb
	hybrid := writeChainWith(t, vectorSigner(t, hybridKey))
	files["hybrid-valid.jsonl"] = hybrid
	hl := lines(hybrid)
	flipSig := func(i, at int) []byte {
		c := slices.Clone(hl)
		var rec Record
		if err := json.Unmarshal([]byte(strings.TrimSuffix(c[i], "\n")), &rec); err != nil {
			t.Fatal(err)
		}
		sig, err := base64.RawURLEncoding.DecodeString(rec.Sig)
		if err != nil {
			t.Fatal(err)
		}
		sig[at] ^= 0x01
		c[i] = replaceOnce(t, c[i], rec.Sig, base64.RawURLEncoding.EncodeToString(sig))
		return join(c)
	}
	files["hybrid-ed25519-half-bad.jsonl"] = flipSig(1, 10)
	files["hybrid-mldsa-half-bad.jsonl"] = flipSig(1, ed25519.SignatureSize+10)
	// Someone who can forge Ed25519 relabels the end record as Ed25519-only
	// and signs it with the Ed25519 half alone.
	files["hybrid-downgraded.jsonl"] = func() []byte {
		c := slices.Clone(hl)
		last := len(c) - 1
		var rec Record
		if err := json.Unmarshal([]byte(strings.TrimSuffix(c[last], "\n")), &rec); err != nil {
			t.Fatal(err)
		}
		edited := replaceOnce(t, strings.TrimSuffix(c[last], "\n"), `"alg":"`+AlgHybrid+`"`, `"alg":"`+AlgEd25519+`"`)
		digest, newHash, err := hashRecord([]byte(edited))
		if err != nil {
			t.Fatal(err)
		}
		edSig := ed25519.Sign(hybridKey.Ed25519, signingInput(digest))
		edited = replaceOnce(t, edited, `"hash":"`+rec.Hash+`"`, `"hash":"`+newHash+`"`)
		edited = replaceOnce(t, edited, `"sig":"`+rec.Sig+`"`, `"sig":"`+base64.RawURLEncoding.EncodeToString(edSig)+`"`)
		c[last] = edited + "\n"
		return join(c)
	}()
	hk := []string{"hybrid-key.pub"}

	// NOCFort ADR 0.2 vectors.
	v02, _ := writeV02(t, testKey, linkOK, false)
	files["v02-valid.jsonl"] = v02
	files["v02-link-hash-mismatch.jsonl"], _ = writeV02(t, testKey, linkWrongHash, false)
	files["v02-link-unknown-id.jsonl"], _ = writeV02(t, testKey, linkUnknownID, false)
	files["v02-split-part-1.jsonl"], files["v02-split-part-2.jsonl"] = writeV02(t, testKey, linkOK, true)
	vl := lines(v02) // 0 start, 1 decision, 2 result, 3 model_call, 4 erasure, 5 end
	vedit := func(i int, f func(string) string) []byte {
		c := slices.Clone(vl)
		c[i] = f(c[i])
		return join(c)
	}
	mixed := slices.Clone(vl)
	mixed[3] = l[1] // a 0.1 record inside a 0.2 chain
	files["v02-mixed-versions.jsonl"] = join(mixed)
	files["v02-bad-repro-class.jsonl"] = vedit(1, func(s string) string {
		return replaceOnce(t, s, `"reproducibility_class":"exact"`, `"reproducibility_class":"maybe"`)
	})
	files["v02-erasure-no-items.jsonl"] = vedit(4, func(s string) string {
		i := strings.Index(s, `"erased":[`)
		j := strings.Index(s[i:], `],`) + i
		return s[:i] + `"erased":[` + s[j:]
	})
	files["v01-with-links.jsonl"] = edit(1, func(s string) string {
		return replaceOnce(t, s, `"body":`, `"links":[{"hash":"`+h("x")+`","id":"x","relation":"result_of"}],"body":`)
	})

	tk := []string{"test-key.pub"}
	m := manifest{
		Format: Version + " and " + VersionV02,
		Keys: []vectorKey{
			{File: "test-key.pub", KID: KeyID(testPub), SeedText: testKeySeedText},
			{File: "other-key.pub", KID: KeyID(otherPub), SeedText: otherKeySeedText},
			{File: "hybrid-key.pub", KID: hybridPub.KeyID(), SeedText: hybridKeySeedText},
		},
		Clock: "records are written at 2026-12-01T10:00:00Z plus 1.5 s per record; random bits come from ChaCha8 (Go math/rand/v2) seeded with \"nocfort\" padded with zero bytes to 32",
		Comments: []string{
			"Each key's private seed is SHA-256 of its seed_text (ASCII). These keys are public test keys: never use them for real records.",
			"The hybrid key's ML-DSA-87 seed is SHA-256 of its seed_text followed by \" ml-dsa\"; its ML-DSA signatures use the deterministic variant (FIPS 204) so the files are reproducible. Writers normally use the hedged variant, which verifies the same way.",
			"expect: verified = intact, sealed, trusted signer, no warnings (exit 0); warnings = intact with warnings (exit 3); invalid = problems found (exit 1).",
			"problems and warnings list the distinct codes a conforming verifier reports.",
		},
		Cases: []vectorCase{
			{Name: "valid", Description: "sealed chain: start, model call, tool call with context, gap, decision, end", Files: []string{"valid.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnGap}},
			{Name: "two-parts", Description: "the same events split into two parts", Files: []string{"part-1.jsonl", "part-2.jsonl"}, TrustedKeys: tk, Expect: "verified"},
			{Name: "first-part-only", Description: "part 1 alone looks unsealed", Files: []string{"part-1.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnUnsealed}},
			{Name: "second-part-only", Description: "part 2 alone: earlier parts not checked", Files: []string{"part-2.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnMissingStart}},
			{Name: "parts-out-of-order", Description: "part 2 given before part 1", Files: []string{"part-2.jsonl", "part-1.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeAfterEnd}, Warnings: []string{WarnMissingStart}},
			{Name: "no-trusted-key", Description: "valid chain checked without --key", Files: []string{"valid.jsonl"}, Expect: "warnings", Warnings: []string{WarnGap, WarnKeysFromFile}},
			{Name: "resigned-other-key", Description: "chain re-signed by another key, checked against the test key", Files: []string{"resigned-other-key.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeUnknownKey}, Warnings: []string{WarnGap}},
			{Name: "resigned-other-key-no-trusted-key", Description: "the re-signed chain passes integrity checks without --key, with a warning", Files: []string{"resigned-other-key.jsonl"}, Expect: "warnings", Warnings: []string{WarnGap, WarnKeysFromFile}},
			{Name: "edited-field", Description: "a tool argument edited", Files: []string{"edited-field.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeHashMismatch}, Warnings: []string{WarnGap}},
			{Name: "edited-rehashed", Description: "an edit with a recomputed hash but the old signature", Files: []string{"edited-rehashed.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeBadSignature, CodePrevHashMismatch}, Warnings: []string{WarnGap}},
			{Name: "deleted-record", Description: "one record removed", Files: []string{"deleted-record.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeSeqBreak}, Warnings: []string{WarnGap}},
			{Name: "inserted-record", Description: "a copy of an earlier record inserted", Files: []string{"inserted-record.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeSeqBreak}, Warnings: []string{WarnGap, WarnTimeBackwards}},
			{Name: "reordered", Description: "two records swapped", Files: []string{"reordered.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeSeqBreak}, Warnings: []string{WarnGap, WarnTimeBackwards}},
			{Name: "truncated-end", Description: "the end record cut off", Files: []string{"truncated-end.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnGap, WarnUnsealed}},
			{Name: "truncated-line", Description: "the last line cut in half, with no newline: a torn write, not a record", Files: []string{"truncated-line.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnGap, WarnTornLine, WarnUnsealed}},
			{Name: "torn-then-sealed", Description: "part 1 ends in a torn write; part 2 continues from the last whole record and seals the chain ended_unexpectedly", Files: []string{"torn-part-1.jsonl", "torn-part-2.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnTornLine}},
			{Name: "torn-then-appended", Description: "a record written straight after torn bytes, on the same line", Files: []string{"torn-then-appended.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeParseError}, Warnings: []string{WarnUnsealed}},
			{Name: "alg-swapped", Description: "alg changed to none", Files: []string{"alg-swapped.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeHashMismatch, CodeUnsupportedAlg}, Warnings: []string{WarnGap}},
			{Name: "unknown-field", Description: "a top-level member the spec does not define", Files: []string{"unknown-field.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeInvalidRecord, CodeSeqBreak}, Warnings: []string{WarnGap}},
			{Name: "float-number", Description: "a non-integer number", Files: []string{"float-number.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeParseError, CodeSeqBreak}, Warnings: []string{WarnGap}},
			{Name: "duplicate-name", Description: "a member name repeated", Files: []string{"duplicate-name.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeParseError, CodeSeqBreak}, Warnings: []string{WarnGap}},
			{Name: "wrong-version", Description: "an unknown format version", Files: []string{"wrong-version.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeBadVersion, CodeSeqBreak}, Warnings: []string{WarnGap}},
			{Name: "record-after-end", Description: "a record appended after the end record", Files: []string{"record-after-end.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeAfterEnd}, Warnings: []string{WarnGap}},
			{Name: "hybrid-valid", Description: "the valid chain signed with a hybrid Ed25519 + ML-DSA-87 key", Files: []string{"hybrid-valid.jsonl"}, TrustedKeys: hk, Expect: "warnings", Warnings: []string{WarnGap}},
			{Name: "hybrid-no-trusted-key", Description: "the hybrid chain checked without --key", Files: []string{"hybrid-valid.jsonl"}, Expect: "warnings", Warnings: []string{WarnGap, WarnKeysFromFile}},
			{Name: "hybrid-ed25519-half-bad", Description: "one bit of a record's Ed25519 half flipped; its ML-DSA half still verifies", Files: []string{"hybrid-ed25519-half-bad.jsonl"}, TrustedKeys: hk, Expect: "invalid", Problems: []string{CodeBadSignature}, Warnings: []string{WarnGap}},
			{Name: "hybrid-mldsa-half-bad", Description: "one bit of a record's ML-DSA half flipped; its Ed25519 half still verifies", Files: []string{"hybrid-mldsa-half-bad.jsonl"}, TrustedKeys: hk, Expect: "invalid", Problems: []string{CodeBadSignature}, Warnings: []string{WarnGap}},
			{Name: "hybrid-downgraded", Description: "the end record relabelled Ed25519, rehashed and signed with the Ed25519 half alone", Files: []string{"hybrid-downgraded.jsonl"}, TrustedKeys: hk, Expect: "invalid", Problems: []string{CodeAlgKeyMismatch}, Warnings: []string{WarnGap}},
			{Name: "v02-valid", Description: "0.2 chain: decision, result linked to it, model step with delegation and repro members, erasure marker, end", Files: []string{"v02-valid.jsonl"}, TrustedKeys: tk, Expect: "verified"},
			{Name: "v02-link-hash-mismatch", Description: "the result record's link names the decision's id with another record's hash", Files: []string{"v02-link-hash-mismatch.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnLinkHashMismatch}},
			{Name: "v02-link-unknown-id", Description: "the result record's link names an id that is not in the chain", Files: []string{"v02-link-unknown-id.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnLinkUnresolved}},
			{Name: "v02-split-parts", Description: "the 0.2 chain in two parts; the result record in part 2 links to the decision in part 1", Files: []string{"v02-split-part-1.jsonl", "v02-split-part-2.jsonl"}, TrustedKeys: tk, Expect: "verified"},
			{Name: "v02-second-part-only", Description: "part 2 alone: the link cannot be checked, which is a warning and not damage", Files: []string{"v02-split-part-2.jsonl"}, TrustedKeys: tk, Expect: "warnings", Warnings: []string{WarnMissingStart, WarnLinkUnresolved}},
			{Name: "v02-mixed-versions", Description: "a 0.1 record inside a 0.2 chain", Files: []string{"v02-mixed-versions.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeBadVersion, CodeSeqBreak}},
			{Name: "v02-bad-repro-class", Description: "reproducibility_class outside the allowed values", Files: []string{"v02-bad-repro-class.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeInvalidRecord, CodeSeqBreak}, Warnings: []string{WarnLinkUnresolved}},
			{Name: "v02-erasure-no-items", Description: "an adr.erasure record that names nothing", Files: []string{"v02-erasure-no-items.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeInvalidRecord, CodeSeqBreak}},
			{Name: "v01-with-links", Description: "a 0.1 record carrying the 0.2 links member", Files: []string{"v01-with-links.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeInvalidRecord, CodeSeqBreak}, Warnings: []string{WarnGap}},
			{Name: "hybrid-against-ed25519-key", Description: "the hybrid chain checked against an Ed25519-only key", Files: []string{"hybrid-valid.jsonl"}, TrustedKeys: tk, Expect: "invalid", Problems: []string{CodeUnknownKey}, Warnings: []string{WarnGap}},
		},
	}
	return files, m
}

func TestVectors(t *testing.T) {
	files, m := buildVectors(t)
	mb, err := json.Marshal(m, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	mb = append(mb, '\n')
	files["manifest.json"] = mb

	if *update {
		if err := os.MkdirAll(vectorsDir, 0o750); err != nil {
			t.Fatal(err)
		}
		for name, b := range files {
			if err := os.WriteFile(filepath.Join(vectorsDir, name), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("files_match_generator", func(t *testing.T) {
		for name, want := range files {
			got, err := os.ReadFile(filepath.Join(vectorsDir, name)) //nolint:gosec // names come from the generator above
			if err != nil {
				t.Fatalf("%v (run with -update to regenerate)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s differs from the generator output; run with -update and review the diff", name)
			}
		}
	})

	for _, c := range m.Cases {
		t.Run(c.Name, func(t *testing.T) {
			keys := map[string]PublicKey{}
			for _, k := range c.TrustedKeys {
				pub, err := ReadPublicKeyFile(filepath.Join(vectorsDir, k))
				if err != nil {
					t.Fatal(err)
				}
				keys[pub.KeyID()] = pub
			}
			var paths []string
			for _, f := range c.Files {
				paths = append(paths, filepath.Join(vectorsDir, f))
			}
			rep, err := VerifyFiles(paths, VerifyOptions{TrustedKeys: keys})
			if err != nil {
				t.Fatal(err)
			}
			gotP, gotW := codes(rep.Problems), codes(rep.Warnings)
			if !slices.Equal(gotP, sorted(c.Problems)) {
				t.Errorf("problems = %v, want %v\n%v", gotP, sorted(c.Problems), rep.Problems)
			}
			if !slices.Equal(gotW, sorted(c.Warnings)) {
				t.Errorf("warnings = %v, want %v\n%v", gotW, sorted(c.Warnings), rep.Warnings)
			}
			var got string
			switch {
			case !rep.Intact():
				got = "invalid"
			case !rep.Clean():
				got = "warnings"
			default:
				got = "verified"
			}
			if got != c.Expect {
				t.Errorf("verdict = %s, want %s", got, c.Expect)
			}
			// VerifyParts on the same bytes gives the same report.
			var parts []Part
			for _, p := range paths {
				b, err := os.ReadFile(p) //nolint:gosec // test vector path
				if err != nil {
					t.Fatal(err)
				}
				parts = append(parts, Part{Name: p, R: bytes.NewReader(b)})
			}
			rep2, err := VerifyParts(parts, VerifyOptions{TrustedKeys: keys})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rep, rep2) {
				t.Errorf("VerifyParts differs from VerifyFiles:\n%+v\n%+v", rep2, rep)
			}
		})
	}
}

func codes(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		if !slices.Contains(out, f.Code) {
			out = append(out, f.Code)
		}
	}
	slices.Sort(out)
	return out
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}
