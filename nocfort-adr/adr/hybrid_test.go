// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func hybridTestSigner(t *testing.T) *KeySigner {
	t.Helper()
	s, err := NewSigner(seededHybridKey(hybridKeySeedText))
	if err != nil {
		t.Fatal(err)
	}
	return s // hedged ML-DSA, as real records use
}

func TestHybrid_chain_round_trip(t *testing.T) {
	s := hybridTestSigner(t)
	if s.Alg() != AlgHybrid || !regexp.MustCompile(`^hybrid:[0-9a-f]{32}$`).MatchString(s.KeyID()) {
		t.Fatalf("alg %q kid %q", s.Alg(), s.KeyID())
	}
	var buf bytes.Buffer
	w, err := NewWriter(&buf, s, WriterOptions{Producer: Producer{Name: "t", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := w.Append(vectorEvents()[1])
	if err != nil {
		t.Fatal(err)
	}
	if sig, _ := base64.RawURLEncoding.DecodeString(rec.Sig); len(sig) != hybridSignatureSize {
		t.Fatalf("signature is %d bytes, want %d", len(sig), hybridSignatureSize)
	}
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	if rep := verifyBytes(t, buf.Bytes(), trusted(s)); !rep.Clean() {
		t.Fatalf("hybrid chain not clean: %v %v", rep.Problems, rep.Warnings)
	}
	// Without a trusted key the hybrid key declared in the file is used.
	if rep := verifyBytes(t, buf.Bytes(), VerifyOptions{}); !rep.Intact() || !hasCode(rep.Warnings, WarnKeysFromFile) {
		t.Fatalf("problems %v warnings %v", rep.Problems, rep.Warnings)
	}
}

func TestHybrid_Ed25519_half_of_a_hybrid_key_is_not_trusted_alone(t *testing.T) {
	// A record signed by the Ed25519 half alone, under the hybrid key's ID,
	// is refused even though the Ed25519 signature is valid.
	hk := seededHybridKey(hybridKeySeedText)
	ed, err := NewEd25519Signer(hk.Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := NewWriter(&buf, kidOverride{ed, hk.Public().KeyID()}, WriterOptions{Producer: Producer{Name: "t", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Seal(EndCompleted); err != nil {
		t.Fatal(err)
	}
	opts := VerifyOptions{TrustedKeys: map[string]PublicKey{hk.Public().KeyID(): hk.Public()}}
	rep := verifyBytes(t, buf.Bytes(), opts)
	if !hasCode(rep.Problems, CodeAlgKeyMismatch) {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

// kidOverride signs with an Ed25519 key but claims another key ID.
type kidOverride struct {
	*KeySigner
	kid string
}

func (k kidOverride) KeyID() string { return k.kid }

func TestHybrid_signature_sizes_and_halves(t *testing.T) {
	pub := seededHybridKey(hybridKeySeedText).Public()
	s := hybridTestSigner(t)
	msg := signingInput(make([]byte, 32))
	sig, err := s.Sign(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !pub.verify(msg, sig) {
		t.Fatal("valid hybrid signature rejected")
	}
	for name, bad := range map[string][]byte{
		"empty":          nil,
		"ed25519 only":   sig[:ed25519.SignatureSize],
		"one byte short": sig[:len(sig)-1],
		"one byte long":  append(bytes.Clone(sig), 0),
	} {
		if pub.verify(msg, bad) {
			t.Errorf("%s accepted", name)
		}
	}
	other, _ := NewSigner(seededHybridKey(otherKeySeedText))
	sig2, _ := other.Sign(msg)
	mixed := append(bytes.Clone(sig[:ed25519.SignatureSize]), sig2[ed25519.SignatureSize:]...)
	if pub.verify(msg, mixed) {
		t.Error("Ed25519 half from this key with another key's ML-DSA half accepted")
	}
}

func TestHybrid_decodeKey(t *testing.T) {
	pub := seededHybridKey(hybridKeySeedText).Public()
	got, err := decodeKey(AlgHybrid, pub.encode())
	if err != nil || !got.Equal(pub) {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := decodeKey(AlgEd25519, pub.encode()); err == nil {
		t.Error("hybrid key accepted as Ed25519")
	}
	edOnly := PublicKey{Ed25519: pub.Ed25519}
	if _, err := decodeKey(AlgHybrid, edOnly.encode()); err == nil {
		t.Error("Ed25519 key accepted as hybrid")
	}
	if _, err := decodeKey("ML-DSA-87", pub.encode()); err == nil {
		t.Error("unknown algorithm accepted")
	}
	if pub.Equal(edOnly) || edOnly.Equal(pub) {
		t.Error("hybrid key equals its Ed25519 half")
	}
}

func TestHybrid_NewSigner_requires_MLDSA87(t *testing.T) {
	pq, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSigner(PrivateKey{Ed25519: seededKey(testKeySeedText), MLDSA: pq}); err == nil {
		t.Fatal("ML-DSA-65 key accepted")
	}
	if _, err := NewSigner(PrivateKey{MLDSA: seededHybridKey(testKeySeedText).MLDSA}); err == nil {
		t.Fatal("key without an Ed25519 half accepted")
	}
}

func TestHybrid_key_files(t *testing.T) {
	dir := t.TempDir()
	privPath, pubPath := filepath.Join(dir, "k.key"), filepath.Join(dir, "k.pub")
	ed := PrivateKey{Ed25519: seededKey(testKeySeedText)}
	if err := WriteKeyPair(privPath, pubPath, ed); err != nil {
		t.Fatal(err)
	}
	upgraded, err := AddMLDSA(ed)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReplaceKeyPair(privPath, pubPath, upgraded); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPrivateKeyFile(privPath)
	if err != nil || !got.Public().Equal(upgraded.Public()) || !got.Ed25519.Equal(ed.Ed25519) {
		t.Fatalf("upgraded key: %v", err)
	}
	pub, err := ReadPublicKeyFile(pubPath)
	if err != nil || pub.Alg() != AlgHybrid {
		t.Fatalf("upgraded public key: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(privPath); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("private key mode after replace: %v %v", fi.Mode(), err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("leftover files after replace: %v", entries)
	}
	// Three blocks, or the halves in the wrong order, are refused.
	privPEM, _ := os.ReadFile(privPath) //nolint:gosec // test temp file
	if _, err := ParsePrivateKeyPEM(append(bytes.Clone(privPEM), privPEM[:strings.Index(string(privPEM), "-----END")+len("-----END PRIVATE KEY-----\n")]...)); err == nil {
		t.Error("three private key blocks accepted")
	}
	blocks := strings.SplitAfter(string(privPEM), "-----END PRIVATE KEY-----\n")
	if _, err := ParsePrivateKeyPEM([]byte(blocks[1] + blocks[0])); err == nil {
		t.Error("ML-DSA block first accepted")
	}
}

func BenchmarkAppendHybrid(b *testing.B) {
	s, err := NewSigner(seededHybridKey(hybridKeySeedText))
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
