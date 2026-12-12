// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package adr

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
)

// This file is the executable form of SPEC section 3. Keep the two in step;
// schema/record.schema.json is the published, non-normative copy for other
// languages.

type rule func(path string, v any) error

type field struct {
	name     string
	required bool
	r        rule
}

func req(name string, r rule) field { return field{name: name, required: true, r: r} }
func opt(name string, r rule) field { return field{name: name, r: r} }

// object accepts exactly the listed members.
func object(fields ...field) rule {
	return func(path string, v any) error {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: must be an object", path)
		}
		known := make(map[string]bool, len(fields))
		for _, f := range fields {
			known[f.name] = true
			fv, present := m[f.name]
			if !present {
				if f.required {
					return fmt.Errorf("%s.%s: required", path, f.name)
				}
				continue
			}
			if err := f.r(path+"."+f.name, fv); err != nil {
				return err
			}
		}
		for name := range m {
			if !known[name] {
				return fmt.Errorf("%s: unknown member %q", path, name)
			}
		}
		return nil
	}
}

// anyObject accepts any object (the producer-defined body).
func anyObject() rule {
	return func(path string, v any) error {
		if _, ok := v.(map[string]any); !ok {
			return fmt.Errorf("%s: must be an object", path)
		}
		return nil
	}
}

func array(minItems int, elem rule) rule {
	return func(path string, v any) error {
		a, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: must be an array", path)
		}
		if len(a) < minItems {
			return fmt.Errorf("%s: needs at least %d item(s)", path, minItems)
		}
		for i, e := range a {
			if err := elem(fmt.Sprintf("%s[%d]", path, i), e); err != nil {
				return err
			}
		}
		return nil
	}
}

func str(minLen, maxLen int) rule {
	return func(path string, v any) error {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: must be a string", path)
		}
		if n := utf8.RuneCountInString(s); n < minLen || n > maxLen {
			return fmt.Errorf("%s: length must be %d-%d characters", path, minLen, maxLen)
		}
		return nil
	}
}

func pattern(re *regexp.Regexp, what string) rule {
	return func(path string, v any) error {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: must be a string", path)
		}
		if !re.MatchString(s) {
			return fmt.Errorf("%s: must be %s", path, what)
		}
		return nil
	}
}

// b64url accepts base64url without padding of exactly one of the given
// lengths, in characters.
func b64url(what string, lengths ...int) rule {
	return func(path string, v any) error {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: must be a string", path)
		}
		if !slices.Contains(lengths, len(s)) || !b64urlRe.MatchString(s) {
			return fmt.Errorf("%s: must be %s", path, what)
		}
		return nil
	}
}

func enum(values ...string) rule {
	return func(path string, v any) error {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: must be a string", path)
		}
		if !slices.Contains(values, s) {
			return fmt.Errorf("%s: must be one of %v", path, values)
		}
		return nil
	}
}

func integer(minValue int64) rule {
	return func(path string, v any) error {
		n, ok := v.(number)
		if !ok {
			return fmt.Errorf("%s: must be an integer", path)
		}
		i, err := strconv.ParseInt(string(n), 10, 64)
		if err != nil || i < minValue {
			return fmt.Errorf("%s: must be an integer ≥ %d", path, minValue)
		}
		return nil
	}
}

func boolean() rule {
	return func(path string, v any) error {
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: must be true or false", path)
		}
		return nil
	}
}

var (
	hashRe    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	chainIDRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	kidRe     = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	typeRe    = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)
	b64urlRe  = regexp.MustCompile(`^[A-Za-z0-9_-]*$`)
	tsRe      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?Z$`)
)

func timestamp() rule {
	return func(path string, v any) error {
		s, ok := v.(string)
		if !ok || !tsRe.MatchString(s) {
			return fmt.Errorf("%s: must be an RFC 3339 UTC time ending in Z", path)
		}
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			return fmt.Errorf("%s: invalid time: %w", path, err)
		}
		return nil
	}
}

func typeName() rule {
	return func(path string, v any) error {
		if err := str(1, 128)(path, v); err != nil {
			return err
		}
		return pattern(typeRe, "dot-separated [a-z0-9_-] segments")(path, v)
	}
}

var (
	hashStr  = pattern(hashRe, "sha256: followed by 64 lowercase hex characters")
	idStr    = str(1, 256)
	shortStr = str(1, 128)
	textStr  = str(0, 4096)

	identityRule = object(req("id", idStr), req("verified", boolean()))
	piiRule      = object(req("type", str(1, 64)), req("count", integer(1)))
	keyInfoRule  = object(
		req("kid", pattern(kidRe, "1-128 characters from [A-Za-z0-9._:-]")),
		req("alg", str(1, 32)),
		req("public_key", b64url("an Ed25519 (32-byte) or hybrid (2,624-byte) key in base64url without padding", 43, 3499)),
	)
)

var recordFields = []field{
	req("v", str(1, 64)),
	req("id", str(1, 128)),
	req("chain_id", pattern(chainIDRe, "1-64 characters from [A-Za-z0-9._:-]")),
	req("seq", integer(0)),
	req("ts", timestamp()),
	req("type", typeName()),
	req("producer", object(req("name", str(1, 64)), req("version", str(1, 64)))),

	opt("actor", object(
		req("type", enum("agent", "user", "service", "process", "model")),
		req("id", idStr),
		req("verified", boolean()),
	)),
	opt("on_behalf_of", identityRule),
	opt("tenant", object(req("id", idStr), opt("end_customer", idStr))),
	opt("action", object(
		req("kind", enum("model_call", "tool_call", "tool_list", "retrieval", "process", "other")),
		opt("name", str(1, 256)),
		opt("target", str(1, 2048)),
		opt("args_raw_hash", hashStr),
		opt("args_decoded_hash", hashStr),
		opt("args_redacted", anyObject()),
	)),
	opt("decision", object(
		req("outcome", enum("observed", "allow", "deny", "approval", "sandbox", "error")),
		opt("reason", textStr),
		opt("policy_version", shortStr),
		opt("policy_layer", shortStr),
		opt("approver", identityRule),
	)),
	opt("context", array(0, object(
		req("source_type", enum("document", "chunk", "vector", "graph_node", "graph_edge", "memory", "web", "tool_result", "other")),
		req("source_id", idStr),
		opt("item_id", idStr),
		opt("content_hash", hashStr),
		opt("trust", enum("trusted", "untrusted", "unknown")),
		opt("pii", array(0, piiRule)),
		opt("retrieved_at", timestamp()),
	))),
	opt("blobs", array(0, object(
		req("role", enum("request", "response", "stdout", "stderr", "other")),
		req("hash", hashStr),
		req("size", integer(0)),
		opt("media_type", str(1, 255)),
	))),
	opt("pii", array(0, piiRule)),
	opt("correlation", object(
		opt("trace_id", shortStr),
		opt("span_id", shortStr),
		opt("parent_id", shortStr),
		opt("request_id", shortStr),
	)),
	opt("body", anyObject()),

	req("prev_hash", hashStr),
	req("alg", str(1, 32)),
	req("kid", pattern(kidRe, "1-128 characters from [A-Za-z0-9._:-]")),
	req("hash", hashStr),
	req("sig", b64url("an Ed25519 (64-byte) or hybrid (4,691-byte) signature in base64url without padding", 86, 6255)),
}

// recordFieldsV02 is recordFields plus the optional members added in 0.2.
var recordFieldsV02 = func() []field {
	out := slices.Clone(recordFields)
	i := slices.IndexFunc(out, func(f field) bool { return f.name == "body" })
	extra := []field{
		opt("links", array(0, object(
			req("relation", enum(RelResultOf, RelFollows, RelSupersedes)),
			req("id", str(1, 128)),
			req("hash", hashStr),
		))),
		opt("delegation", array(0, object(
			req("id", idStr),
			req("type", enum("user", "agent", "service")),
			req("verified", boolean()),
		))),
		opt("repro", object(
			opt("reproducibility_class", enum(ReproExact, ReproReconstructed, ReproNone)),
			opt("engine_build_digest", hashStr),
			opt("policy_digest", hashStr),
			opt("tokenizer_digest", hashStr),
			opt("chat_template_digest", hashStr),
			opt("environment_attestation", object(req("type", shortStr), req("digest", hashStr))),
			opt("model", object(
				req("id", shortStr),
				opt("params", paramsRule()),
				opt("request_hash", hashStr),
				opt("body_hash", hashStr),
			)),
		)),
	}
	return slices.Insert(out, i, extra...)
}()

// paramsRule accepts an object whose values are strings or integers.
func paramsRule() rule {
	return func(path string, v any) error {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: must be an object", path)
		}
		for k, e := range m {
			switch e.(type) {
			case string, number:
			default:
				return fmt.Errorf("%s.%s: must be a string or an integer", path, k)
			}
			if n, ok := e.(number); ok {
				if _, err := strconv.ParseInt(string(n), 10, 64); err != nil {
					return fmt.Errorf("%s.%s: must be an integer", path, k)
				}
			}
		}
		return nil
	}
}

var (
	recordRule    = object(recordFields...)
	recordRuleV02 = object(recordFieldsV02...)
)

// Bodies of reserved types are checked strictly (SPEC section 3.3).
var reservedBodyRules = map[string]rule{
	TypeChainStart: object(req("keys", array(1, keyInfoRule))),
	TypeChainPart:  object(req("part", integer(1)), req("keys", array(1, keyInfoRule))),
	TypeChainEnd:   object(req("records", integer(1)), req("reason", str(1, 128))),
	TypeGap: object(
		req("start", timestamp()),
		req("end", timestamp()),
		req("dropped", integer(0)),
		req("reason", textStr),
	),
}

// reservedBodyRulesV02 adds the types reserved from 0.2.
var reservedBodyRulesV02 = map[string]rule{
	TypeErasure: object(
		req("erased", array(1, object(
			req("hash", hashStr),
			req("role", enum("request", "response", "stdout", "stderr", "other")),
		))),
		req("method", enum(ErasureDeleted, ErasureKeyDestroyed)),
		req("reason", str(1, 4096)),
		opt("request_ref", str(1, 256)),
	),
}

// validateTree checks a parsed record against SPEC section 3 (0.1) or the
// 0.2 additions, chosen by its "v" member.
func validateTree(tree any) error {
	rr, bodies := recordRule, reservedBodyRules
	if m, ok := tree.(map[string]any); ok && m["v"] == VersionV02 {
		rr = recordRuleV02
		bodies = maps.Clone(reservedBodyRules)
		maps.Copy(bodies, reservedBodyRulesV02)
	}
	if err := rr("record", tree); err != nil {
		return err
	}
	m, _ := tree.(map[string]any) // the rule proved both assertions hold
	t, _ := m["type"].(string)
	if t == TypeErasure && m["v"] != VersionV02 {
		return fmt.Errorf("record.type: %s is only defined from %s", t, VersionV02)
	}
	if r, reserved := bodies[t]; reserved {
		body, ok := m["body"]
		if !ok {
			return fmt.Errorf("record.body: required for %s", t)
		}
		return r("record.body", body)
	}
	return nil
}
