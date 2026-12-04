// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package vault

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func testKey(t testing.TB) *PrivateKey {
	t.Helper()
	k, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// memFile is an in-memory part file. failAfter, when not negative, makes the
// write that would pass that many bytes write only up to it, then fail.
type memFile struct {
	buf       []byte
	failAfter int
	truncErr  error
}

func (m *memFile) Write(p []byte) (int, error) {
	if m.failAfter >= 0 && len(m.buf)+len(p) > m.failAfter {
		n := max(m.failAfter-len(m.buf), 0)
		m.buf = append(m.buf, p[:n]...)
		return n, errors.New("disk full")
	}
	m.buf = append(m.buf, p...)
	return len(p), nil
}

func (m *memFile) Truncate(size int64) error {
	if m.truncErr != nil {
		return m.truncErr
	}
	m.buf = m.buf[:size]
	return nil
}

// session returns a writing and a reading session key for the same session.
func session(t testing.TB, k *PrivateKey) (w, r *SessionKey) {
	t.Helper()
	w, file, err := NewSessionKey(k.Public())
	if err != nil {
		t.Fatal(err)
	}
	r, err = OpenSessionKey(file, k)
	if err != nil {
		t.Fatal(err)
	}
	return w, r
}

// writePart writes frames to a new part and returns the file bytes and
// the end offset of the header and of each frame.
func writePart(t testing.TB, s *SessionKey, name string, frames ...string) (data []byte, ends []int) {
	t.Helper()
	f := &memFile{failAfter: -1}
	pw, err := NewPartWriter(f, s, name)
	if err != nil {
		t.Fatal(err)
	}
	ends = append(ends, len(f.buf))
	for _, fr := range frames {
		if n, err := pw.Write([]byte(fr)); err != nil || n != len(fr) {
			t.Fatalf("write %q: %d %v", fr, n, err)
		}
		ends = append(ends, len(f.buf))
	}
	return f.buf, ends
}

var frames = []string{`{"seq":0}` + "\n", `{"seq":1,"x":"` + strings.Repeat("a", 300) + `"}` + "\n", "", `{"seq":3}` + "\n"}

func TestKeyPEMRoundTrip(t *testing.T) {
	k := testKey(t)
	privPEM, err := k.MarshalPEM()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := ParsePrivateKeyPEM(privPEM)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKeyPEM(k.Public().MarshalPEM())
	if err != nil {
		t.Fatal(err)
	}
	if k2.Public().KeyID() != k.Public().KeyID() || pub.KeyID() != k.Public().KeyID() {
		t.Fatal("key ID changed in a PEM round trip")
	}
	if !regexp.MustCompile(`^mlkem1024p384:[0-9a-f]{32}$`).MatchString(pub.KeyID()) {
		t.Fatalf("key ID %q", pub.KeyID())
	}
	if testKey(t).Public().KeyID() == pub.KeyID() {
		t.Fatal("two keys share an ID")
	}
	for name, bad := range map[string][]byte{
		"public as private": k.Public().MarshalPEM(),
		"trailing data":     append(bytes.Clone(privPEM), "junk"...),
		"two blocks":        append(bytes.Clone(privPEM), privPEM...),
		"empty":             nil,
	} {
		if _, err := ParsePrivateKeyPEM(bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ParsePublicKeyPEM(privPEM); err == nil {
		t.Error("private key accepted as public")
	}
}

func TestLoadOrCreate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	priv, pub := filepath.Join(dir, "recording.key"), filepath.Join(dir, "recording.pub")
	k, created, err := LoadOrCreate(priv, pub)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	k2, created, err := LoadOrCreate(priv, pub)
	if err != nil || created || k2.Public().KeyID() != k.Public().KeyID() {
		t.Fatalf("load: %v %v", created, err)
	}
	p, err := ReadPublicKeyFile(pub)
	if err != nil || p.KeyID() != k.Public().KeyID() {
		t.Fatalf("public key file: %v", err)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{priv: 0o600, pub: 0o644, dir: 0o700} {
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s mode %v, want %v (%v)", filepath.Base(path), fi.Mode().Perm(), want, err)
			}
		}
	}
	if err := WriteKeyPair(priv, pub, testKey(t)); err == nil {
		t.Fatal("existing key overwritten")
	}
	if err := os.WriteFile(priv, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreate(priv, pub); err == nil {
		t.Fatal("damaged key replaced instead of reported")
	}
}

func TestSessionKey(t *testing.T) {
	k := testKey(t)
	w, file, err := NewSessionKey(k.Public())
	if err != nil {
		t.Fatal(err)
	}
	if id, err := SessionKeyID(file); err != nil || id != k.Public().KeyID() || w.KeyID() != id {
		t.Fatalf("SessionKeyID = %q, %v", id, err)
	}
	r, err := OpenSessionKey(file, k)
	if err != nil {
		t.Fatal(err)
	}
	if r.naming != w.naming || r.nonce != w.nonce {
		t.Fatal("reader and writer disagree")
	}
	if _, err := OpenSessionKey(file, testKey(t)); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: %v", err)
	}
	for i := len(sessionMagic); i < len(file); i += 97 {
		bad := bytes.Clone(file)
		bad[i] ^= 1
		if _, err := OpenSessionKey(bad, k); err == nil {
			t.Fatalf("byte %d flipped and still opened", i)
		}
	}
	for _, n := range []int{0, len(sessionMagic), len(sessionMagic) + 5, len(file) - 1} {
		if _, err := OpenSessionKey(file[:n], k); err == nil {
			t.Fatalf("cut to %d bytes and still opened", n)
		}
	}
	_, file2, _ := NewSessionKey(k.Public())
	if bytes.Equal(file, file2) {
		t.Fatal("two sessions produced the same key file")
	}
}

func TestPartRoundTrip(t *testing.T) {
	w, r := session(t, testKey(t))
	data, _ := writePart(t, w, "part-0001.jsonl.enc", frames...)
	got, err := DecryptPart(data, r, "part-0001.jsonl.enc")
	if err != nil || string(got) != strings.Join(frames, "") {
		t.Fatalf("got %q, %v", got, err)
	}
	if bytes.Contains(data, []byte(`"seq"`)) {
		t.Fatal("plaintext visible in the part file")
	}
	empty, _ := writePart(t, w, "part-0002.jsonl.enc")
	if got, err := DecryptPart(empty, r, "part-0002.jsonl.enc"); err != nil || len(got) != 0 {
		t.Fatalf("empty part: %q %v", got, err)
	}
	// Same plaintext, same session: different ciphertext per part.
	again, _ := writePart(t, w, "part-0001.jsonl.enc", frames...)
	if bytes.Equal(again, data) {
		t.Fatal("part encryption is deterministic")
	}
}

// A crash can stop a part at any byte. Every whole frame before the cut is
// returned; a cut inside a frame is reported as torn.
func TestPartCutAtEveryOffset(t *testing.T) {
	w, r := session(t, testKey(t))
	name := "part-0001.jsonl.enc"
	data, ends := writePart(t, w, name, frames...)
	for cut := 0; cut <= len(data); cut++ {
		got, err := DecryptPart(data[:cut], r, name)
		if cut < ends[0] {
			if err == nil {
				t.Fatalf("cut %d inside the header accepted", cut)
			}
			continue
		}
		whole := 0
		for whole+1 < len(ends) && ends[whole+1] <= cut {
			whole++
		}
		if want := strings.Join(frames[:whole], ""); string(got) != want {
			t.Fatalf("cut %d: got %q, want %q", cut, got, want)
		}
		var fe *FrameError
		switch {
		case cut == ends[whole] && err != nil:
			t.Fatalf("cut %d on a frame boundary: %v", cut, err)
		case cut != ends[whole] && (!errors.As(err, &fe) || !fe.Torn || fe.Frame != uint64(whole) || fe.Offset != int64(ends[whole])):
			t.Fatalf("cut %d: %v", cut, err)
		}
	}
}

func TestPartTampering(t *testing.T) {
	k := testKey(t)
	w, r := session(t, k)
	name := "part-0001.jsonl.enc"
	data, ends := writePart(t, w, name, frames...)
	frame := func(i int) []byte { return data[ends[i]:ends[i+1]] }
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	head := data[:ends[0]]

	cases := map[string]struct {
		data      []byte
		failFrame uint64
	}{
		"frames swapped":   {join(head, frame(1), frame(0), frame(2), frame(3)), 0},
		"frame removed":    {join(head, frame(0), frame(2), frame(3)), 1},
		"frame repeated":   {join(head, frame(0), frame(0), frame(1)), 1},
		"last frame moved": {join(head, frame(3), frame(0)), 0},
	}
	for i := range frames {
		bad := bytes.Clone(data)
		bad[ends[i+1]-1] ^= 0x80 // last byte of the frame's tag
		cases[fmt.Sprintf("frame %d altered", i)] = struct {
			data      []byte
			failFrame uint64
		}{bad, uint64(i)}
	}
	for name2, c := range cases {
		got, err := DecryptPart(c.data, r, name)
		var fe *FrameError
		if !errors.As(err, &fe) || fe.Torn || fe.Frame != c.failFrame {
			t.Errorf("%s: %v", name2, err)
			continue
		}
		if want := strings.Join(frames[:c.failFrame], ""); string(got) != want {
			t.Errorf("%s: got %q before the problem, want %q", name2, got, want)
		}
	}

	bigLen := bytes.Clone(data)
	copy(bigLen[ends[0]:], []byte{0xff, 0xff, 0xff, 0xff})
	if _, err := DecryptPart(bigLen, r, name); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("huge frame length: %v", err)
	}

	// The header binds the part to its file name and to this session.
	if _, err := DecryptPart(data, r, "part-0002.jsonl.enc"); err == nil {
		t.Error("renamed part decrypted")
	}
	_, other := session(t, k)
	if _, err := DecryptPart(data, other, name); err == nil {
		t.Error("part decrypted under another session of the same key")
	}
	badSuite := bytes.Clone(data)
	badSuite[len(partMagic)+1] = 9
	if _, err := DecryptPart(badSuite, r, name); err == nil || !strings.Contains(err.Error(), "suite") {
		t.Errorf("unknown suite: %v", err)
	}
	if _, err := DecryptPart([]byte(`{"seq":0}`), r, name); err == nil {
		t.Error("plain part accepted as encrypted")
	}
}

func TestPartWriterFailedWrite(t *testing.T) {
	w, r := session(t, testKey(t))
	name := "part-0001.jsonl.enc"
	f := &memFile{failAfter: -1}
	pw, err := NewPartWriter(f, w, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write([]byte(frames[0])); err != nil {
		t.Fatal(err)
	}
	good := len(f.buf)
	f.failAfter = good + 10 // the next frame is cut after 10 bytes
	if n, err := pw.Write([]byte(frames[1])); err == nil || n != 0 {
		t.Fatalf("failed write returned %d, %v", n, err)
	}
	if len(f.buf) != good || !pw.Broken() {
		t.Fatalf("after a failed write: %d bytes (want %d), broken %v", len(f.buf), good, pw.Broken())
	}
	f.failAfter = -1
	if _, err := pw.Write([]byte(frames[3])); err == nil {
		t.Fatal("wrote again after a failed write (would reuse a nonce)")
	}
	if got, err := DecryptPart(f.buf, r, name); err != nil || string(got) != frames[0] {
		t.Fatalf("after undo: %q %v", got, err)
	}

	// When the undo fails too, the error says so.
	f2 := &memFile{failAfter: -1, truncErr: errors.New("io error")}
	pw2, _ := NewPartWriter(f2, w, "part-0002.jsonl.enc")
	f2.failAfter = len(f2.buf) + 3
	if _, err := pw2.Write([]byte("x")); err == nil || !strings.Contains(err.Error(), "undo partial frame") {
		t.Fatalf("failed undo: %v", err)
	}

	if _, err := pw.Write(make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("oversized frame accepted")
	}
}

func TestBlobs(t *testing.T) {
	k := testKey(t)
	w, r := session(t, k)
	w2, r2 := session(t, k)
	sum := strings.Repeat("ab", 32)
	data := []byte("compressed body")
	sealed, err := w.SealBlob(sum, data)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, data) {
		t.Fatal("blob plaintext visible")
	}
	if got, err := r.OpenBlob(sum, sealed); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := r.OpenBlob(strings.Repeat("cd", 32), sealed); err == nil {
		t.Error("blob opened under another hash")
	}
	if _, err := r2.OpenBlob(sum, sealed); err == nil {
		t.Error("blob opened under another session")
	}
	bad := bytes.Clone(sealed)
	bad[len(bad)-1] ^= 1
	if _, err := r.OpenBlob(sum, bad); err == nil {
		t.Error("altered blob opened")
	}

	name := w.BlobName(sum)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(name) || name == sum {
		t.Fatalf("blob name %q", name)
	}
	if r.BlobName(sum) != name {
		t.Error("reader and writer name blobs differently")
	}
	if w2.BlobName(sum) == name {
		t.Error("two sessions give a blob the same name")
	}
}

func TestSessionKeyDirection(t *testing.T) {
	w, r := session(t, testKey(t))
	// A key opened with the private key can also add parts, which a sealer
	// needs (decision note 0010).
	added, _ := writePart(t, r, "q", "y")
	if got, err := DecryptPart(added, r, "q"); err != nil || string(got) != "y" {
		t.Errorf("part added with the reading key: %q %v", got, err)
	}
	data, _ := writePart(t, w, "p", "x")
	if _, err := DecryptPart(data, w, "p"); err == nil {
		t.Error("writing session key decrypted a part")
	}
	sealed, _ := w.SealBlob("s", []byte("x"))
	if _, err := w.OpenBlob("s", sealed); err == nil {
		t.Error("writing session key opened a blob")
	}
}

func FuzzDecryptPart(f *testing.F) {
	k := testKey(f)
	w, r := session(f, k)
	data, _ := writePart(f, w, "p", frames...)
	f.Add(data)
	f.Add(data[:len(data)-3])
	f.Add([]byte(partMagic))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := DecryptPart(b, r, "p")
		if err == nil && !bytes.Equal(b, data) && len(got) > 0 {
			// Only the genuine file (or a cut of it at a frame boundary)
			// can decrypt to something.
			if !bytes.HasPrefix(data, b) {
				t.Fatalf("forged input decrypted to %q", got)
			}
		}
	})
}

func BenchmarkPartWrite(b *testing.B) {
	w, _ := session(b, testKey(b))
	pw, err := NewPartWriter(nopFile{}, w, "p")
	if err != nil {
		b.Fatal(err)
	}
	rec := bytes.Repeat([]byte("x"), 8<<10) // a typical signed record with a hybrid signature
	b.SetBytes(int64(len(rec)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := pw.Write(rec); err != nil {
			b.Fatal(err)
		}
	}
}

type nopFile struct{}

func (nopFile) Write(p []byte) (int, error) { return len(p), nil }
func (nopFile) Truncate(int64) error        { return nil }
