// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// fakeDetector marks every occurrence of each word in names as a "person",
// reporting offsets in characters, as a Python service does.
func fakeDetector(t *testing.T, sha string, names ...string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(DetectorInfo{Name: "fake-ner", Version: "1", SHA256: sha})
	})
	mux.HandleFunc("/detect", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		runes := []rune(in.Text)
		var ents []map[string]any
		for _, n := range names {
			nr := []rune(n)
			for i := 0; i+len(nr) <= len(runes); i++ {
				if string(runes[i:i+len(nr)]) == n {
					ents = append(ents, map[string]any{"start": i, "end": i + len(nr), "label": "Person"})
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"entities": ents})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestDetectorMasks(t *testing.T) {
	srv := fakeDetector(t, "abc123", "Jane Doe", "Zoë")
	d, err := NewDetector(srv.URL, nil, false, "ABC123")
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Info().String(); got != "fake-ner 1 sha256:abc123" {
		t.Fatalf("info: %q", got)
	}
	// Multi-byte text before the name proves offsets are converted from characters.
	in := "héllo wörld, Jane Doe met Zoë and Jane Doe again"
	want := "héllo wörld, [REDACTED:person] met [REDACTED:person] and [REDACTED:person] again"
	if got := string(d.Mask([]byte(in))); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDetectorLabelsFilter(t *testing.T) {
	srv := fakeDetector(t, "", "Jane")
	d, err := NewDetector(srv.URL, []string{"address"}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(d.Mask([]byte("Jane"))); got != "Jane" {
		t.Fatalf("a label that was not asked for was masked: %q", got)
	}
}

func TestDetectorPinAndLocality(t *testing.T) {
	srv := fakeDetector(t, "abc123")
	if _, err := NewDetector(srv.URL, nil, false, "ffff"); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("a wrong pin must be refused, got %v", err)
	}
	for _, bad := range []string{"http://example.com:8000", "http://10.1.2.3:8000", "ftp://127.0.0.1", "http://u:p@127.0.0.1:1", "127.0.0.1:8000", ""} {
		if _, err := NewDetector(bad, nil, false, ""); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if _, err := NewDetector("http://example.com:1", nil, true, ""); err == nil || strings.Contains(err.Error(), "not on this machine") {
		t.Errorf("an explicitly allowed remote detector should only fail to connect, got %v", err)
	}
	if _, err := NewDetector("http://127.0.0.1:1", nil, false, ""); err == nil {
		t.Error("an unreachable detector must stop start-up")
	}
}

func TestDetectorFailsClosed(t *testing.T) {
	var broken atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/info", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"name":"x"}`)) })
	mux.HandleFunc("/detect", func(w http.ResponseWriter, _ *http.Request) {
		if broken.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"entities":[]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	d, err := NewDetector(srv.URL, nil, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var errs int
	d.OnError = func(error) { errs++ }
	if got := string(d.Mask([]byte("secret text"))); got != "secret text" {
		t.Fatalf("healthy: %q", got)
	}
	broken.Store(true)
	for i := 0; i < 3; i++ {
		if got := string(d.Mask([]byte("secret text"))); got != errorMask {
			t.Fatalf("a failing detector must not let text through, got %q", got)
		}
	}
	if errs != 1 {
		t.Fatalf("OnError should fire once per run of failures, fired %d times", errs)
	}
	broken.Store(false)
	d.Mask([]byte("ok"))
	broken.Store(true)
	d.Mask([]byte("again"))
	if errs != 2 {
		t.Fatalf("a new failure after recovery should be reported, got %d", errs)
	}
}

func TestDetectorRejectsBadOffsets(t *testing.T) {
	for name, reply := range map[string]string{
		"past end": `{"entities":[{"start":0,"end":99,"label":"p"}]}`,
		"negative": `{"entities":[{"start":-1,"end":2,"label":"p"}]}`,
		"empty":    `{"entities":[{"start":2,"end":2,"label":"p"}]}`,
		"missing":  `{"entities":[{"label":"p"}]}`,
		"not json": `nope`,
	} {
		mux := http.NewServeMux()
		mux.HandleFunc("/info", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"name":"x"}`)) })
		mux.HandleFunc("/detect", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) })
		srv := httptest.NewServer(mux)
		d, err := NewDetector(srv.URL, nil, false, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := string(d.Mask([]byte("hello"))); got != errorMask {
			t.Errorf("%s: got %q, want the error mask", name, got)
		}
		srv.Close()
	}
}

func TestReplaceSpansOverlap(t *testing.T) {
	// b overlaps a and widens the mask to its end; c stands alone.
	got := string(replaceSpans([]byte("0123456789"), []span{{4, 8, "b"}, {2, 5, "a"}, {9, 10, "c"}}))
	if want := "01[REDACTED:a]8[REDACTED:c]"; got != want {
		t.Fatalf("overlapping spans: got %q, want %q", got, want)
	}
}

func TestChunks(t *testing.T) {
	text := strings.Repeat("word é ", 5000)
	parts := chunks([]byte(text))
	if len(parts) < 3 {
		t.Fatalf("expected several chunks, got %d", len(parts))
	}
	var joined []byte
	for _, p := range parts {
		if len(p) > maxChunk || !utf8.Valid(p) {
			t.Fatalf("bad chunk: %d bytes, valid=%v", len(p), utf8.Valid(p))
		}
		joined = append(joined, p...)
	}
	if string(joined) != text {
		t.Fatal("chunks do not add up to the text")
	}
}

func TestRulesWithDetectorOnly(t *testing.T) {
	srv := fakeDetector(t, "", "Jane")
	d, err := NewDetector(srv.URL, nil, false, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Compile(Config{}, nil, d)
	if err != nil || r == nil {
		t.Fatalf("a detector alone is a valid setup: %v %v", r, err)
	}
	SetRules(r)
	t.Cleanup(func() { SetRules(nil) })
	if got := string(Content([]byte("Jane wrote to jane@example.com"))); got != "[REDACTED:person] wrote to jane@example.com" {
		t.Fatalf("got %q", got)
	}
	if !strings.Contains(r.Active(), "fake-ner") {
		t.Fatalf("Active should name the model: %q", r.Active())
	}
}
