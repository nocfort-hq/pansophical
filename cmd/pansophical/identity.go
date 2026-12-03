// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/nocfort-hq/pansophical/internal/scrub"
)

// identityHeadersEnv names identity headers for containers (decision 0006).
const identityHeadersEnv = "PANSOPHICAL_IDENTITY_HEADERS"

const maxIdentityHeaders = 8

// identityFlag collects repeated --identity-header values.
type identityFlag []string

func (f *identityFlag) String() string { return strings.Join(*f, ",") }

func (f *identityFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// headers returns the flag values and then the environment variable's,
// checked: valid header names, no credential headers, no duplicates.
func (f identityFlag) headers() ([]string, error) {
	names := append([]string{}, f...)
	for n := range strings.SplitSeq(os.Getenv(identityHeadersEnv), ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if !validHeaderName(n) {
			return nil, fmt.Errorf("identity header %q is not a valid header name", scrub.String(n))
		}
		if scrub.IsSensitiveHeader(n) {
			return nil, fmt.Errorf("identity header %q carries credentials and is never recorded", n)
		}
		key := strings.ToLower(n)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	if len(out) > maxIdentityHeaders {
		return nil, fmt.Errorf("at most %d identity headers", maxIdentityHeaders)
	}
	return out, nil
}

// validHeaderName reports whether s is an RFC 9110 token of sane length.
func validHeaderName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", c):
		default:
			return false
		}
	}
	return true
}
