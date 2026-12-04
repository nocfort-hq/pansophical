// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"strings"
	"testing"
)

const mountinfo = `21 1 0:20 / / rw,relatime - overlay overlay rw,lowerdir=/l,upperdir=/u
22 21 0:21 / /proc rw - proc proc rw
30 21 259:1 /vol /recordings rw,relatime shared:1 - ext4 /dev/nvme0n1p1 rw
31 21 0:30 / /tmp rw - tmpfs tmpfs rw
32 30 0:31 / /recordings/scratch rw - tmpfs tmpfs rw
33 21 259:1 /x /my\040dir rw - ext4 /dev/nvme0n1p1 rw
`

func TestMountType(t *testing.T) {
	for path, want := range map[string]string{
		"/":                     "overlay",
		"/app/out":              "overlay",
		"/recordings":           "ext4",
		"/recordings/a/b":       "ext4",
		"/recordings/scratch/x": "tmpfs",
		"/recordingsX":          "overlay",
		"/tmp/s":                "tmpfs",
		"/my dir/sessions":      "ext4",
	} {
		if got := mountType(strings.NewReader(mountinfo), path); got != want {
			t.Errorf("mountType(%q) = %q, want %q", path, got, want)
		}
	}
	if !ephemeralTypes["overlay"] || !ephemeralTypes["tmpfs"] || ephemeralTypes["ext4"] {
		t.Error("ephemeral types")
	}
}

func TestEphemeralDoesNotFail(t *testing.T) {
	// Whatever the test machine's file system, the call must not panic and
	// a real folder gets an answer.
	typ, _ := Ephemeral(t.TempDir())
	t.Logf("temp dir file system: %q", typ)
}
