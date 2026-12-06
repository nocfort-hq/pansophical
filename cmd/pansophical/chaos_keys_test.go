// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
)

// snapshotDir reads the names and contents of a key folder.
func snapshotDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // test paths
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = b
	}
	return files
}

func setKeyFiles(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestKillDuringKeyRotation leaves the key folder in every state a kill can
// leave it in while `keygen --rotate` moves the old pair aside and writes a
// new one (decision note 0018). In each state the recording made with the old
// key must stay readable, recording must keep working, and running the
// rotation again must finish the job instead of failing on the leftovers.
func TestKillDuringKeyRotation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", "")
	t.Setenv("PANSOPHICAL_DECRYPT_KEY", "")
	out := filepath.Join(home, "sessions")
	keys := filepath.Join(home, "keys")

	oldSession, _ := recordQuiet(t, out) // makes the first recording key and writes with it
	idOld, _, _ := session.IsEncrypted(oldSession)
	start := snapshotDir(t, keys)
	oldPriv, err := vault.ReadPrivateKeyFile(filepath.Join(keys, "recording.key"))
	if err != nil {
		t.Fatal(err)
	}
	hexID := strings.TrimPrefix(idOld, "mlkem1024p384:")
	keptPriv, keptPub := "recording-"+hexID+".key", "recording-"+hexID+".pub"

	// What a new key's files look like, for the half-written states.
	nk, err := vault.Generate()
	if err != nil {
		t.Fatal(err)
	}
	newPEM, err := nk.MarshalPEM()
	if err != nil {
		t.Fatal(err)
	}
	_ = oldPriv

	states := []struct {
		name  string
		build func(f map[string][]byte)
	}{
		{"after the old private key was moved", func(f map[string][]byte) {
			f[keptPriv] = f["recording.key"]
			delete(f, "recording.key")
		}},
		{"after both old keys were moved", func(f map[string][]byte) {
			f[keptPriv], f[keptPub] = f["recording.key"], f["recording.pub"]
			delete(f, "recording.key")
			delete(f, "recording.pub")
		}},
		{"new private key written, public key not yet", func(f map[string][]byte) {
			f[keptPriv], f[keptPub] = f["recording.key"], f["recording.pub"]
			f["recording.key"] = newPEM
			delete(f, "recording.pub")
		}},
		{"half-written temporary key left behind", func(f map[string][]byte) {
			f[keptPriv], f[keptPub] = f["recording.key"], f["recording.pub"]
			delete(f, "recording.key")
			delete(f, "recording.pub")
			f["recording.key.tmp"] = newPEM[:len(newPEM)/2]
		}},
	}
	for _, st := range states {
		t.Run(st.name, func(t *testing.T) {
			f := map[string][]byte{}
			for k, v := range start {
				f[k] = v
			}
			st.build(f)
			setKeyFiles(t, keys, f)

			// The old recording is still readable.
			var vout, verr bytes.Buffer
			if code := run([]string{"verify", oldSession}, &vout, &verr); code != exitOK {
				t.Fatalf("verify the old recording = %d:\n%s%s", code, vout.String(), verr.String())
			}
			// Recording keeps working, and what it writes can be read.
			fresh, stderr := recordQuiet(t, out)
			vout.Reset()
			verr.Reset()
			if code := run([]string{"verify", fresh}, &vout, &verr); code != exitOK {
				t.Fatalf("verify a new recording = %d:\n%s%s\nrecord said: %s", code, vout.String(), verr.String(), stderr)
			}
			// Rotating again finishes the job.
			vout.Reset()
			verr.Reset()
			if code := run([]string{"keygen", "--recording", "--rotate"}, &vout, &verr); code != exitOK {
				t.Fatalf("keygen --rotate after the crash = %d:\n%s%s", code, vout.String(), verr.String())
			}
			final := snapshotDir(t, keys)
			for _, name := range []string{"recording.key", "recording.pub", keptPriv, keptPub} {
				if _, ok := final[name]; !ok {
					t.Errorf("after rotating again, %s is missing (have %v)", name, fileNames(final))
				}
			}
			if got := string(final[keptPriv]); got != string(start["recording.key"]) {
				t.Error("the old private key was changed or lost")
			}
			for name := range final {
				if strings.Contains(name, ".tmp") {
					t.Errorf("leftover %s after rotating again", name)
				}
			}
			after, _ := recordQuiet(t, out)
			for _, dir := range []string{oldSession, fresh, after} {
				vout.Reset()
				verr.Reset()
				if code := run([]string{"verify", dir}, &vout, &verr); code != exitOK {
					t.Errorf("verify %s at the end = %d:\n%s%s", filepath.Base(dir), code, vout.String(), verr.String())
				}
			}
			if idNew, _, _ := session.IsEncrypted(after); idNew == idOld {
				t.Error("a recording made after rotating still uses the old key")
			}
		})
	}
	_ = io.Discard
}

func fileNames(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
