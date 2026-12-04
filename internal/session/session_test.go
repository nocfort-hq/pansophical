// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bytes"
	"crypto/ed25519"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newSigner(t *testing.T) *adr.KeySigner {
	t.Helper()
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	s, err := adr.NewEd25519Signer(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func create(t *testing.T, opts Options) (*Session, *adr.KeySigner) {
	t.Helper()
	signer := newSigner(t)
	opts.Out = t.TempDir()
	opts.Signer = signer
	opts.Producer = adr.Producer{Name: "pansophical", Version: "test"}
	s, err := Create(opts)
	if err != nil {
		t.Fatal(err)
	}
	return s, signer
}

func verifyDir(t *testing.T, dir string, signer *adr.KeySigner) *adr.Report {
	t.Helper()
	parts, err := PartFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: map[string]adr.PublicKey{signer.KeyID(): signer.PublicKey()}})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func appendN(t *testing.T, s *Session, n int) {
	t.Helper()
	for i := range n {
		if _, err := s.Append(adr.Event{Type: "pansophical.test", Body: map[string]int{"i": i}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionWritesVerifiableChain(t *testing.T) {
	s, signer := create(t, Options{})
	appendN(t, s, 3)
	if err := s.Gap(time.Now(), time.Now(), 2, "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(adr.Event{Type: "pansophical.test"}); err != ErrClosed { //nolint:errorlint // sentinel
		t.Errorf("append after close: %v", err)
	}
	rep := verifyDir(t, s.Dir(), signer)
	if !rep.Intact() || !rep.Sealed || rep.Records != 6 || len(rep.Gaps) != 1 {
		t.Errorf("report = %+v", rep)
	}
	if !sessionNameRe.MatchString(filepath.Base(s.Dir())) {
		t.Errorf("session name %q", filepath.Base(s.Dir()))
	}
}

func TestRotationBySize(t *testing.T) {
	s, signer := create(t, Options{RotateBytes: 1})
	appendN(t, s, 3)
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	parts, _ := PartFiles(s.Dir())
	if len(parts) != 4 {
		t.Fatalf("parts = %d, want 4", len(parts))
	}
	rep := verifyDir(t, s.Dir(), signer)
	if !rep.Clean() || rep.Parts != 4 {
		t.Errorf("report = %+v", rep)
	}
}

func TestRotationByTime(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	s, signer := create(t, Options{RotateEvery: time.Hour, Clock: clk.now})
	appendN(t, s, 2)
	clk.t = clk.t.Add(61 * time.Minute)
	appendN(t, s, 2)
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	parts, _ := PartFiles(s.Dir())
	if len(parts) != 2 {
		t.Fatalf("parts = %d, want 2", len(parts))
	}
	if rep := verifyDir(t, s.Dir(), signer); !rep.Clean() {
		t.Errorf("report = %+v", rep)
	}
	if got := filepath.Base(s.Dir())[:15]; got != "20261203-100000" {
		t.Errorf("name prefix %q", got)
	}
}

func TestBlobs(t *testing.T) {
	s, _ := create(t, Options{})
	data := []byte(`{"hello":"world"}`)
	ref, err := s.PutBlob("request", "application/json", data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.PutBlob("request", "application/json", data)
	if err != nil || again != ref {
		t.Fatalf("second put: %v %+v", err, again)
	}
	got, err := ReadBlob(s.Dir(), ref.Hash)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read back %q, %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir(), "blobs"))
	if len(entries) != 1 {
		t.Errorf("blobs folder has %d files", len(entries))
	}
	for _, bad := range []string{"sha256:../../etc/passwd", "md5:00", "sha256:" + strings.Repeat("0", 64)} {
		if _, err := ReadBlob(s.Dir(), bad); err == nil {
			t.Errorf("ReadBlob(%q) succeeded", bad)
		}
	}
	// A changed blob is caught.
	hexSum := strings.TrimPrefix(ref.Hash, "sha256:")
	other, _ := s.PutBlob("request", "", []byte("other"))
	otherPath := filepath.Join(s.Dir(), "blobs", strings.TrimPrefix(other.Hash, "sha256:")+".gz")
	if err := os.Rename(otherPath, filepath.Join(s.Dir(), "blobs", hexSum+".gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBlob(s.Dir(), ref.Hash); err == nil {
		t.Error("swapped blob not detected")
	}
	_ = s.Close("completed")
}

func TestListAndPrune(t *testing.T) {
	out := t.TempDir()
	signer := newSigner(t)
	mk := func(at time.Time, exit bool) string {
		clk := &fakeClock{t: at}
		s, err := Create(Options{Out: out, Signer: signer, Producer: adr.Producer{Name: "p", Version: "t"}, Clock: clk.now})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.Append(adr.Event{Type: "pansophical.process_start", Body: map[string][]string{"command": {"python", "agent.py"}}})
		if exit {
			_, _ = s.Append(adr.Event{Type: "pansophical.process_exit", Body: map[string]int64{"exit_code": 3}})
			_ = s.Close("completed")
		} else {
			// Leave it unsealed, as after a crash: release the file and
			// the lock (Windows cannot delete open files).
			crash(t, s, nil)
		}
		return filepath.Base(s.Dir())
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	old := mk(now.Add(-30*24*time.Hour), true)
	recent := mk(now.Add(-time.Hour), false)
	if err := os.Mkdir(filepath.Join(out, "not-a-session"), 0o700); err != nil {
		t.Fatal(err)
	}

	infos, err := List(out, nil)
	if err != nil || len(infos) != 2 {
		t.Fatalf("List = %d, %v", len(infos), err)
	}
	if infos[0].Name != recent || infos[0].Sealed || !infos[0].Abandoned || infos[0].ExitCode != nil {
		t.Errorf("recent = %+v", infos[0])
	}
	if infos[1].Name != old || !infos[1].Sealed || infos[1].ExitCode == nil || *infos[1].ExitCode != 3 || infos[1].Command != "python agent.py" || infos[1].EndReason != "completed" {
		t.Errorf("old = %+v", infos[1])
	}

	removed, err := Prune(out, 14*24*time.Hour, now)
	if err != nil || len(removed) != 1 || removed[0] != old {
		t.Fatalf("Prune = %v, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(out, "not-a-session")); err != nil {
		t.Error("prune touched a folder that is not a session")
	}
	if _, err := Prune(out, 0, now); err == nil {
		t.Error("zero age accepted")
	}
	if infos, _ := List(filepath.Join(out, "missing"), nil); infos != nil {
		t.Error("missing folder should list nothing")
	}
}

func TestLoadOrCreateKey(t *testing.T) {
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, "keys", "default.key"), filepath.Join(dir, "keys", "default.pub")
	k1, change, err := LoadOrCreateKey(priv, pub)
	if err != nil || change != KeyCreated || k1.MLDSA == nil {
		t.Fatalf("first: %v %v (want a new hybrid key)", change, err)
	}
	k2, change, err := LoadOrCreateKey(priv, pub)
	if err != nil || change != KeyLoaded || !k1.Public().Equal(k2.Public()) {
		t.Fatalf("second: %v %v", change, err)
	}
	if st, _ := os.Stat(priv); st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("private key mode %v", st.Mode())
	}
	t.Setenv("PANSOPHICAL_HOME", dir)
	t.Setenv("PANSOPHICAL_OUT", "")
	if out, _ := DefaultOut(); out != filepath.Join(dir, "sessions") {
		t.Errorf("DefaultOut = %q", out)
	}
	if err := CheckWritable(filepath.Join(dir, "sessions")); err != nil {
		t.Error(err)
	}
}

func TestLoadOrCreateKey_upgrades_an_Ed25519_key(t *testing.T) {
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, "default.key"), filepath.Join(dir, "default.pub")
	_, ed, err := adr.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := adr.WriteKeyPair(priv, pub, adr.PrivateKey{Ed25519: ed}); err != nil {
		t.Fatal(err)
	}
	k, change, err := LoadOrCreateKey(priv, pub)
	if err != nil || change != KeyUpgraded || k.MLDSA == nil || !k.Ed25519.Equal(ed) {
		t.Fatalf("upgrade: %v %v", change, err)
	}
	onDisk, err := adr.ReadPublicKeyFile(pub)
	if err != nil || !onDisk.Equal(k.Public()) {
		t.Fatalf("public key file not upgraded: %v", err)
	}
	if _, change, _ := LoadOrCreateKey(priv, pub); change != KeyLoaded {
		t.Fatalf("second load: %v, want loaded", change)
	}
}

// halfWriter writes half of the next write and then fails, like a disk that
// fills up in the middle of a record.
type halfWriter struct {
	w    io.Writer
	used bool
}

func (h *halfWriter) Write(p []byte) (int, error) {
	if h.used {
		return h.w.Write(p) //nolint:wrapcheck // test
	}
	h.used = true
	n, _ := h.w.Write(p[:len(p)/2])
	return n, syscall.ENOSPC
}

func TestPlainPartRetiredAfterTornWrite(t *testing.T) {
	s, signer := create(t, Options{})
	appendN(t, s, 2)
	s.mu.Lock()
	s.plain.w = &halfWriter{w: s.plain.w}
	s.mu.Unlock()
	if _, err := s.Append(adr.Event{Type: "pansophical.test", Body: map[string]int{"i": 99}}); err == nil {
		t.Fatal("torn write reported no error")
	}
	// The next records must not land on the torn line.
	appendN(t, s, 2)
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	parts, _ := PartFiles(s.Dir())
	if len(parts) != 2 {
		t.Fatalf("parts = %d, want 2 (the torn part retired)", len(parts))
	}
	rep := verifyDir(t, s.Dir(), signer)
	if !rep.Intact() || !rep.Sealed || rep.Records != 7 { // start, 2, part, 2, end
		t.Errorf("report = %+v", rep)
	}
	if len(rep.Warnings) != 1 || rep.Warnings[0].Code != adr.WarnTornLine {
		t.Errorf("warnings = %+v, want one torn_line", rep.Warnings)
	}
}
