// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "version_command_prints_version", args: []string{"version"}, wantCode: 0, wantStdout: "pansophical dev\n"},
		{name: "version_flag_prints_version", args: []string{"--version"}, wantCode: 0, wantStdout: "pansophical dev\n"},
		{name: "no_args_prints_usage_and_exits_2", args: nil, wantCode: 2, wantStderr: "usage: pansophical version"},
		{name: "unknown_command_prints_usage_and_exits_2", args: []string{"record"}, wantCode: 2, wantStderr: "usage: pansophical version"},
		{name: "extra_args_after_version_are_rejected", args: []string{"version", "x"}, wantCode: 2, wantStderr: "usage: pansophical version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Errorf("exit code = %d, want %d", got, tc.wantCode)
			}
			if stdout.String() != tc.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}
