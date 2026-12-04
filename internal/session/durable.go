// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bufio"
	"io"
	"path/filepath"
	"strings"
)

// ephemeralTypes are file systems whose contents vanish when the container
// or machine stops: a container's own writable layer and memory-backed
// file systems (decision note 0012, G3).
var ephemeralTypes = map[string]bool{"overlay": true, "tmpfs": true, "ramfs": true, "aufs": true}

// Ephemeral reports whether dir is on a file system that does not outlive
// the container (a container's root overlay, tmpfs), and its type. It
// answers false wherever it cannot tell, including on every OS but Linux.
func Ephemeral(dir string) (string, bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	return ephemeralFromMounts(abs)
}

// mountType finds the file system type of the longest mount point that
// contains path, reading /proc/self/mountinfo lines.
func mountType(r io.Reader, path string) string {
	best, typ := -1, ""
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		// id parent major:minor root mountpoint options [optional...] - fstype source superoptions
		pre, post, ok := strings.Cut(sc.Text(), " - ")
		if !ok {
			continue
		}
		f := strings.Fields(pre)
		p := strings.Fields(post)
		if len(f) < 5 || len(p) < 1 {
			continue
		}
		mp := unescapeMount(f[4])
		if !within(path, mp) || len(mp) < best {
			continue
		}
		best, typ = len(mp), p[0]
	}
	return typ
}

func within(path, mp string) bool {
	if mp == "/" {
		return true
	}
	return path == mp || strings.HasPrefix(path, mp+"/")
}

// unescapeMount undoes the octal escapes mountinfo uses for spaces and
// other special characters (\040 and so on).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1:i+4]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(s string) bool {
	if len(s) != 3 {
		return false
	}
	for i := range 3 {
		if s[i] < '0' || s[i] > '7' {
			return false
		}
	}
	return true
}
