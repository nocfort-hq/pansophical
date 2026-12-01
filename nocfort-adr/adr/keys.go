// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
)

// Signer signs records. Implementations must be safe for use by one Writer.
type Signer interface {
	Alg() string
	KeyID() string
	PublicKey() ed25519.PublicKey
	Sign(msg []byte) ([]byte, error)
}

// Ed25519Signer signs with an in-memory Ed25519 private key.
type Ed25519Signer struct {
	priv ed25519.PrivateKey
	kid  string
}

// NewEd25519Signer returns a signer whose key ID is KeyID(public key).
func NewEd25519Signer(priv ed25519.PrivateKey) (*Ed25519Signer, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("ed25519 private key has the wrong size")
	}
	pub, _ := priv.Public().(ed25519.PublicKey) // always ed25519.PublicKey for ed25519.PrivateKey
	return &Ed25519Signer{priv: priv, kid: KeyID(pub)}, nil
}

// Alg returns "Ed25519".
func (s *Ed25519Signer) Alg() string { return AlgEd25519 }

// KeyID returns the key ID written to the kid field.
func (s *Ed25519Signer) KeyID() string { return s.kid }

// PublicKey returns the public half of the key.
func (s *Ed25519Signer) PublicKey() ed25519.PublicKey {
	pub, _ := s.priv.Public().(ed25519.PublicKey)
	return pub
}

// Sign signs msg with Ed25519.
func (s *Ed25519Signer) Sign(msg []byte) ([]byte, error) {
	sig, err := s.priv.Sign(nil, msg, crypto.Hash(0))
	if err != nil {
		return nil, fmt.Errorf("ed25519 sign: %w", err)
	}
	return sig, nil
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

// MarshalPrivateKeyPEM encodes a private key as PKCS#8 PEM.
func MarshalPrivateKeyPEM(priv ed25519.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// MarshalPublicKeyPEM encodes a public key as PKIX PEM.
func MarshalPublicKeyPEM(pub ed25519.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("marshal public key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// ParsePrivateKeyPEM decodes a PKCS#8 PEM Ed25519 private key.
func ParsePrivateKeyPEM(b []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("not a PEM \"PRIVATE KEY\" block")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not Ed25519")
	}
	return priv, nil
}

// ParsePublicKeyPEM decodes a PKIX PEM Ed25519 public key.
func ParsePublicKeyPEM(b []byte) (ed25519.PublicKey, error) {
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("not a PEM \"PUBLIC KEY\" block")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse public key: %w", err)
	}
	pub, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("public key is not Ed25519")
	}
	return pub, nil
}

// WriteKeyPair writes priv to privPath (mode 0600) and the public key to
// pubPath (mode 0644). It refuses to overwrite existing files.
func WriteKeyPair(privPath, pubPath string, priv ed25519.PrivateKey) error {
	privPEM, err := MarshalPrivateKeyPEM(priv)
	if err != nil {
		return err
	}
	pub, _ := priv.Public().(ed25519.PublicKey)
	pubPEM, err := MarshalPublicKeyPEM(pub)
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

func writeNew(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // path is chosen by the user running the CLI
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

// ReadPrivateKeyFile loads a PKCS#8 PEM private key from disk.
func ReadPrivateKeyFile(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is chosen by the user running the CLI
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParsePrivateKeyPEM(b)
}

// ReadPublicKeyFile loads a PKIX PEM public key from disk.
func ReadPublicKeyFile(path string) (ed25519.PublicKey, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is chosen by the user running the CLI
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParsePublicKeyPEM(b)
}

func encodePublicKey(pub ed25519.PublicKey) string {
	return base64.RawURLEncoding.EncodeToString(pub)
}

func decodePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("public_key is not a 32-byte base64url value")
	}
	return ed25519.PublicKey(b), nil
}
