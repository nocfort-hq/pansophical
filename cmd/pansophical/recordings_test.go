// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/internal/vault"
)

// testRecordingKey returns the recording private key in $PANSOPHICAL_HOME,
// or nil if none was created.
func testRecordingKey(t *testing.T) *vault.PrivateKey {
	t.Helper()
	keys, err := decryptionKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	return vault.Pick(keys, "")
}

func listSessions(t *testing.T, out string) []session.Info {
	t.Helper()
	infos, err := session.List(out, testRecordingKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return infos
}

func openTestRecording(t *testing.T, dir string) *session.Recording {
	t.Helper()
	r, err := session.Open(dir, testRecordingKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// partText returns the records of part i (0-based) as JSON Lines.
func partText(t *testing.T, dir string, i int) []byte {
	t.Helper()
	b, err := openTestRecording(t, dir).ReadPart(i)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// assertNoSecret fails if any secret appears in any file of the recording,
// as stored (compressed, or encrypted) or as read back.
func assertNoSecret(t *testing.T, dir string, secrets ...string) {
	t.Helper()
	contents := map[string][]byte{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // test
		if err != nil {
			t.Fatal(err)
		}
		contents[p] = data
		if strings.HasSuffix(p, ".gz") {
			if zr, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
				contents[p+" (unzipped)"], _ = io.ReadAll(zr)
			}
		}
		return nil
	})
	r := openTestRecording(t, dir)
	for i, p := range r.Parts() {
		contents[p+" (read back)"] = partText(t, dir, i)
	}
	recs, err := r.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		for _, b := range rec.Blobs {
			data, err := r.ReadBlob(b.Hash)
			if err != nil {
				t.Fatal(err)
			}
			contents["blob "+b.Hash] = data
		}
	}
	for name, data := range contents {
		for _, s := range secrets {
			if bytes.Contains(data, []byte(s)) {
				t.Errorf("%s contains a credential", name)
			}
		}
	}
}

// recordQuiet records a child that makes no calls and returns the session
// folder and stderr.
func recordQuiet(t *testing.T, out string, flags ...string) (string, string) {
	t.Helper()
	t.Setenv("PANSOPHICAL_TEST_QUIET_CHILD", "1")
	defer t.Setenv("PANSOPHICAL_TEST_QUIET_CHILD", "")
	before := map[string]bool{}
	if entries, err := os.ReadDir(out); err == nil {
		for _, e := range entries {
			before[e.Name()] = true
		}
	}
	var stderr bytes.Buffer
	args := append(append([]string{"record", "--out", out, "--no-otel"}, flags...), "--", os.Args[0])
	if code := run(args, io.Discard, &stderr); code != 0 {
		t.Fatalf("record = %d:\n%s", code, stderr.String())
	}
	entries, _ := os.ReadDir(out)
	for _, e := range entries {
		if e.IsDir() && !before[e.Name()] {
			return filepath.Join(out, e.Name()), stderr.String()
		}
	}
	t.Fatal("record made no session folder")
	return "", ""
}

func TestEncryptionOptions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PANSOPHICAL_HOME", home)
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", "")
	t.Setenv("PANSOPHICAL_DECRYPT_KEY", "")
	out := filepath.Join(home, "sessions")

	// Default: a recording key is created once and used.
	dir, stderr := recordQuiet(t, out)
	if !strings.Contains(stderr, "created recording key") || !strings.Contains(stderr, "Back up recording.key") {
		t.Errorf("no notice about the new recording key:\n%s", stderr)
	}
	id, enc, err := session.IsEncrypted(dir)
	if err != nil || !enc {
		t.Fatalf("not encrypted: %v", err)
	}
	if !bytes.Contains(partText(t, dir, 0), []byte(`"encryption":"`+id+`"`)) {
		t.Errorf("process_start does not name the recording key %s", id)
	}
	if _, stderr := recordQuiet(t, out); strings.Contains(stderr, "created recording key") {
		t.Error("recording key created twice")
	}

	// --no-encrypt writes plain files, and says so.
	plain, _ := recordQuiet(t, out, "--no-encrypt")
	if _, enc, _ := session.IsEncrypted(plain); enc {
		t.Error("--no-encrypt recording is encrypted")
	}
	if parts, err := session.PartFiles(plain); err != nil || len(parts) != 1 {
		t.Errorf("plain parts: %v %v", parts, err)
	}
	if !bytes.Contains(partText(t, plain, 0), []byte(`"encryption":"off"`)) {
		t.Error("process_start does not say encryption is off")
	}
	if !bytes.Contains(partText(t, plain, 0), []byte(`"redaction":"off"`)) {
		t.Error("process_start does not say redaction is off")
	}
	redacted, _ := recordQuiet(t, out, "--no-encrypt", "--redact-pii", "email,card")
	if !bytes.Contains(partText(t, redacted, 0), []byte(`"redaction":"email, credit_card"`)) {
		t.Errorf("process_start does not name the redaction in use:\n%s", partText(t, redacted, 0))
	}
	var e bytes.Buffer
	if code := run([]string{"record", "--no-encrypt", "--encrypt-to", "x.pub", "--", "true"}, io.Discard, &e); code != exitUsage {
		t.Errorf("--no-encrypt with --encrypt-to = %d", code)
	}

	// keygen --recording makes a separate pair; recording to its public key
	// only, verify needs the private key.
	keys := filepath.Join(home, "team-keys")
	var kout bytes.Buffer
	if code := run([]string{"keygen", "--recording", "--dir", keys}, &kout, &e); code != exitOK || !strings.Contains(kout.String(), "mlkem1024p384:") {
		t.Fatalf("keygen = %d: %s %s", code, kout.String(), e.String())
	}
	if code := run([]string{"keygen", "--recording", "--dir", keys}, &kout, &e); code == exitOK {
		t.Error("keygen overwrote a key")
	}
	if code := run([]string{"keygen"}, &kout, &e); code != exitUsage {
		t.Error("keygen without --recording accepted")
	}
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", filepath.Join(keys, "recording.pub"))
	team, _ := recordQuiet(t, out)
	t.Setenv("PANSOPHICAL_ENCRYPT_TO", "")
	var vout, verr bytes.Buffer
	if code := run([]string{"verify", team}, &vout, &verr); code != exitUsage || !strings.Contains(verr.String(), "encrypted with recording key") {
		t.Errorf("verify with the wrong key = %d:\n%s%s", code, vout.String(), verr.String())
	}
	vout.Reset()
	if code := run([]string{"verify", "--decrypt-key", filepath.Join(keys, "recording.key"), team}, &vout, &verr); code != exitOK || !strings.Contains(vout.String(), "encrypted to recording key") {
		t.Errorf("verify with the key = %d:\n%s%s", code, vout.String(), verr.String())
	}
	t.Setenv("PANSOPHICAL_DECRYPT_KEY", filepath.Join(keys, "recording.key"))
	vout.Reset()
	if code := run([]string{"verify", team}, &vout, &verr); code != exitOK {
		t.Errorf("verify with $PANSOPHICAL_DECRYPT_KEY = %d:\n%s", code, verr.String())
	}
	t.Setenv("PANSOPHICAL_DECRYPT_KEY", "")

	// sessions: the team recording is listed as encrypted without its key.
	var sout bytes.Buffer
	if code := run([]string{"sessions", "--out", out}, &sout, &verr); code != exitOK || !strings.Contains(sout.String(), "(encrypted; pass --decrypt-key") {
		t.Errorf("sessions = %d:\n%s", code, sout.String())
	}

	// decrypt writes a plain copy that verifies with nothing but the signing key.
	dest := filepath.Join(home, "plain-copy")
	var dout, derr bytes.Buffer
	if code := run([]string{"decrypt", "--decrypt-key", filepath.Join(keys, "recording.key"), "--to", dest, team}, &dout, &derr); code != exitOK || !strings.Contains(derr.String(), "unencrypted") {
		t.Fatalf("decrypt = %d:\n%s%s", code, dout.String(), derr.String())
	}
	vout.Reset()
	if code := run([]string{"verify", dest}, &vout, &verr); code != exitOK || strings.Contains(vout.String(), "encrypted to") {
		t.Errorf("verify of the plain copy = %d:\n%s", code, vout.String())
	}
	if code := run([]string{"decrypt", "--to", filepath.Join(home, "x"), plain}, &dout, &derr); code != exitUsage {
		t.Errorf("decrypt of a plain recording = %d", code)
	}
}
