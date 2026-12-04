// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// crash leaves s as a killed process would: the part file and the lock
// are let go, nothing is sealed, and torn bytes (if any) end the part.
func crash(t *testing.T, s *Session, torn []byte) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(torn) > 0 {
		if _, err := s.file.Write(torn); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.lock.release(false); err != nil { // the kernel drops the lock
		t.Fatal(err)
	}
	s.closed = true
}

func sealOpts(signer adr.Signer) SealOptions {
	return SealOptions{Signer: signer, Producer: adr.Producer{Name: "pansophical", Version: "sealer"}}
}

func TestSessionHoldsLockWhileOpen(t *testing.T) {
	s, _ := create(t, Options{})
	if s.LockError() != nil {
		t.Fatalf("lock: %v", s.LockError())
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), LockFile)); err != nil {
		t.Fatal(err)
	}
	if abandoned(s.Dir()) {
		t.Error("a live session looks abandoned")
	}
	if _, err := Seal(s.Dir(), sealOpts(s.opts.Signer)); !errors.Is(err, ErrLive) {
		t.Errorf("sealing a live session: %v", err)
	}
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), LockFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lock file left after close: %v", err)
	}
	res, err := Seal(s.Dir(), sealOpts(s.opts.Signer))
	if err != nil || !res.AlreadySealed {
		t.Errorf("sealing a finished session: %+v %v", res, err)
	}
}

func TestSealAfterCrash(t *testing.T) {
	s, signer := create(t, Options{})
	appendN(t, s, 2)
	crash(t, s, []byte(`{"v":"adr/0.1","seq":3,"ty`))
	if !abandoned(s.Dir()) {
		t.Fatal("crashed session not seen as abandoned")
	}
	infos, _ := List(filepath.Dir(s.Dir()), nil)
	if len(infos) != 1 || !infos[0].Abandoned || infos[0].Sealed {
		t.Fatalf("listed as %+v", infos)
	}

	res, err := Seal(s.Dir(), sealOpts(signer))
	if err != nil || res.AlreadySealed || res.LastSeq != 2 || res.TornBytes != 26 || res.Part != PartName(2) {
		t.Fatalf("seal = %+v, %v", res, err)
	}
	rep := verifyDir(t, s.Dir(), signer)
	if !rep.Intact() || !rep.Sealed || rep.EndReason != adr.EndEndedUnexpectedly || rep.Records != 6 { // start, 2, part, recovered, end
		t.Errorf("report = %+v", rep)
	}
	if !slices.Equal(codesOf(rep.Warnings), []string{adr.WarnTornLine}) {
		t.Errorf("warnings = %+v", rep.Warnings)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), LockFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lock file left after sealing: %v", err)
	}
	recs, _ := openRec(t, s.Dir(), nil).Records()
	if recs[4].Type != TypeRecovered {
		t.Errorf("record 4 = %s", recs[4].Type)
	}
	infos, _ = List(filepath.Dir(s.Dir()), nil)
	if infos[0].Abandoned || !infos[0].Sealed || infos[0].EndReason != adr.EndEndedUnexpectedly {
		t.Errorf("after sealing listed as %+v", infos[0])
	}
	// Sealing again changes nothing.
	again, err := Seal(s.Dir(), sealOpts(signer))
	if err != nil || !again.AlreadySealed {
		t.Errorf("second seal = %+v, %v", again, err)
	}
	parts, _ := PartFiles(s.Dir())
	if len(parts) != 2 {
		t.Errorf("parts = %d", len(parts))
	}
}

func TestSealContinuesAfterRotation(t *testing.T) {
	s, signer := create(t, Options{RotateBytes: 1})
	appendN(t, s, 3)
	crash(t, s, nil)
	other := newOtherSigner(t)
	res, err := Seal(s.Dir(), sealOpts(other))
	if err != nil || res.TornBytes != 0 || res.Part != PartName(5) {
		t.Fatalf("seal = %+v, %v", res, err)
	}
	parts, _ := PartFiles(s.Dir())
	rep, err := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: map[string]adr.PublicKey{
		signer.KeyID(): signer.PublicKey(), other.KeyID(): other.PublicKey(),
	}})
	if err != nil || !rep.Clean() || !rep.Sealed || rep.Parts != 5 || len(rep.Signers) != 2 {
		t.Errorf("report = %+v, %v", rep, err)
	}
}

func newOtherSigner(t *testing.T) *adr.KeySigner {
	t.Helper()
	_, priv, err := adr.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := adr.NewEd25519Signer(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSealWithoutLockNeedsForce(t *testing.T) {
	s, signer := create(t, Options{})
	appendN(t, s, 1)
	crash(t, s, nil)
	if err := os.Remove(filepath.Join(s.Dir(), LockFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Seal(s.Dir(), sealOpts(signer)); !errors.Is(err, ErrNoLock) {
		t.Fatalf("seal without lock: %v", err)
	}
	opts := sealOpts(signer)
	opts.Force = true
	if res, err := Seal(s.Dir(), opts); err != nil || res.AlreadySealed {
		t.Fatalf("forced seal = %+v, %v", res, err)
	}
	if rep := verifyDir(t, s.Dir(), signer); !rep.Clean() || !rep.Sealed {
		t.Errorf("report = %+v", rep)
	}
}

func TestSealEncrypted(t *testing.T) {
	k := recKey(t)
	s, signer := create(t, Options{EncryptTo: k.Public()})
	appendN(t, s, 2)
	crash(t, s, []byte{0, 0, 1}) // a frame cut off in its length
	if _, err := Seal(s.Dir(), sealOpts(signer)); !errors.Is(err, ErrNeedKey) {
		t.Fatalf("seal without the recording key: %v", err)
	}
	if !abandoned(s.Dir()) {
		t.Fatal("a failed seal must leave the session abandoned for the next try")
	}
	opts := sealOpts(signer)
	opts.Decrypt = k
	res, err := Seal(s.Dir(), opts)
	if err != nil || res.TornBytes != 3 || res.Part != EncPartName(2) {
		t.Fatalf("seal = %+v, %v", res, err)
	}
	rep, _, err := openRec(t, s.Dir(), k).Verify(trustedOpts(signer))
	if err != nil || !rep.Intact() || !rep.Sealed || rep.EndReason != adr.EndEndedUnexpectedly {
		t.Fatalf("report = %+v, %v", rep, err)
	}
	if !slices.Equal(codesOf(rep.Warnings), []string{CodeTornFrame}) {
		t.Errorf("warnings = %+v", rep.Warnings)
	}
}

func TestSealAbandoned(t *testing.T) {
	out := t.TempDir()
	signer := newSigner(t)
	clk := &fakeClock{t: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	mk := func() *Session {
		clk.t = clk.t.Add(time.Minute)
		s, err := Create(Options{Out: out, Signer: signer, Producer: adr.Producer{Name: "p", Version: "t"}, Clock: clk.now})
		if err != nil {
			t.Fatal(err)
		}
		appendN(t, s, 1)
		return s
	}
	oldest, older := mk(), mk()
	crash(t, oldest, nil)
	crash(t, older, nil)
	done := mk()
	if err := done.Close("completed"); err != nil {
		t.Fatal(err)
	}
	live := mk()
	defer func() { _ = live.Close("completed") }()

	var sealed []string
	report := func(name string, res SealResult, err error) {
		if err != nil || res.AlreadySealed {
			t.Errorf("%s: %+v %v", name, res, err)
		}
		sealed = append(sealed, name)
	}
	// Only the three newest folders are looked at: live, done and older.
	SealAbandoned(out, sealOpts(signer), 3, time.Now().Add(time.Minute), report)
	if !slices.Equal(sealed, []string{filepath.Base(older.Dir())}) {
		t.Fatalf("sealed %v", sealed)
	}
	sealed = nil
	SealAbandoned(out, sealOpts(signer), 200, time.Now().Add(time.Minute), report)
	if !slices.Equal(sealed, []string{filepath.Base(oldest.Dir())}) {
		t.Fatalf("second pass sealed %v", sealed)
	}
	sealed = nil
	SealAbandoned(out, sealOpts(signer), 200, time.Now().Add(-time.Second), report)
	if len(sealed) != 0 {
		t.Errorf("sealed after the deadline: %v", sealed)
	}
}

// Two processes starting together each try to seal the same sessions;
// every session is sealed exactly once.
func TestSealRace(t *testing.T) {
	out := t.TempDir()
	signer := newSigner(t)
	var dirs []string
	for range 4 {
		s, err := Create(Options{Out: out, Signer: signer, Producer: adr.Producer{Name: "p", Version: "t"}})
		if err != nil {
			t.Fatal(err)
		}
		appendN(t, s, 1)
		crash(t, s, nil)
		dirs = append(dirs, s.Dir())
	}
	var mu sync.Mutex
	sealed := map[string]int{}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			SealAbandoned(out, sealOpts(signer), 200, time.Now().Add(time.Minute), func(name string, res SealResult, err error) {
				mu.Lock()
				defer mu.Unlock()
				if err == nil && !res.AlreadySealed {
					sealed[name]++
				}
			})
		})
	}
	wg.Wait()
	for _, d := range dirs {
		if n := sealed[filepath.Base(d)]; n != 1 {
			t.Errorf("%s sealed %d times", filepath.Base(d), n)
		}
		if rep := verifyDir(t, d, signer); !rep.Clean() || !rep.Sealed {
			t.Errorf("%s: %+v", filepath.Base(d), rep)
		}
	}
}

func TestCheckLocking(t *testing.T) {
	out := t.TempDir()
	if err := CheckLocking(out); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(out); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if err := CheckLocking(filepath.Join(out, "missing")); err == nil {
		t.Error("no error for a missing folder")
	}
}
