// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"bytes"
	"crypto/ed25519"
	"sync"
	"testing"
	"time"

	"github.com/nocfort-hq/pansophical/internal/session"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// jumpClock is a wall clock the test can set: it ticks 1 ms on every read,
// like a clock that is running, and jumps when told to (an NTP step, a VM
// resumed from a snapshot, a dead battery that resets it to 1970).
type jumpClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *jumpClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Millisecond)
	return c.now
}

func (c *jumpClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// TestClockJumps records through every kind of wall clock jump (decision
// note 0018): forward by years, back by days, back to before the session
// began, back to 1970 and forward again, with time-based rotation on and a
// gap written in the middle. The recording must stay intact and complete,
// the clock trouble must show as a warning (time_backwards), and time-based
// rotation must neither storm nor stall.
func TestClockJumps(t *testing.T) {
	start := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	clk := &jumpClock{now: start}
	signer, err := adr.NewEd25519Signer(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{5}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s, err := session.Create(session.Options{
		Out: t.TempDir(), Signer: signer, Clock: clk.Now,
		Producer:    adr.Producer{Name: "pansophical", Version: "test"},
		RotateEvery: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &flakyStore{Session: s, failAppend: 4} // the 4th record fails: a gap, mid-jump
	r := New(store, Options{Clock: clk.Now})

	jumps := []struct {
		name string
		to   time.Time
	}{
		{"steady", start.Add(time.Minute)},
		{"forward one year", start.AddDate(1, 0, 0)},
		{"forward again, 30 years", start.AddDate(31, 0, 0)},
		{"back to the start", start},
		{"back before the session began", start.Add(-48 * time.Hour)},
		{"back to 1970", time.Unix(0, 0).UTC()},
		{"forward to now", start.Add(2 * time.Hour)},
		{"steady, an hour later", start.Add(3*time.Hour + time.Minute)},
	}
	for _, j := range jumps {
		clk.Set(j.to)
		for range 2 {
			ex := chatExchange(`{}`, `{}`)
			ex.Start = clk.Now() // the exchange happened at the clock's time
			r.Submit(ex)
		}
		settle(t, r, s) // the recorder writes in the background: let it write before the next jump
	}
	stats := r.Close()
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}

	recs := readRecords(t, s, signer) // fails unless verify says intact
	calls := len(ofType(recs, TypeModelCall))
	gaps := ofType(recs, adr.TypeGap)
	if calls+int(stats.Dropped) != 2*len(jumps) {
		t.Errorf("%d calls recorded + %d dropped, want %d in all (stats %+v)", calls, stats.Dropped, 2*len(jumps), stats)
	}
	if len(gaps) != 1 {
		t.Errorf("gaps = %d, want 1", len(gaps))
	}

	parts, err := session.PartFiles(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := adr.VerifyFiles(parts, adr.VerifyOptions{TrustedKeys: map[string]adr.PublicKey{signer.KeyID(): signer.PublicKey()}})
	if err != nil || !rep.Intact() || !rep.Sealed {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	var backwards bool
	for _, w := range rep.Warnings {
		if w.Code == adr.WarnTimeBackwards {
			backwards = true
		}
	}
	if !backwards {
		t.Errorf("a clock that went back left no %s warning: %+v", adr.WarnTimeBackwards, rep.Warnings)
	}
	// 8 jumps with an hour between rotations: a handful of parts, never one
	// per record (a storm) and never just one (a stall after the clock
	// went forward by decades and came back).
	if len(parts) < 2 || len(parts) > 2*len(jumps) {
		t.Errorf("parts = %d for %d records", len(parts), len(recs))
	}
}

// After the clock has gone forward by years and been corrected, rotation by
// time must start counting from the corrected time, not wait for the clock
// to reach the old future.
func TestRotationResumesAfterClockCorrection(t *testing.T) {
	start := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	clk := &jumpClock{now: start}
	signer, err := adr.NewEd25519Signer(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{6}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s, err := session.Create(session.Options{
		Out: t.TempDir(), Signer: signer, Clock: clk.Now,
		Producer:    adr.Producer{Name: "pansophical", Version: "test"},
		RotateEvery: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := func() {
		if _, err := s.Append(adr.Event{Type: "pansophical.test"}); err != nil {
			t.Fatal(err)
		}
	}
	app()
	clk.Set(start.AddDate(10, 0, 0)) // an error sets the clock 10 years ahead
	app()                            // rotates once, as the hour is long past
	clk.Set(start.Add(time.Minute))  // corrected
	app()
	before := partCount(t, s)
	clk.Set(start.Add(2 * time.Hour)) // two real hours later
	app()
	app()
	if after := partCount(t, s); after != before+1 {
		t.Errorf("parts went from %d to %d: rotation by time did not resume after the correction", before, after)
	}
	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
}

// settle waits until the recorder has written everything it was given.
func settle(t *testing.T, r *Recorder, s *session.Session) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	stable := 0
	last, _ := s.Counts()
	for stable < 5 {
		if time.Now().After(deadline) {
			t.Fatal("the recorder did not settle")
		}
		time.Sleep(5 * time.Millisecond)
		used, _, _ := r.Status()
		n, _ := s.Counts()
		if used == 0 && n == last {
			stable++
		} else {
			stable = 0
		}
		last = n
	}
}

func partCount(t *testing.T, s *session.Session) int {
	t.Helper()
	parts, err := session.PartFiles(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	return len(parts)
}
