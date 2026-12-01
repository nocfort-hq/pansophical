// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
)

// maxDepth bounds nesting so a hostile file cannot exhaust the stack.
const maxDepth = 32

// sigDomain prefixes the signing input (SPEC section 4).
const sigDomain = "NOCFORT-ADR-SIG-v0\n"

// number is a JSON number kept in its raw text form.
type number string

var intRe = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)

// parseStrict parses one JSON value under the SPEC section 1 rules: no
// duplicate names, valid UTF-8, integers only within ±(2^53-1), bounded depth,
// nothing after the value. Objects become map[string]any, arrays []any,
// numbers number, strings string, literals bool or nil.
func parseStrict(b []byte) (any, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	v, err := readNode(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return v, nil
}

func readNode(dec *jsontext.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("nesting deeper than %d", maxDepth)
	}
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	switch tok.Kind() {
	case '{':
		obj := map[string]any{}
		for dec.PeekKind() != '}' {
			tok, err := dec.ReadToken()
			if err != nil {
				return nil, fmt.Errorf("invalid JSON: %w", err)
			}
			name := tok.String() // read before the next decoder call voids tok
			v, err := readNode(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[name] = v
		}
		if _, err := dec.ReadToken(); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.PeekKind() != ']' {
			v, err := readNode(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		if _, err := dec.ReadToken(); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return arr, nil
	case '"':
		return tok.String(), nil
	case '0':
		raw := tok.String()
		if !intRe.MatchString(raw) {
			return nil, fmt.Errorf("number %q is not an integer (write fractions as strings)", raw)
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n > maxSafeInt || n < -maxSafeInt {
			return nil, fmt.Errorf("integer %s is outside ±(2^53-1)", raw)
		}
		return number(raw), nil
	case 't':
		return true, nil
	case 'f':
		return false, nil
	case 'n':
		return nil, nil
	default:
		return nil, fmt.Errorf("invalid JSON token %q", tok.Kind())
	}
}

// hashRecord returns the 32-byte digest and the "sha256:<hex>" form of a raw
// record: SHA-256 over the RFC 8785 form of the record without hash and sig.
// The caller must already have checked raw with parseStrict.
func hashRecord(raw []byte) ([]byte, string, error) {
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &members); err != nil {
		return nil, "", fmt.Errorf("decode record: %w", err)
	}
	delete(members, "hash")
	delete(members, "sig")
	b, err := json.Marshal(members, json.Deterministic(true))
	if err != nil {
		return nil, "", fmt.Errorf("encode record: %w", err)
	}
	v := jsontext.Value(b)
	if err := v.Canonicalize(); err != nil {
		return nil, "", fmt.Errorf("canonicalize record: %w", err)
	}
	sum := sha256.Sum256(v)
	return sum[:], "sha256:" + hex.EncodeToString(sum[:]), nil
}

// signingInput is the byte string the Ed25519 signature covers.
func signingInput(digest []byte) []byte {
	msg := make([]byte, 0, len(sigDomain)+len(digest))
	msg = append(msg, sigDomain...)
	return append(msg, digest...)
}

// canonical returns the RFC 8785 form of a JSON value.
func canonical(b []byte) ([]byte, error) {
	v := jsontext.Value(bytes.Clone(b))
	if err := v.Canonicalize(); err != nil {
		return nil, fmt.Errorf("canonicalize: %w", err)
	}
	return v, nil
}
