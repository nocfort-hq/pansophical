// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	"go.yaml.in/yaml/v4"
)

// Config is the content of a redaction file (--redact-config). Every part is
// optional.
//
//	pii: [email, card]          # built-in kinds, same as --redact-pii
//	patterns:
//	  - name: employee_id       # shows as [REDACTED:employee_id]
//	    regex: 'EMP-\d{6}'
//	fields: [patient_name, dob] # JSON keys whose values are always masked
type Config struct {
	PII      []string       `yaml:"pii"`
	Patterns []NamedPattern `yaml:"patterns"`
	Fields   []string       `yaml:"fields"`
	Model    ModelConfig    `yaml:"model"`
}

// ModelConfig points at a detector service (docs/redaction.md).
type ModelConfig struct {
	URL         string   `yaml:"url"`
	Labels      []string `yaml:"labels"`
	SHA256      string   `yaml:"sha256"`
	AllowRemote bool     `yaml:"allow_remote"`
}

// NamedPattern is one custom regular expression (Go RE2 syntax).
type NamedPattern struct {
	Name  string `yaml:"name"`
	Regex string `yaml:"regex"`
}

// maxConfigBytes bounds a redaction file; a bigger one is a mistake.
const maxConfigBytes = 1 << 20

// LoadConfig reads a redaction file. Unknown keys are an error, so a typo does
// not silently turn redaction off.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path) //nolint:gosec // path chosen by the user
	if err != nil {
		return c, fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > maxConfigBytes {
		return c, fmt.Errorf("%s: larger than %d bytes", path, maxConfigBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// builtin is a PII kind that needs more than a regular expression to avoid
// masking ordinary numbers; valid, when set, must accept the match.
type builtin struct {
	pattern
	valid func(string) bool
}

var kindRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

var builtins = map[string]builtin{
	"email": {pattern: pattern{"email", regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`), []string{"@"}}},
	"card":  {pattern: pattern{"credit_card", regexp.MustCompile(`\b\d(?:[ \-]?\d){12,18}\b`), nil}, valid: validCard},
	"iban":  {pattern: pattern{"iban", regexp.MustCompile(`\b[A-Z]{2}\d{2}(?: ?[A-Z0-9]{4}){2,7}(?: ?[A-Z0-9]{1,3})?\b`), nil}, valid: validIBAN},
	"ssn":   {pattern: pattern{"ssn", regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), []string{"-"}}, valid: validSSN},
	"phone": {pattern: pattern{"phone", regexp.MustCompile(`\+\d{1,3}[ .\-]?(?:\(\d{1,4}\)[ .\-]?)?\d{1,4}(?:[ .\-]\d{2,4}){1,4}\b|\+\d{8,15}\b|\(\d{3}\)[ .\-]?\d{3}[ .\-]\d{4}\b|\b\d{3}[ .\-]\d{3}[ .\-]\d{4}\b`), nil}, valid: validPhone},
	"ip":    {pattern: pattern{"ip_address", regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`), []string{"."}}},
}

// PIIKinds lists the names --redact-pii accepts, besides "all".
func PIIKinds() []string {
	out := make([]string, 0, len(builtins))
	for k := range builtins {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type customRule struct {
	pattern
}

type fieldRule struct {
	name    string
	plain   *regexp.Regexp // "key": value
	escaped *regexp.Regexp // \"key\": \"value\" (JSON inside a JSON string)
}

// Rules is a compiled set of content redaction rules. The zero value and nil
// do nothing.
type Rules struct {
	builtins []builtin
	custom   []customRule
	fields   []fieldRule
	detector *Detector
}

// Compile builds Rules from a Config and a list of built-in kinds (from
// --redact-pii). It returns nil Rules when nothing is asked for.
func Compile(cfg Config, kinds []string, det *Detector) (*Rules, error) {
	r := &Rules{detector: det}
	seen := map[string]bool{}
	for _, k := range append(append([]string{}, cfg.PII...), kinds...) {
		k = strings.ToLower(strings.TrimSpace(k))
		switch k {
		case "":
		case "all":
			for _, name := range PIIKinds() {
				if !seen[name] {
					seen[name] = true
					r.builtins = append(r.builtins, builtins[name])
				}
			}
		default:
			b, ok := builtins[k]
			if !ok {
				return nil, fmt.Errorf("unknown PII kind %q: use %s or all", k, strings.Join(PIIKinds(), ", "))
			}
			if !seen[k] {
				seen[k] = true
				r.builtins = append(r.builtins, b)
			}
		}
	}
	names := map[string]bool{}
	for _, np := range cfg.Patterns {
		if !kindRe.MatchString(np.Name) {
			return nil, fmt.Errorf("pattern name %q: use lower-case letters, digits and _, starting with a letter", np.Name)
		}
		if names[np.Name] {
			return nil, fmt.Errorf("pattern %q is listed twice", np.Name)
		}
		names[np.Name] = true
		re, err := regexp.Compile(np.Regex)
		if err != nil {
			return nil, fmt.Errorf("pattern %q: %w", np.Name, err)
		}
		if re.MatchString("") {
			return nil, fmt.Errorf("pattern %q matches the empty text and would mask everything", np.Name)
		}
		r.custom = append(r.custom, customRule{pattern{np.Name, re, nil}})
	}
	for _, f := range cfg.Fields {
		f = strings.TrimSpace(f)
		if f == "" || len(f) > 200 {
			return nil, fmt.Errorf("field name %q: give a JSON key of 1 to 200 characters", f)
		}
		q := regexp.QuoteMeta(f)
		r.fields = append(r.fields, fieldRule{
			name:    f,
			plain:   regexp.MustCompile(`(?i)("` + q + `"\s*:\s*)(?:"(?:[^"\\]|\\.)*"|-?[0-9][^,}\]\s]*|true|false|null)`),
			escaped: regexp.MustCompile(`(?i)(\\"` + q + `\\"\s*:\s*)(?:\\"(?:[^\\"]|\\[^"])*\\"|-?[0-9][^,}\]\s\\]*|true|false|null)`),
		})
	}
	if len(r.builtins)+len(r.custom)+len(r.fields) == 0 && det == nil {
		return nil, nil
	}
	return r, nil
}

// Active reports what is switched on, for a start-up line.
func (r *Rules) Active() string {
	if r == nil {
		return ""
	}
	var parts []string
	for _, b := range r.builtins {
		parts = append(parts, b.kind)
	}
	for _, c := range r.custom {
		parts = append(parts, c.kind)
	}
	if len(r.fields) > 0 {
		parts = append(parts, fmt.Sprintf("%d JSON field(s)", len(r.fields)))
	}
	if r.detector != nil {
		parts = append(parts, "model "+r.detector.Info().String())
	}
	return strings.Join(parts, ", ")
}

var active atomic.Pointer[Rules]

// Describe says what content redaction is on, for the start record of a
// recording: "off", or the list Active gives.
func Describe() string {
	if r := active.Load(); r != nil {
		return r.Active()
	}
	return "off"
}

// SetRules switches content redaction on (or, with nil, off) for Content and
// ContentString. Call it once at start-up.
func SetRules(r *Rules) { active.Store(r) }

// Content scrubs a recorded payload: secrets (as Bytes does), then whatever
// PII and custom rules are switched on. Use it for what the agent and the
// model said. Use Bytes and String for anything that may be an error message
// or a URL, where an IP address or e-mail is not personal data.
func Content(b []byte) []byte {
	b = Bytes(b)
	if r := active.Load(); r != nil {
		return r.apply(b)
	}
	return b
}

// ContentString is Content for strings.
func ContentString(s string) string {
	s = String(s)
	if r := active.Load(); r != nil {
		return string(r.apply([]byte(s)))
	}
	return s
}

func (r *Rules) apply(b []byte) []byte {
	for _, f := range r.fields {
		if !bytes.Contains(bytes.ToLower(b), []byte(strings.ToLower(f.name))) {
			continue
		}
		b = f.plain.ReplaceAll(b, []byte(`${1}"[REDACTED:field]"`))
		b = f.escaped.ReplaceAll(b, []byte(`${1}\"[REDACTED:field]\"`))
	}
	for _, c := range r.custom {
		b = c.re.ReplaceAll(b, []byte("[REDACTED:"+c.kind+"]"))
	}
	for _, p := range r.builtins {
		if len(p.hints) > 0 && !p.mayMatchBytes(b) {
			continue
		}
		tag := []byte("[REDACTED:" + p.kind + "]")
		if p.valid == nil {
			b = p.re.ReplaceAll(b, tag)
			continue
		}
		b = p.re.ReplaceAllFunc(b, func(m []byte) []byte {
			if p.valid(string(m)) {
				return tag
			}
			return m
		})
	}
	if r.detector != nil {
		// Last, on text the cheaper rules have already shortened.
		b = r.detector.Mask(b)
	}
	return b
}

func digitsOf(s string) string {
	var sb strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' {
			sb.WriteRune(c)
		}
	}
	return sb.String()
}

// validCard accepts 13 to 19 digits that pass the Luhn check.
func validCard(s string) bool {
	d := digitsOf(s)
	if len(d) < 13 || len(d) > 19 {
		return false
	}
	sum, alt := 0, false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if alt {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
		alt = !alt
	}
	return sum%10 == 0
}

// validIBAN accepts a string whose mod-97 check is 1.
func validIBAN(s string) bool {
	s = strings.ReplaceAll(s, " ", "")
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	s = s[4:] + s[:4]
	rem := 0
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return rem == 1
}

// validSSN rejects the ranges the US never issues.
func validSSN(s string) bool {
	area, group, serial := s[:3], s[4:6], s[7:]
	return area != "000" && area != "666" && area[0] != '9' && group != "00" && serial != "0000"
}

// validPhone accepts 8 to 15 digits, which also keeps dates and short IDs out.
func validPhone(s string) bool {
	n := len(digitsOf(s))
	return n >= 8 && n <= 15
}
