// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"crypto"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// mldsaContext is the ML-DSA context string for NOCFort ADR signatures
// (SPEC section 4).
const mldsaContext = "nocfort-adr"

// Sizes of the hybrid encodings (SPEC sections 3.3 and 4).
const (
	hybridPublicKeySize = ed25519.PublicKeySize + mldsa.MLDSA87PublicKeySize
	hybridSignatureSize = ed25519.SignatureSize + mldsa.MLDSA87SignatureSize
)

// PublicKey is a key that verifies records: Ed25519 alone, or hybrid
// Ed25519 + ML-DSA-87 when MLDSA is set. A key fixes its algorithm: a hybrid
// key never accepts an Ed25519-only signature.
type PublicKey struct {
	Ed25519 ed25519.PublicKey
	MLDSA   *mldsa.PublicKey
}

// Alg is the record "alg" this key verifies.
func (k PublicKey) Alg() string {
	if k.MLDSA != nil {
		return AlgHybrid
	}
	return AlgEd25519
}

// KeyID is the default key ID (SPEC section 5).
func (k PublicKey) KeyID() string {
	if k.MLDSA == nil {
		return KeyID(k.Ed25519)
	}
	sum := sha256.Sum256(k.raw())
	return "hybrid:" + hex.EncodeToString(sum[:16])
}

// Equal reports whether both keys are the same, algorithm included.
func (k PublicKey) Equal(o PublicKey) bool {
	if !k.Ed25519.Equal(o.Ed25519) || (k.MLDSA == nil) != (o.MLDSA == nil) {
		return false
	}
	return k.MLDSA == nil || k.MLDSA.Equal(o.MLDSA)
}

// raw is the public_key bytes: the Ed25519 key, then the ML-DSA key.
func (k PublicKey) raw() []byte {
	out := append([]byte(nil), k.Ed25519...)
	if k.MLDSA != nil {
		out = append(out, k.MLDSA.Bytes()...)
	}
	return out
}

func (k PublicKey) encode() string { return base64.RawURLEncoding.EncodeToString(k.raw()) }

// verify checks sig over the signing input msg. Both halves of a hybrid
// signature must verify.
func (k PublicKey) verify(msg, sig []byte) bool {
	if len(k.Ed25519) != ed25519.PublicKeySize {
		return false
	}
	if k.MLDSA == nil {
		return len(sig) == ed25519.SignatureSize && ed25519.Verify(k.Ed25519, msg, sig)
	}
	if len(sig) != hybridSignatureSize {
		return false
	}
	edSig, pqSig := sig[:ed25519.SignatureSize], sig[ed25519.SignatureSize:]
	edOK := ed25519.Verify(k.Ed25519, msg, edSig)
	pqOK := mldsa.Verify(k.MLDSA, msg, pqSig, &mldsa.Options{Context: mldsaContext}) == nil
	return edOK && pqOK
}

// decodeKey decodes a public_key value declared with alg.
func decodeKey(alg, s string) (PublicKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return PublicKey{}, errors.New("public_key is not base64url without padding")
	}
	switch {
	case alg == AlgEd25519 && len(b) == ed25519.PublicKeySize:
		return PublicKey{Ed25519: ed25519.PublicKey(b)}, nil
	case alg == AlgHybrid && len(b) == hybridPublicKeySize:
		pq, err := mldsa.NewPublicKey(mldsa.MLDSA87(), b[ed25519.PublicKeySize:])
		if err != nil {
			return PublicKey{}, fmt.Errorf("public_key: %w", err)
		}
		return PublicKey{Ed25519: ed25519.PublicKey(b[:ed25519.PublicKeySize]), MLDSA: pq}, nil
	default:
		return PublicKey{}, fmt.Errorf("unsupported algorithm %q or wrong public_key size", alg)
	}
}

// PrivateKey signs records: Ed25519 alone, or hybrid when MLDSA is set.
type PrivateKey struct {
	Ed25519 ed25519.PrivateKey
	MLDSA   *mldsa.PrivateKey
}

// Public returns the matching public key.
func (k PrivateKey) Public() PublicKey {
	pub, _ := k.Ed25519.Public().(ed25519.PublicKey) // always ed25519.PublicKey
	out := PublicKey{Ed25519: pub}
	if k.MLDSA != nil {
		out.MLDSA = k.MLDSA.PublicKey()
	}
	return out
}

// GenerateHybridKey creates an Ed25519 + ML-DSA-87 key pair from the
// operating system's random source.
func GenerateHybridKey() (PrivateKey, error) {
	_, ed, err := ed25519.GenerateKey(nil)
	if err != nil {
		return PrivateKey{}, fmt.Errorf("generate ed25519 key: %w", err)
	}
	return AddMLDSA(PrivateKey{Ed25519: ed})
}

// AddMLDSA returns k with a new ML-DSA-87 key added, turning an Ed25519
// key into a hybrid one. The Ed25519 half is kept.
func AddMLDSA(k PrivateKey) (PrivateKey, error) {
	if len(k.Ed25519) != ed25519.PrivateKeySize {
		return PrivateKey{}, errors.New("ed25519 private key has the wrong size")
	}
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return PrivateKey{}, fmt.Errorf("generate ml-dsa key: %w", err)
	}
	return PrivateKey{Ed25519: k.Ed25519, MLDSA: pq}, nil
}

// Signer signs records. Implementations must be safe for use by one Writer.
type Signer interface {
	Alg() string
	KeyID() string
	PublicKey() PublicKey
	Sign(msg []byte) ([]byte, error)
}

// KeySigner signs with an in-memory private key.
type KeySigner struct {
	priv PrivateKey
	pub  PublicKey
	kid  string
	// deterministic selects ML-DSA's deterministic variant, so test
	// vectors are reproducible. Real records use the hedged default.
	deterministic bool
}

// NewSigner returns a signer for an Ed25519 or hybrid private key, whose
// key ID is the key's default ID.
func NewSigner(priv PrivateKey) (*KeySigner, error) {
	if len(priv.Ed25519) != ed25519.PrivateKeySize {
		return nil, errors.New("ed25519 private key has the wrong size")
	}
	if priv.MLDSA != nil && priv.MLDSA.PublicKey().Parameters() != mldsa.MLDSA87() {
		return nil, errors.New("ml-dsa key must use the ML-DSA-87 parameters")
	}
	pub := priv.Public()
	return &KeySigner{priv: priv, pub: pub, kid: pub.KeyID()}, nil
}

// NewEd25519Signer returns a signer for an Ed25519-only key.
func NewEd25519Signer(priv ed25519.PrivateKey) (*KeySigner, error) {
	return NewSigner(PrivateKey{Ed25519: priv})
}

// Alg returns "Ed25519" or "Ed25519+ML-DSA-87".
func (s *KeySigner) Alg() string { return s.pub.Alg() }

// KeyID returns the key ID written to the kid field.
func (s *KeySigner) KeyID() string { return s.kid }

// PublicKey returns the public half of the key.
func (s *KeySigner) PublicKey() PublicKey { return s.pub }

// Sign signs msg: an Ed25519 signature, followed by an ML-DSA-87 signature
// for a hybrid key.
func (s *KeySigner) Sign(msg []byte) ([]byte, error) {
	sig, err := s.priv.Ed25519.Sign(nil, msg, crypto.Hash(0))
	if err != nil {
		return nil, fmt.Errorf("ed25519 sign: %w", err)
	}
	if s.priv.MLDSA == nil {
		return sig, nil
	}
	opts := &mldsa.Options{Context: mldsaContext}
	var pq []byte
	if s.deterministic {
		pq, err = s.priv.MLDSA.SignDeterministic(msg, opts)
	} else {
		pq, err = s.priv.MLDSA.Sign(nil, msg, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("ml-dsa sign: %w", err)
	}
	return append(sig, pq...), nil
}

// KeyID returns the default key ID for an Ed25519 public key:
// "ed25519:" + hex of the first 16 bytes of SHA-256 over the raw key.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(sum[:16])
}

// GenerateKey creates an Ed25519 key pair from rand (crypto/rand.Reader when nil).
func GenerateKey(rand io.Reader) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand)
	if err != nil {
		return nil, nil, fmt.Errorf("generate ed25519 key: %w", err)
	}
	return pub, priv, nil
}

// MarshalPrivateKeyPEM encodes a private key as one PKCS#8 PEM block per
// half: Ed25519, then ML-DSA-87 for a hybrid key.
func MarshalPrivateKeyPEM(priv PrivateKey) ([]byte, error) {
	parts := []any{priv.Ed25519}
	if priv.MLDSA != nil {
		parts = append(parts, priv.MLDSA)
	}
	var out []byte
	for _, p := range parts {
		der, err := x509.MarshalPKCS8PrivateKey(p)
		if err != nil {
			return nil, fmt.Errorf("marshal private key: %w", err)
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})...)
	}
	return out, nil
}

// MarshalPublicKeyPEM encodes a public key as one PKIX PEM block per half.
func MarshalPublicKeyPEM(pub PublicKey) ([]byte, error) {
	parts := []any{pub.Ed25519}
	if pub.MLDSA != nil {
		parts = append(parts, pub.MLDSA)
	}
	var out []byte
	for _, p := range parts {
		der, err := x509.MarshalPKIXPublicKey(p)
		if err != nil {
			return nil, fmt.Errorf("marshal public key: %w", err)
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})...)
	}
	return out, nil
}

// pemBlocks decodes one or two PEM blocks of the given type and refuses
// anything else in the file.
func pemBlocks(b []byte, typ string) ([][]byte, error) {
	var ders [][]byte
	for {
		block, rest := pem.Decode(b)
		if block == nil {
			break
		}
		if block.Type != typ {
			return nil, fmt.Errorf("not a PEM %q block", typ)
		}
		ders = append(ders, block.Bytes)
		b = rest
	}
	if len(ders) == 0 || len(ders) > 2 {
		return nil, fmt.Errorf("want one or two PEM %q blocks, found %d", typ, len(ders))
	}
	return ders, nil
}

// ParsePrivateKeyPEM decodes an Ed25519 private key, optionally followed
// by an ML-DSA-87 private key, each a PKCS#8 PEM block.
func ParsePrivateKeyPEM(b []byte) (PrivateKey, error) {
	ders, err := pemBlocks(b, "PRIVATE KEY")
	if err != nil {
		return PrivateKey{}, err
	}
	k, err := x509.ParsePKCS8PrivateKey(ders[0])
	if err != nil {
		return PrivateKey{}, fmt.Errorf("parse private key: %w", err)
	}
	ed, ok := k.(ed25519.PrivateKey)
	if !ok {
		return PrivateKey{}, errors.New("first private key is not Ed25519")
	}
	out := PrivateKey{Ed25519: ed}
	if len(ders) == 2 {
		k, err := x509.ParsePKCS8PrivateKey(ders[1])
		if err != nil {
			return PrivateKey{}, fmt.Errorf("parse ml-dsa private key: %w", err)
		}
		pq, ok := k.(*mldsa.PrivateKey)
		if !ok || pq.PublicKey().Parameters() != mldsa.MLDSA87() {
			return PrivateKey{}, errors.New("second private key is not ML-DSA-87")
		}
		out.MLDSA = pq
	}
	return out, nil
}

// ParsePublicKeyPEM decodes an Ed25519 public key, optionally followed by
// an ML-DSA-87 public key, each a PKIX PEM block.
func ParsePublicKeyPEM(b []byte) (PublicKey, error) {
	ders, err := pemBlocks(b, "PUBLIC KEY")
	if err != nil {
		return PublicKey{}, err
	}
	k, err := x509.ParsePKIXPublicKey(ders[0])
	if err != nil {
		return PublicKey{}, fmt.Errorf("parse public key: %w", err)
	}
	ed, ok := k.(ed25519.PublicKey)
	if !ok {
		return PublicKey{}, errors.New("first public key is not Ed25519")
	}
	out := PublicKey{Ed25519: ed}
	if len(ders) == 2 {
		k, err := x509.ParsePKIXPublicKey(ders[1])
		if err != nil {
			return PublicKey{}, fmt.Errorf("parse ml-dsa public key: %w", err)
		}
		pq, ok := k.(*mldsa.PublicKey)
		if !ok || pq.Parameters() != mldsa.MLDSA87() {
			return PublicKey{}, errors.New("second public key is not ML-DSA-87")
		}
		out.MLDSA = pq
	}
	return out, nil
}

// WriteKeyPair writes priv to privPath (mode 0600) and the public key to
// pubPath (mode 0644). It refuses to overwrite existing files.
func WriteKeyPair(privPath, pubPath string, priv PrivateKey) error {
	privPEM, pubPEM, err := keyPairPEM(priv)
	if err != nil {
		return err
	}
	if err := writeNew(privPath, privPEM, 0o600); err != nil {
		return err
	}
	if err := writeNew(pubPath, pubPEM, 0o644); err != nil {
		return errors.Join(err, os.Remove(privPath))
	}
	return nil
}

// ReplaceKeyPair replaces both key files with priv, each written to a new
// file first and renamed into place, so a crash leaves either the old or
// the new file, never half of one.
func ReplaceKeyPair(privPath, pubPath string, priv PrivateKey) error {
	privPEM, pubPEM, err := keyPairPEM(priv)
	if err != nil {
		return err
	}
	if err := replaceFile(privPath, privPEM, 0o600); err != nil {
		return err
	}
	return replaceFile(pubPath, pubPEM, 0o644)
}

func keyPairPEM(priv PrivateKey) (privPEM, pubPEM []byte, err error) {
	privPEM, err = MarshalPrivateKeyPEM(priv)
	if err != nil {
		return nil, nil, err
	}
	pubPEM, err = MarshalPublicKeyPEM(priv.Public())
	if err != nil {
		return nil, nil, err
	}
	return privPEM, pubPEM, nil
}

func replaceFile(path string, data []byte, mode os.FileMode) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".new")
	_ = os.Remove(tmp) // a leftover from an earlier crash
	if err := writeNew(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(fmt.Errorf("replace %s: %w", path, err), os.Remove(tmp))
	}
	return nil
}

func writeNew(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // path is chosen by the user running the CLI
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync %s: %w", path, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

// ReadPrivateKeyFile loads a private key file (one or two PKCS#8 PEM blocks).
func ReadPrivateKeyFile(path string) (PrivateKey, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is chosen by the user running the CLI
	if err != nil {
		return PrivateKey{}, fmt.Errorf("read %s: %w", path, err)
	}
	return ParsePrivateKeyPEM(b)
}

// ReadPublicKeyFile loads a public key file (one or two PKIX PEM blocks).
func ReadPublicKeyFile(path string) (PublicKey, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is chosen by the user running the CLI
	if err != nil {
		return PublicKey{}, fmt.Errorf("read %s: %w", path, err)
	}
	return ParsePublicKeyPEM(b)
}
