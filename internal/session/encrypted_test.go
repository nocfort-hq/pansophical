// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/vault"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

func recKey(t *testing.T) *vault.PrivateKey {
	t.Helper()
	k, err := vault.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func trustedOpts(signer *adr.KeySigner) adr.VerifyOptions {
	return adr.VerifyOptions{TrustedKeys: map[string]adr.PublicKey{signer.KeyID(): signer.PublicKey()}}
}

func openRec(t *testing.T, dir string, k *vault.PrivateKey) *Recording {
	t.Helper()
	r, err := Open(dir, k)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func codesOf(fs []adr.Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

// An encrypted session writes only ciphertext, and reads back as a clean,
// verifiable chain with its blobs.
func TestEncryptedSession(t *testing.T) {
	k := recKey(t)
	s, signer := create(t, Options{EncryptTo: k.Public(), RotateBytes: 1})
	if id, ok := s.Encrypted(); !ok || id != k.Public().KeyID() {
		t.Fatalf("Encrypted() = %q %v", id, ok)
	}
	body := []byte(`{"prompt":"secret plan"}`)
	ref, err := s.PutBlob("request", "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.PutBlob("request", "application/json", body); err != nil || again != ref {
		t.Fatalf("second put: %v", err)
	}
	if _, err := s.Append(adr.Event{Type: "pansophical.test", Body: map[string]string{"note": "visible only decrypted"}, Blobs: []adr.Blob{ref}}); err != nil {
		t.Fatal(err)
	}
	appendN(t, s, 2)
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}

	// On disk: session key, .enc parts, one .gz.enc blob not named by its hash.
	hexSum := strings.TrimPrefix(ref.Hash, "sha256:")
	var names []string
	_ = filepath.WalkDir(s.Dir(), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(s.Dir(), p)
		names = append(names, rel)
		data, _ := os.ReadFile(p) //nolint:gosec // test
		for _, plain := range []string{"secret plan", "visible only decrypted", "pansophical.test", hexSum} {
			if bytes.Contains(data, []byte(plain)) || strings.Contains(rel, plain) {
				t.Errorf("%s reveals %q", rel, plain)
			}
		}
		return nil
	})
	if !slices.Contains(names, SessionKeyFile) || !slices.Contains(names, "part-0001.jsonl.enc") || slices.ContainsFunc(names, func(n string) bool { return strings.HasSuffix(n, ".jsonl") }) {
		t.Errorf("files = %v", names)
	}
	if blobs, _ := filepath.Glob(filepath.Join(s.Dir(), "blobs", "*.gz.enc")); len(blobs) != 1 {
		t.Errorf("blobs = %v", blobs)
	}

	r := openRec(t, s.Dir(), k)
	rep, nBlobs, err := r.Verify(trustedOpts(signer))
	if err != nil || !rep.Clean() || nBlobs != 1 || rep.Records != 8 {
		t.Fatalf("verify: %v blobs %d %+v", err, nBlobs, rep)
	}
	if got, err := r.ReadBlob(ref.Hash); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("blob: %q %v", got, err)
	}
	if !r.Encrypted() || r.KeyID != k.Public().KeyID() || len(r.Parts()) != 4 {
		t.Errorf("recording = %+v", r)
	}
}

func TestOpenEncryptedNeedsTheRightKey(t *testing.T) {
	k := recKey(t)
	s, _ := create(t, Options{EncryptTo: k.Public()})
	_ = s.Close("completed")
	if _, err := Open(s.Dir(), nil); !errors.Is(err, ErrNeedKey) || !strings.Contains(err.Error(), k.Public().KeyID()) {
		t.Errorf("no key: %v", err)
	}
	if _, err := Open(s.Dir(), recKey(t)); !errors.Is(err, vault.ErrWrongKey) || !strings.Contains(err.Error(), k.Public().KeyID()) {
		t.Errorf("wrong key: %v", err)
	}
	if id, enc, err := IsEncrypted(s.Dir()); err != nil || !enc || id != k.Public().KeyID() {
		t.Errorf("IsEncrypted = %q %v %v", id, enc, err)
	}
	// A plain session ignores the key.
	p, _ := create(t, Options{})
	_ = p.Close("completed")
	if r, err := Open(p.Dir(), k); err != nil || r.Encrypted() {
		t.Errorf("plain session: %v", err)
	}
}

// Damage to an encrypted part is reported where it happened; parts after
// it still read.
func TestEncryptedDamage(t *testing.T) {
	k := recKey(t)
	s, signer := create(t, Options{EncryptTo: k.Public(), RotateBytes: 1})
	appendN(t, s, 3)
	_ = s.Close("completed")
	r := openRec(t, s.Dir(), k)
	parts := r.Parts()

	t.Run("torn last frame", func(t *testing.T) {
		last := parts[len(parts)-1]
		orig, _ := os.ReadFile(last) //nolint:gosec // test
		t.Cleanup(func() { _ = writeTestFile(last, orig, 0o600) })
		if err := writeTestFile(last, orig[:len(orig)-5], 0o600); err != nil {
			t.Fatal(err)
		}
		rep, _, err := openRec(t, s.Dir(), k).Verify(trustedOpts(signer))
		if err != nil || !slices.Contains(codesOf(rep.Warnings), CodeTornFrame) || !rep.Intact() || rep.Sealed {
			t.Fatalf("%v %+v", err, rep)
		}
	})
	t.Run("altered frame", func(t *testing.T) {
		mid := parts[1]
		orig, _ := os.ReadFile(mid) //nolint:gosec // test
		t.Cleanup(func() { _ = writeTestFile(mid, orig, 0o600) })
		bad := bytes.Clone(orig)
		bad[len(bad)-1] ^= 1
		if err := writeTestFile(mid, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		rep, _, err := openRec(t, s.Dir(), k).Verify(trustedOpts(signer))
		if err != nil || !slices.Contains(codesOf(rep.Problems), CodeBadFrame) || rep.Intact() {
			t.Fatalf("%v %+v", err, rep)
		}
	})
	t.Run("parts swapped", func(t *testing.T) {
		a, _ := os.ReadFile(parts[1])
		b, _ := os.ReadFile(parts[2])
		t.Cleanup(func() { _ = writeTestFile(parts[1], a, 0o600); _ = writeTestFile(parts[2], b, 0o600) })
		_ = writeTestFile(parts[1], b, 0o600)
		_ = writeTestFile(parts[2], a, 0o600)
		rep, _, err := openRec(t, s.Dir(), k).Verify(trustedOpts(signer))
		if err != nil || slices.Index(codesOf(rep.Problems), CodeBadFrame) < 0 || rep.Intact() {
			t.Fatalf("%v %+v", err, rep)
		}
	})
	t.Run("blob altered", func(t *testing.T) {
		s2, signer2 := create(t, Options{EncryptTo: k.Public()})
		ref, _ := s2.PutBlob("request", "", []byte("body"))
		_, _ = s2.Append(adr.Event{Type: "pansophical.test", Blobs: []adr.Blob{ref}})
		_ = s2.Close("completed")
		blobs, _ := filepath.Glob(filepath.Join(s2.Dir(), "blobs", "*.gz.enc"))
		data, _ := os.ReadFile(blobs[0])
		data[len(data)-1] ^= 1
		_ = writeTestFile(blobs[0], data, 0o600)
		rep, _, err := openRec(t, s2.Dir(), k).Verify(trustedOpts(signer2))
		if err != nil || !slices.Contains(codesOf(rep.Problems), CodeBadBlob) {
			t.Fatalf("%v %+v", err, rep)
		}
	})
	if rep, _, _ := openRec(t, s.Dir(), k).Verify(trustedOpts(signer)); !rep.Clean() {
		t.Fatalf("not clean after restoring: %+v", rep)
	}
}

// A failed write retires the encrypted part; the next record starts a new
// part and the chain stays intact.
func TestEncryptedPartRetiredAfterFailedWrite(t *testing.T) {
	k := recKey(t)
	s, signer := create(t, Options{EncryptTo: k.Public()})
	appendN(t, s, 1)
	_ = s.file.Close() // the next write fails, as on a lost disk
	if _, err := s.Append(adr.Event{Type: "pansophical.test"}); err == nil {
		t.Fatal("write to a closed file succeeded")
	}
	if !s.pw.Broken() {
		t.Fatal("part not retired after a failed write")
	}
	appendN(t, s, 2)
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	r := openRec(t, s.Dir(), k)
	rep, _, err := r.Verify(trustedOpts(signer))
	if err != nil || !rep.Clean() || len(r.Parts()) != 2 {
		t.Fatalf("%v parts %d %+v", err, len(r.Parts()), rep)
	}
}

// When a new part cannot be created, the session keeps its chain state and
// tries again on the next record, reusing the part number.
func TestRotationRetriesAfterFailure(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		k := recKey(t)
		opts := Options{RotateBytes: 1}
		if encrypted {
			opts.EncryptTo = k.Public()
		}
		s, signer := create(t, opts)
		blocker := filepath.Join(s.Dir(), s.partName(2))
		if err := os.Mkdir(blocker, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(adr.Event{Type: "pansophical.test"}); err == nil {
			t.Fatal("append succeeded although the next part could not be created")
		}
		if err := s.Gap(time.Now(), time.Now(), 1, "disk"); err == nil {
			t.Fatal("gap succeeded although no part is open")
		}
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		appendN(t, s, 2)
		if err := s.Close("completed"); err != nil {
			t.Fatal(err)
		}
		r := openRec(t, s.Dir(), k)
		rep, _, err := r.Verify(trustedOpts(signer))
		if err != nil || !rep.Clean() || len(r.Parts()) != 3 {
			t.Fatalf("encrypted %v: %v parts %v %+v", encrypted, err, r.Parts(), rep)
		}
	}
}

func TestDecryptCopy(t *testing.T) {
	k := recKey(t)
	s, signer := create(t, Options{EncryptTo: k.Public(), RotateBytes: 1})
	ref, _ := s.PutBlob("response", "text/plain", []byte("reply"))
	_, _ = s.Append(adr.Event{Type: "pansophical.test", Blobs: []adr.Blob{ref}})
	_ = s.Close("completed")
	dest := filepath.Join(t.TempDir(), "plain")
	problems, err := openRec(t, s.Dir(), k).Decrypt(dest)
	if err != nil || len(problems) != 0 {
		t.Fatalf("decrypt: %v %v", problems, err)
	}
	parts, err := PartFiles(dest)
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := adr.VerifyFiles(parts, trustedOpts(signer)); err != nil || !rep.Clean() {
		t.Fatalf("plain copy: %v %+v", err, rep)
	}
	if got, err := ReadBlob(dest, ref.Hash); err != nil || string(got) != "reply" {
		t.Fatalf("plain blob: %q %v", got, err)
	}
	if _, err := openRec(t, s.Dir(), k).Decrypt(dest); err == nil {
		t.Error("decrypt overwrote an existing folder")
	}
	if fi, err := os.Stat(dest); err != nil || (os.PathSeparator == '/' && fi.Mode().Perm() != 0o700) {
		t.Errorf("plain copy folder mode: %v %v", fi.Mode(), err)
	}
}

func TestListEncrypted(t *testing.T) {
	out := t.TempDir()
	k := recKey(t)
	s, err := Create(Options{Out: out, Signer: newSigner(t), EncryptTo: k.Public(), Producer: adr.Producer{Name: "p", Version: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Append(adr.Event{Type: "pansophical.process_start", Body: map[string][]string{"command": {"agent"}}})
	_ = s.Close("completed")
	locked, _ := List(out, nil)
	if len(locked) != 1 || !locked[0].Encrypted || !locked[0].Locked || locked[0].Records != 0 || locked[0].Started.IsZero() {
		t.Errorf("without key: %+v", locked)
	}
	open, _ := List(out, k)
	if len(open) != 1 || !open[0].Encrypted || open[0].Locked || !open[0].Sealed || open[0].Command != "agent" {
		t.Errorf("with key: %+v", open)
	}
	// Prune needs no key.
	if removed, err := Prune(out, time.Nanosecond, time.Now().Add(time.Hour)); err != nil || len(removed) != 1 {
		t.Errorf("prune: %v %v", removed, err)
	}
}

func TestLoadOrCreateRecordingKey(t *testing.T) {
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, "keys", "recording.key"), filepath.Join(dir, "keys", "recording.pub")
	k1, created, err := LoadOrCreateRecordingKey(priv, pub)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	k2, created, err := LoadOrCreateRecordingKey(priv, pub)
	if err != nil || created || k2.KeyID() != k1.KeyID() {
		t.Fatalf("load: %v %v", created, err)
	}
	// Only the public key on this machine: it is used, nothing is created.
	if err := os.Remove(priv); err != nil {
		t.Fatal(err)
	}
	k3, created, err := LoadOrCreateRecordingKey(priv, pub)
	if err != nil || created || k3.KeyID() != k1.KeyID() {
		t.Fatalf("public only: %v %v", created, err)
	}
	if _, err := os.Stat(priv); !errors.Is(err, os.ErrNotExist) {
		t.Error("a private key was created next to a lone public key")
	}
}

// writeTestFile overwrites a file in a test's temporary folder.
func writeTestFile(path string, data []byte, mode os.FileMode) error {
	return os.WriteFile(path, data, mode) //nolint:gosec,wrapcheck // test temp file
}
