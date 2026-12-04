// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Home is Pansophical's folder: $PANSOPHICAL_HOME, else ~/.pansophical.
func Home() (string, error) {
	if h := os.Getenv("PANSOPHICAL_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home folder (set PANSOPHICAL_HOME): %w", err)
	}
	return filepath.Join(home, ".pansophical"), nil
}

// DefaultOut is where sessions go without --out: $PANSOPHICAL_OUT, else
// <home>/sessions.
func DefaultOut() (string, error) {
	if o := os.Getenv("PANSOPHICAL_OUT"); o != "" {
		return o, nil
	}
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "sessions"), nil
}

// DefaultKeyPaths returns <home>/keys/default.key and default.pub.
func DefaultKeyPaths() (privPath, pubPath string, err error) {
	h, err := Home()
	if err != nil {
		return "", "", err
	}
	dir := filepath.Join(h, "keys")
	return filepath.Join(dir, "default.key"), filepath.Join(dir, "default.pub"), nil
}

// KeyChange says what LoadOrCreateKey did to the default key files.
type KeyChange int

const (
	// KeyLoaded: the existing key was used as it is.
	KeyLoaded KeyChange = iota
	// KeyCreated: a new hybrid key pair was written.
	KeyCreated
	// KeyUpgraded: an Ed25519-only key got an ML-DSA-87 half (decision
	// note 0008); its key ID changed.
	KeyUpgraded
)

// LoadOrCreateKey loads the default private key at privPath. With no key
// files it creates a hybrid (Ed25519 + ML-DSA-87) pair; an Ed25519-only key
// is upgraded to hybrid in place, keeping its Ed25519 half.
func LoadOrCreateKey(privPath, pubPath string) (adr.PrivateKey, KeyChange, error) {
	priv, err := adr.ReadPrivateKeyFile(privPath)
	switch {
	case err == nil && priv.MLDSA != nil:
		return priv, KeyLoaded, nil
	case err == nil:
		priv, err = adr.AddMLDSA(priv)
		if err != nil {
			return adr.PrivateKey{}, KeyLoaded, fmt.Errorf("signing key: %w", err)
		}
		if err := adr.ReplaceKeyPair(privPath, pubPath, priv); err != nil {
			return adr.PrivateKey{}, KeyLoaded, fmt.Errorf("signing key: %w", err)
		}
		return priv, KeyUpgraded, nil
	case !errors.Is(err, os.ErrNotExist):
		return adr.PrivateKey{}, KeyLoaded, fmt.Errorf("signing key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(privPath), 0o700); err != nil {
		return adr.PrivateKey{}, KeyLoaded, fmt.Errorf("create key folder: %w", err)
	}
	priv, err = adr.GenerateHybridKey()
	if err != nil {
		return adr.PrivateKey{}, KeyLoaded, fmt.Errorf("signing key: %w", err)
	}
	if err := adr.WriteKeyPair(privPath, pubPath, priv); err != nil {
		return adr.PrivateKey{}, KeyLoaded, fmt.Errorf("signing key: %w", err)
	}
	return priv, KeyCreated, nil
}

// DefaultRecordingKeyPaths returns <home>/keys/recording.key and
// recording.pub, the key pair that encrypts recordings (decision note 0008).
func DefaultRecordingKeyPaths() (privPath, pubPath string, err error) {
	h, err := Home()
	if err != nil {
		return "", "", err
	}
	dir := filepath.Join(h, "keys")
	return filepath.Join(dir, "recording.key"), filepath.Join(dir, "recording.pub"), nil
}

// LoadOrCreateRecordingKey returns the public key to encrypt recordings to.
// If only the public key file exists (a machine that records but must not
// read), it is used as it is. With neither file, a new pair is created and
// created is true.
func LoadOrCreateRecordingKey(privPath, pubPath string) (pub *vault.PublicKey, created bool, err error) {
	if _, err := os.Stat(privPath); errors.Is(err, os.ErrNotExist) {
		if pub, err := vault.ReadPublicKeyFile(pubPath); err == nil {
			return pub, false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, false, fmt.Errorf("recording key: %w", err)
		}
	}
	priv, created, err := vault.LoadOrCreate(privPath, pubPath)
	if err != nil {
		return nil, false, fmt.Errorf("recording key: %w", err)
	}
	return priv.Public(), created, nil
}
