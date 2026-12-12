// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The detector protocol (docs/redaction.md). A detector is a small HTTP
// service, usually running a model such as GLiNER-PII on this machine:
//
//	GET  {url}/info    -> {"name": "...", "version": "...", "sha256": "..."}
//	POST {url}/detect  {"text": "..."} -> {"entities": [{"start": 3, "end": 15, "label": "person"}]}
//
// start and end count Unicode characters (code points), end exclusive, as
// Python reports them. The detector decides what counts as personal data;
// Pansophical only masks what it names.

const (
	detectTimeout  = 15 * time.Second
	maxChunk       = 8000    // bytes sent per request
	maxResponse    = 4 << 20 // bytes read from a detector reply
	maxEntitiesPer = 10000   // per request
	errorMask      = "[REDACTED:detector_error]"
)

// DetectorInfo is what a detector says about itself. It is written into the
// recording's start record so a reader can tell which model masked it.
type DetectorInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// String is the one-line form used in logs and records.
func (i DetectorInfo) String() string {
	s := i.Name
	if i.Version != "" {
		s += " " + i.Version
	}
	if i.SHA256 != "" {
		s += " sha256:" + i.SHA256
	} else {
		s += " (unpinned)"
	}
	return s
}

// Detector asks a local service which parts of a text are personal data.
type Detector struct {
	base   string
	client *http.Client
	labels map[string]bool // empty: every label the detector returns
	info   DetectorInfo

	// OnError, if set, is called with the first error of a run of errors.
	OnError func(error)

	mu     sync.Mutex
	failed bool
}

// NewDetector connects to the detector at rawURL and reads its /info. Unless
// remote is true the URL must point at this machine, because the text sent is
// the very data being protected. A non-empty wantSHA256 must match what the
// detector reports. It fails when the detector cannot be reached: a recording
// that was asked to be masked must not start unmasked.
func NewDetector(rawURL string, labels []string, remote bool, wantSHA256 string) (*Detector, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("detector URL %q: use http://127.0.0.1:PORT", rawURL)
	}
	if !remote && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("detector %s is not on this machine, and the text sent to it is the data being protected; use a loopback address, or allow a remote detector explicitly", u.Host)
	}
	d := &Detector{
		base:   strings.TrimRight(u.String(), "/"),
		client: &http.Client{Timeout: detectTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		labels: map[string]bool{},
	}
	for _, l := range labels {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			d.labels[l] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), detectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/info", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("detector %s: %w", u.Host, err)
	}
	body, err := d.do(req)
	if err != nil {
		return nil, fmt.Errorf("detector %s: %w", u.Host, err)
	}
	if err := json.Unmarshal(body, &d.info); err != nil || d.info.Name == "" {
		return nil, fmt.Errorf("detector %s: /info must answer {\"name\": ..., \"version\": ..., \"sha256\": ...}", u.Host)
	}
	d.info.SHA256 = strings.ToLower(d.info.SHA256)
	if want := strings.ToLower(strings.TrimSpace(wantSHA256)); want != "" && want != d.info.SHA256 {
		return nil, fmt.Errorf("detector %s reports model sha256 %q, but %q was required", u.Host, d.info.SHA256, want)
	}
	return d, nil
}

// Info is what the detector said about itself at start-up.
func (d *Detector) Info() DetectorInfo { return d.info }

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (d *Detector) do(req *http.Request) ([]byte, error) {
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", req.URL.Path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	if len(b) > maxResponse {
		return nil, fmt.Errorf("%s: reply larger than %d bytes", req.URL.Path, maxResponse)
	}
	return b, nil
}

type span struct {
	start, end int // byte offsets into the text
	label      string
}

// Mask returns b with every entity the detector names replaced by
// [REDACTED:<label>]. If the detector fails, the whole payload is replaced by
// [REDACTED:detector_error]: when masking was asked for, losing a record's
// content is safer than writing it unmasked.
func (d *Detector) Mask(b []byte) []byte {
	if len(bytes.TrimSpace(b)) == 0 {
		return b
	}
	out := make([]byte, 0, len(b))
	for _, chunk := range chunks(b) {
		spans, err := d.detect(chunk)
		if err != nil {
			d.fail(err)
			return []byte(errorMask)
		}
		out = append(out, replaceSpans(chunk, spans)...)
	}
	d.mu.Lock()
	d.failed = false
	d.mu.Unlock()
	return out
}

func (d *Detector) fail(err error) {
	d.mu.Lock()
	first := !d.failed
	d.failed = true
	d.mu.Unlock()
	if first && d.OnError != nil {
		d.OnError(err)
	}
}

func (d *Detector) detect(chunk []byte) ([]span, error) {
	if !utf8.Valid(chunk) {
		chunk = bytes.ToValidUTF8(chunk, []byte("�"))
	}
	payload, err := json.Marshal(map[string]string{"text": string(chunk)})
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), detectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+"/detect", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	body, err := d.do(req)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Entities []struct {
			Start *int   `json:"start"`
			End   *int   `json:"end"`
			Label string `json:"label"`
		} `json:"entities"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return nil, fmt.Errorf("/detect: not the expected JSON: %w", err)
	}
	if len(reply.Entities) > maxEntitiesPer {
		return nil, errors.New("/detect: too many entities")
	}
	// Convert code point offsets to byte offsets once.
	runeToByte := make([]int, 0, len(chunk)+1)
	for i := range string(chunk) {
		runeToByte = append(runeToByte, i)
	}
	runeToByte = append(runeToByte, len(chunk))
	n := len(runeToByte) - 1
	var spans []span
	for _, e := range reply.Entities {
		if e.Start == nil || e.End == nil || *e.Start < 0 || *e.End > n || *e.Start >= *e.End {
			return nil, errors.New("/detect: an entity has offsets outside the text")
		}
		label := strings.ToLower(strings.TrimSpace(e.Label))
		if len(d.labels) > 0 && !d.labels[label] {
			continue
		}
		label = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return '_'
		}, label)
		if !kindRe.MatchString(label) {
			label = "entity"
		}
		spans = append(spans, span{runeToByte[*e.Start], runeToByte[*e.End], label})
	}
	return spans, nil
}

// replaceSpans masks the spans; overlapping ones are merged under the first.
func replaceSpans(text []byte, spans []span) []byte {
	if len(spans) == 0 {
		return text
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out []byte
	pos := 0
	for _, s := range spans {
		if s.start < pos {
			if s.end > pos {
				pos = s.end // an overlapping span widens the mask
			}
			continue
		}
		out = append(out, text[pos:s.start]...)
		out = append(out, "[REDACTED:"+s.label+"]"...)
		pos = s.end
	}
	return append(out, text[pos:]...)
}

// chunks splits b into pieces of at most maxChunk bytes, at a space or
// newline when there is one and never inside a character. An entity that
// straddles a cut can be missed.
func chunks(b []byte) [][]byte {
	var out [][]byte
	for len(b) > maxChunk {
		cut := maxChunk
		if i := bytes.LastIndexAny(b[:cut], " \n"); i > maxChunk/2 {
			cut = i + 1
		}
		for cut > 0 && !utf8.RuneStart(b[cut]) {
			cut--
		}
		out = append(out, b[:cut])
		b = b[cut:]
	}
	return append(out, b)
}
