// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package scrub removes credentials from anything Pansophical writes to disk:
// HTTP headers, request and response bodies, tool arguments and command lines.
package scrub

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
)

// sensitiveHeaders are dropped entirely (canonical form, lower case).
var sensitiveHeaders = map[string]bool{
	"authorization":        true,
	"proxy-authorization":  true,
	"x-api-key":            true,
	"api-key":              true,
	"x-goog-api-key":       true,
	"cookie":               true,
	"set-cookie":           true,
	"x-amz-security-token": true,
}

// IsSensitiveHeader reports whether a header carries credentials.
func IsSensitiveHeader(name string) bool {
	n := strings.ToLower(name)
	if sensitiveHeaders[n] {
		return true
	}
	return strings.Contains(n, "token") || strings.Contains(n, "secret") || strings.Contains(n, "password") ||
		(strings.HasSuffix(n, "-key") && n != "idempotency-key")
}

// Headers returns a copy of h without credential headers, one value per name,
// each value scrubbed and capped at 1 KiB.
func Headers(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for name, vals := range h {
		if IsSensitiveHeader(name) || len(vals) == 0 {
			continue
		}
		v := String(strings.Join(vals, ", "))
		if len(v) > 1024 {
			v = v[:1024] + "...[truncated]"
		}
		out[strings.ToLower(name)] = v
	}
	return out
}

type pattern struct {
	kind string
	re   *regexp.Regexp
	// hints: the regexp runs only if the text contains one of these
	// literals. Regexps are slow on large bodies; most text has no hint.
	hints []string
}

func (p pattern) mayMatch(s string) bool {
	for _, h := range p.hints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}

func (p pattern) mayMatchBytes(b []byte) bool {
	for _, h := range p.hints {
		if bytes.Contains(b, []byte(h)) {
			return true
		}
	}
	return false
}

// Order matters: specific patterns before general ones.
var patterns = []pattern{
	{"private_key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), []string{"PRIVATE KEY-----"}},
	{"anthropic_key", regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{10,}`), []string{"sk-ant-"}},
	{"openai_key", regexp.MustCompile(`sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_\-]{20,}`), []string{"sk-"}},
	{"aws_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), []string{"AKIA", "ASIA"}},
	{"github_token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,})\b`), []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}},
	{"slack_token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`), []string{"xox"}},
	{"google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`), []string{"AIza"}},
	{"bearer_token", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=\-]{16,}`), []string{"earer", "EARER"}},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`), []string{"eyJ"}},
}

// String replaces known secret patterns with [REDACTED:<kind>].
func String(s string) string {
	for _, p := range patterns {
		if p.mayMatch(s) && p.re.MatchString(s) {
			s = p.re.ReplaceAllString(s, "[REDACTED:"+p.kind+"]")
		}
	}
	return s
}

// Bytes is String for byte slices. It returns b itself when nothing matched.
func Bytes(b []byte) []byte {
	for _, p := range patterns {
		if p.mayMatchBytes(b) && p.re.Match(b) {
			b = p.re.ReplaceAll(b, []byte("[REDACTED:"+p.kind+"]"))
		}
	}
	return b
}

// Args scrubs a command line: secret patterns, and the value after flags
// whose name suggests a secret (--api-key X, --token=X).
func Args(argv []string) []string {
	out := make([]string, len(argv))
	redactNext := false
	for i, a := range argv {
		switch {
		case redactNext:
			out[i] = "[REDACTED:argument]"
			redactNext = false
		case strings.HasPrefix(a, "-") && looksSecretFlag(a):
			if name, _, ok := strings.Cut(a, "="); ok {
				out[i] = name + "=[REDACTED:argument]"
			} else {
				out[i] = a
				redactNext = true
			}
		default:
			out[i] = String(a)
		}
	}
	return out
}

func looksSecretFlag(a string) bool {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimLeft(a, "-")), "=")
	for _, w := range []string{"key", "token", "secret", "password", "passwd", "auth"} {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}
