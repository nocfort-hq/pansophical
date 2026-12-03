// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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

// LoadOrCreateKey loads the private key at privPath, creating a new key pair
// (and pubPath) when neither file exists. created reports a new key.
func LoadOrCreateKey(privPath, pubPath string) (priv ed25519.PrivateKey, created bool, err error) {
	priv, err = adr.ReadPrivateKeyFile(privPath)
	if err == nil {
		return priv, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("signing key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(privPath), 0o700); err != nil {
		return nil, false, fmt.Errorf("create key folder: %w", err)
	}
	_, priv, err = adr.GenerateKey(rand.Reader)
	if err != nil {
		return nil, false, fmt.Errorf("signing key: %w", err)
	}
	if err := adr.WriteKeyPair(privPath, pubPath, priv); err != nil {
		return nil, false, fmt.Errorf("signing key: %w", err)
	}
	return priv, true, nil
}
