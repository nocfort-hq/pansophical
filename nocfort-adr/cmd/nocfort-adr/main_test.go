// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

const vectors = "../../testvectors"

func v(name string) string { return filepath.Join(vectors, name) }

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "no_args_prints_usage", wantCode: exitUsage, wantStderr: "usage:"},
		{name: "unknown_command", args: []string{"sign"}, wantCode: exitUsage, wantStderr: `unknown command "sign"`},
		{name: "version", args: []string{"version"}, wantCode: exitOK, wantStdout: "nocfort-adr dev (reads formats nocfort-adr/0.1 and nocfort-adr/0.2)"},
		{name: "help", args: []string{"--help"}, wantCode: exitOK, wantStdout: "usage:"},
		{name: "verify_without_files", args: []string{"verify"}, wantCode: exitUsage, wantStderr: "give at least one file"},
		{name: "verify_bad_flag", args: []string{"verify", "--nope", "x"}, wantCode: exitUsage},
		{name: "verify_missing_key_file", args: []string{"verify", "--key", "missing.pub", v("valid.jsonl")}, wantCode: exitUsage, wantStderr: "missing.pub"},
		{name: "verify_missing_chain_file", args: []string{"verify", "missing.jsonl"}, wantCode: exitUsage, wantStderr: "missing.jsonl"},
		{name: "verify_two_parts_clean", args: []string{"verify", "--key", v("test-key.pub"), v("part-1.jsonl"), v("part-2.jsonl")}, wantCode: exitOK, wantStdout: "VERIFIED"},
		{name: "verify_gap_is_a_warning", args: []string{"verify", "--key", v("test-key.pub"), v("valid.jsonl")}, wantCode: exitWarnings, wantStdout: "gap:"},
		{name: "verify_without_key_warns", args: []string{"verify", v("part-1.jsonl"), v("part-2.jsonl")}, wantCode: exitWarnings, wantStdout: "keys declared in the file (not trusted)"},
		{name: "verify_v02_chain_clean", args: []string{"verify", "--key", v("test-key.pub"), v("v02-valid.jsonl")}, wantCode: exitOK, wantStdout: "erasures (data outside the chain was deleted"},
		{name: "verify_v02_broken_link_warns", args: []string{"verify", "--key", v("test-key.pub"), v("v02-link-hash-mismatch.jsonl")}, wantCode: exitWarnings, wantStdout: "link_hash_mismatch"},
		{name: "verify_edit_fails", args: []string{"verify", "--key", v("test-key.pub"), v("edited-field.jsonl")}, wantCode: exitInvalid, wantStdout: "hash_mismatch"},
		{name: "verify_other_signer_fails", args: []string{"verify", "--key", v("test-key.pub"), v("resigned-other-key.jsonl")}, wantCode: exitInvalid, wantStdout: "unknown_key"},
		{name: "verify_json", args: []string{"verify", "--json", "--key", v("test-key.pub"), v("deleted-record.jsonl")}, wantCode: exitInvalid, wantStdout: `"code":"seq_break"`},
		{name: "keygen_extra_args", args: []string{"keygen", "extra"}, wantCode: exitUsage},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Errorf("exit code = %d, want %d\nstdout: %s\nstderr: %s", got, tc.wantCode, stdout.String(), stderr.String())
			}
			if !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), tc.wantStdout)
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestKeygen_writes_a_usable_key_pair_once(t *testing.T) {
	base := filepath.Join(t.TempDir(), "team")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"keygen", "--out", base}, &stdout, &stderr); code != exitOK {
		t.Fatalf("keygen exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "key id: hybrid:") {
		t.Fatalf("stdout = %q (hybrid keys are the default)", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"keygen", "--out", base}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("second keygen exit %d, want %d (no overwrite)", code, exitUsage)
	}
	stdout.Reset()
	if code := run([]string{"keygen", "--alg", "ed25519", "--out", base + "-ed"}, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), "key id: ed25519:") {
		t.Fatalf("keygen --alg ed25519 exit %d: %q", code, stdout.String())
	}
	if code := run([]string{"keygen", "--alg", "rsa", "--out", base + "-rsa"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("keygen --alg rsa exit %d, want %d", code, exitUsage)
	}
}
