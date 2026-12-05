// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStatusFileWhileRunning(t *testing.T) {
	s, _ := create(t, Options{})
	appendN(t, s, 3)
	s.StartStatus(Status{Mode: "record", Agent: "demo", Command: "demo run"}, func() (int64, int64, int64) { return 2, 64, 1 }, 10*time.Millisecond)
	s.StartStatus(Status{Mode: "ignored"}, nil, 0) // a second call changes nothing

	st, err := ReadStatus(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != StatusVersion || st.Mode != "record" || st.Agent != "demo" || st.PID != os.Getpid() || st.Session != filepath.Base(s.Dir()) {
		t.Errorf("status = %+v", st)
	}
	if st.QueueUsed != 2 || st.QueueLimit != 64 || st.Dropped != 1 || st.Encrypted {
		t.Errorf("probe values = %+v", st)
	}
	if st.Records < 3 || st.Bytes <= 0 {
		t.Errorf("counts = %d records, %d bytes", st.Records, st.Bytes)
	}

	appendN(t, s, 2)
	deadline := time.Now().Add(2 * time.Second)
	for {
		st2, err := ReadStatus(s.Dir())
		if err == nil && st2.Records >= st.Records+2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status not rewritten: %+v %v", st2, err)
		}
		time.Sleep(5 * time.Millisecond)
	}

	live, err := ListLive(filepath.Dir(s.Dir()))
	if err != nil || len(live) != 1 || live[0].State != Running || !live[0].HasStatus {
		t.Fatalf("ListLive = %+v, %v", live, err)
	}

	if err := s.Close("completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadStatus(s.Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("status.json left after Close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), ".status.json.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary file left: %v", err)
	}
	if live, _ := ListLive(filepath.Dir(s.Dir())); len(live) != 0 {
		t.Errorf("sealed session still listed: %+v", live)
	}
}

func TestReadStatusRejectsOtherVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, StatusFile), []byte(`{"status":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadStatus(dir); err == nil {
		t.Error("version 99 accepted")
	}
}

func TestListLiveMissingFolder(t *testing.T) {
	live, err := ListLive(filepath.Join(t.TempDir(), "none"))
	if err != nil || live != nil {
		t.Errorf("ListLive = %v, %v", live, err)
	}
}
