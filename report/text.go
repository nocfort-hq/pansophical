// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// visible makes characters that could hide or reorder text visible:
// bidirectional controls, zero-width characters and other control
// characters become ⟨U+XXXX⟩. Newlines and tabs stay. Invalid UTF-8 becomes
// U+FFFD. html/template escapes the result for HTML.
func visible(s string) string {
	if !needsVisible(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == utf8.RuneError && n == 1:
			b.WriteRune(unicode.ReplacementChar)
		case hidden(r):
			fmt.Fprintf(&b, "⟨U+%04X⟩", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func needsVisible(s string) bool {
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && n == 1) || hidden(r) {
			return true
		}
		i += n
	}
	return false
}

func hidden(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
		return true
	case r >= 0x200b && r <= 0x200f, // zero-width and direction marks
		r >= 0x202a && r <= 0x202e, // bidi embeddings and overrides
		r >= 0x2060 && r <= 0x2069, // word joiner, invisible operators, bidi isolates
		r == 0xfeff, r == 0x061c, r == 0x00ad:
		return true
	case r >= 0xe0000 && r <= 0xe007f: // tag characters
		return true
	}
	return false
}

// oneLine shortens s to one line of at most n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// fingerprint is the masked form of a value on a redacted page.
func fingerprint(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("masked (sha256:%s, %d bytes)", hex.EncodeToString(sum[:]), len(b))
}

// hostOnly keeps the scheme and host of a URL and drops the path and query.
// A value that is not a URL is left out.
func hostOnly(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "masked"
	}
	return u.Scheme + "://" + u.Host
}

// pathOnly drops the query string from a request path.
func pathOnly(s string) string {
	p, _, _ := strings.Cut(s, "?")
	return p
}

// prettyBody returns a payload as display text: JSON indented, SSE and text
// as they are, binary described. The second result says it was cut.
func prettyBody(b []byte, limit int) (string, bool) {
	if !utf8.Valid(b) {
		return fmt.Sprintf("(binary, %d bytes, not shown)", len(b)), false
	}
	if t := bytes.TrimSpace(b); len(t) > 0 && (t[0] == '{' || t[0] == '[') && len(t) <= 4*limit {
		v := jsontext.Value(append([]byte(nil), t...))
		if v.Indent(jsontext.WithIndent("  ")) == nil {
			b = v
		}
	}
	cut := false
	if len(b) > limit {
		b = b[:limit]
		for len(b) > 0 && !utf8.Valid(b) {
			b = b[:len(b)-1]
		}
		cut = true
	}
	return string(b), cut
}
