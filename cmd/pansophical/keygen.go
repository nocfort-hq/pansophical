// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
)

// keygenCommand makes a recording key pair (decision note 0008). Signing
// keys are made on first use, or with `nocfort-adr keygen`.
func keygenCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	recording := fs.Bool("recording", false, "make a recording (encryption) key pair")
	dir := fs.String("dir", "", "folder for recording.key and recording.pub (default ~/.pansophical/keys)")
	rotate := fs.Bool("rotate", false, "replace the recording key: the old pair is kept as recording-<id>.key and .pub, so older recordings stay readable")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if !*recording || fs.NArg() != 0 {
		errorf(stderr, "keygen: only --recording is supported; signing keys are made on first use or with `nocfort-adr keygen`")
		return exitUsage
	}
	privPath, pubPath, err := session.DefaultRecordingKeyPaths()
	if *dir != "" {
		privPath, pubPath, err = filepath.Join(*dir, "recording.key"), filepath.Join(*dir, "recording.pub"), nil
	}
	if err != nil {
		errorf(stderr, "keygen: %v", err)
		return exitUsage
	}
	if err := os.MkdirAll(filepath.Dir(privPath), 0o700); err != nil {
		errorf(stderr, "keygen: %v", err)
		return exitUsage
	}
	if *rotate {
		old, err := retireRecordingKey(privPath, pubPath)
		if err != nil {
			errorf(stderr, "keygen: --rotate: %v", err)
			return exitUsage
		}
		_, _ = fmt.Fprintf(stdout, "kept the old recording key as %s (and .pub); older recordings are read with it automatically\n", old)
	}
	k, err := vault.Generate()
	if err == nil {
		err = vault.WriteKeyPair(privPath, pubPath, k)
	}
	if err != nil {
		errorf(stderr, "keygen: %v", err)
		return exitInvalid
	}
	_, err = fmt.Fprintf(stdout, "recording key %s\n  private (decrypts, keep it safe and backed up): %s\n  public (encrypts, safe to copy to recording machines): %s\n",
		k.Public().KeyID(), privPath, pubPath)
	return boolCode(err == nil)
}

// retireRecordingKey renames the current recording key pair to
// recording-<id>.key and .pub, so `keygen --rotate` can write a new pair
// while recordings made with the old one stay readable (decision note 0012,
// G4). It returns the new private key path.
func retireRecordingKey(privPath, pubPath string) (string, error) {
	k, err := vault.ReadPrivateKeyFile(privPath)
	if errors.Is(err, os.ErrNotExist) {
		return finishRetire(privPath, pubPath)
	}
	if err != nil {
		return "", fmt.Errorf("no recording key to rotate: %w", err)
	}
	id := k.Public().KeyID()
	if _, hex, ok := strings.Cut(id, ":"); ok {
		id = hex
	}
	dir := filepath.Dir(privPath)
	oldPriv, oldPub := filepath.Join(dir, "recording-"+id+".key"), filepath.Join(dir, "recording-"+id+".pub")
	for _, p := range []string{oldPriv, oldPub} {
		if _, err := os.Stat(p); err == nil {
			return "", fmt.Errorf("%s already exists", p)
		}
	}
	if err := os.Rename(privPath, oldPriv); err != nil {
		return "", fmt.Errorf("keep the old key: %w", err)
	}
	if err := os.Rename(pubPath, oldPub); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", errors.Join(fmt.Errorf("keep the old public key: %w", err), os.Rename(oldPriv, privPath))
	}
	return oldPriv, nil
}

// finishRetire completes a rotation that was killed after it moved the
// private key aside: no recording.key, but the old public key is still
// recording.pub (or already moved too). Without this, running the rotation
// again would fail for want of a key to rotate, and plain keygen would fail
// on the leftover public key.
func finishRetire(privPath, pubPath string) (string, error) {
	dir := filepath.Dir(privPath)
	pub, err := vault.ReadPublicKeyFile(pubPath)
	if err == nil {
		_, hex, _ := strings.Cut(pub.KeyID(), ":")
		oldPriv, oldPub := filepath.Join(dir, "recording-"+hex+".key"), filepath.Join(dir, "recording-"+hex+".pub")
		if _, serr := os.Stat(oldPriv); serr == nil {
			if _, serr := os.Stat(oldPub); serr == nil {
				// Both copies exist: the public one is a duplicate.
				if err := os.Remove(pubPath); err != nil {
					return "", fmt.Errorf("remove the duplicate %s: %w", pubPath, err)
				}
				return oldPriv, nil
			}
			if err := os.Rename(pubPath, oldPub); err != nil {
				return "", fmt.Errorf("keep the old public key: %w", err)
			}
			return oldPriv, nil
		}
		return "", fmt.Errorf("no recording key to rotate: %s has no private key beside it", pubPath)
	}
	// Both files are gone: an earlier rotation moved them aside and was
	// killed before the new pair was written. Keep going if one was kept.
	if kept, _ := filepath.Glob(filepath.Join(dir, "recording-*.key")); len(kept) > 0 && errors.Is(err, os.ErrNotExist) {
		return kept[0], nil
	}
	return "", fmt.Errorf("no recording key to rotate: %w", err)
}
