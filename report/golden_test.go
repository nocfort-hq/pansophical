// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden reports in testdata")

// TestGolden compares the sample session's three pages with the files in
// testdata. After an intended change: go test ./report -run TestGolden -update
func TestGolden(t *testing.T) {
	for _, mode := range []Mode{Full, Redacted, Summary} {
		got := []byte(render(t, sample(), mode))
		path := filepath.Join("testdata", "golden-"+mode.String()+".html")
		if *update {
			if err := os.WriteFile(path, got, 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path) //nolint:gosec // test data
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s page differs from %s; run with -update if the change is intended", mode, path)
		}
	}
}

// TestWriteBrowserFixtures writes pages for the browser check in
// test/browser. It runs only when PANSOPHICAL_BROWSER_FIXTURES names a
// folder.
func TestWriteBrowserFixtures(t *testing.T) {
	dir := os.Getenv("PANSOPHICAL_BROWSER_FIXTURES")
	if dir == "" {
		t.Skip("PANSOPHICAL_BROWSER_FIXTURES not set")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	write := func(name string, in Input, mode Mode) {
		var buf bytes.Buffer
		if err := Render(&buf, in, Options{Mode: mode, Now: fixedNow}); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(name+".html", buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []Mode{Full, Redacted, Summary} {
		write(mode.String(), sample(), mode)
	}
	write("large", manyRecords(10000), Full)
}
