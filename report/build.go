// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// page is everything the template shows. Redaction happens while it is
// built, so the template never sees a value the mode does not allow.
type page struct {
	Title, Mode             string
	Full, Redacted, Summary bool
	CSP                     string
	Logo                    any
	Generated, Generator    string
	Hint                    string
	Header                  []kv
	Verify                  verifyView
	Counts                  []kv
	Models                  []modelRow
	TokenDetails            bool // some model reported cached, cache-write or reasoning tokens
	Tools                   []toolRow
	Offered                 []string
	Identities              []string
	Servers                 []server
	Rows                    []row
	Kinds                   []string
	Notes                   []string
	HasSpans, HasUnreported bool
}

type kv struct{ K, V string }

type verifyView struct {
	Class, Headline string
	Lines           []string
	Problems        []string
	Warnings        []string
	Gaps            []string
	LastHash        string
}

type modelRow struct {
	Source, Provider, Model string
	Calls, Errors           int64
	// Token counts add up only the calls that reported them (decision note
	// 0020); the page says "not reported" or "N of M calls" instead of showing
	// a 0 that nobody reported.
	In, Out, Cached, Write, Reason tokenSum
}

// tokenSum is one token count summed over a model's calls.
type tokenSum struct {
	Sum      int64 // over the calls that reported it
	Reported int64 // how many calls reported it
}

func (t *tokenSum) add(m map[string]any, key string) {
	if n, ok := num(m, key); ok && n >= 0 {
		t.Sum += n
		t.Reported++
	}
}

// The page's token cells.
func (r modelRow) InText() string     { return r.In.text(r.Calls) }
func (r modelRow) OutText() string    { return r.Out.text(r.Calls) }
func (r modelRow) CachedText() string { return r.Cached.text(r.Calls) }
func (r modelRow) WriteText() string  { return r.Write.text(r.Calls) }
func (r modelRow) ReasonText() string { return r.Reason.text(r.Calls) }

// text is what the page shows for a model with the given number of calls.
func (t tokenSum) text(calls int64) string {
	switch {
	case t.Reported == 0:
		return notReported
	case t.Reported < calls:
		return fmt.Sprintf("%d (%d of %d calls)", t.Sum, t.Reported, calls)
	}
	return strconv.FormatInt(t.Sum, 10)
}

// tokenWord is one count of a single call for a headline: the number, or
// "not reported". Older recordings wrote -1 for a count the reply did not carry.
func tokenWord(m map[string]any, key string) string {
	if n, ok := num(m, key); ok && n >= 0 {
		return strconv.FormatInt(n, 10)
	}
	return notReported
}

const notReported = "not reported"

type toolRow struct {
	Source, Name string
	Calls        int64
}

type server struct {
	Name, Version, Protocol string
	Changed                 bool
	Tools                   []kv // name, description fingerprint
}

type row struct {
	Anchor, Offset, Time       string
	Kind, Label, Source, Title string
	Class, Status, Latency     string
	Problem                    bool
	Links                      []link
	Fields                     []kv
	Bodies                     []bodyView
	Hash, KID                  string
}

type link struct{ Label, Anchor string }

type bodyView struct{ Label, Text, Note string }

const (
	clsOK   = "ok"
	clsWarn = "warn"
	clsInfo = "info"
	clsErr  = "err"
)

type builder struct {
	in    Input
	opts  Options
	p     *page
	total int64
	bad   map[int64]bool
}

func build(in Input, opts Options) *page {
	p := &page{
		Mode:      opts.Mode.String(),
		Full:      opts.Mode == Full,
		Redacted:  opts.Mode == Redacted,
		Summary:   opts.Mode == Summary,
		CSP:       csp,
		Logo:      logoURL,
		Generated: opts.Now().UTC().Format(time.RFC3339),
		Generator: visible(in.Meta.Generator),
		Hint:      visible(in.Meta.FullReportHint),
		Title:     visible(nonEmpty(in.Meta.Name, "recording")),
	}
	b := &builder{in: in, opts: opts, p: p, bad: map[int64]bool{}}
	b.verify()
	b.header()
	b.rows()
	b.summary()
	return p
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (b *builder) verify() {
	v := &b.p.Verify
	rep := b.in.Verify
	if n := len(b.in.Records); n > 0 {
		v.LastHash = b.in.Records[n-1].Hash
	}
	if rep == nil {
		v.Class, v.Headline = clsWarn, "Not verified"
		return
	}
	switch {
	case !rep.Intact():
		v.Class = clsErr
		v.Headline = fmt.Sprintf("Problems found: %d. Parts of this recording were changed, removed or cannot be read.", len(rep.Problems))
	case !rep.Sealed:
		v.Class = clsWarn
		v.Headline = "Intact so far, but the recording has no closing record (it ended unexpectedly or is still running)."
	case rep.EndReason == adr.EndEndedUnexpectedly:
		v.Class = clsWarn
		v.Headline = "Intact, but the recording ended unexpectedly: Pansophical was stopped or crashed, and the recording was closed later."
	case len(rep.Warnings) > 0 || len(rep.Gaps) > 0:
		v.Class = clsWarn
		v.Headline = "Intact, with warnings."
	default:
		v.Class = clsOK
		v.Headline = "Intact: nothing was changed, removed or reordered."
	}
	v.Lines = append(v.Lines,
		fmt.Sprintf("%d records in %d part(s), sequence %d to %d", rep.Records, rep.Parts, rep.FirstSeq, rep.LastSeq),
	)
	if len(rep.Signers) > 0 {
		v.Lines = append(v.Lines, "Signed by "+strings.Join(rep.Signers, ", "))
	}
	switch rep.EndReason {
	case "":
	case adr.EndEndedUnexpectedly:
		v.Lines = append(v.Lines, "Ended unexpectedly; closed when Pansophical next started, or with pansophical seal")
	default:
		v.Lines = append(v.Lines, "Ended: "+rep.EndReason)
	}
	for _, f := range rep.Problems {
		v.Problems = append(v.Problems, visible(f.String()))
		if f.Seq != nil {
			b.bad[*f.Seq] = true
		}
	}
	for _, f := range rep.Warnings {
		v.Warnings = append(v.Warnings, visible(f.String()))
	}
	for _, g := range rep.Gaps {
		v.Gaps = append(v.Gaps, visible(fmt.Sprintf("%s to %s: %d dropped (%s)", g.Start, g.End, g.Dropped, g.Reason)))
	}
}

// body decodes a record body into a map; a body that is not an object
// becomes {"body": value}.
func body(r adr.Record) map[string]any {
	if len(r.Body) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err == nil {
		return m
	}
	var v any
	if err := json.Unmarshal(r.Body, &v); err == nil {
		return map[string]any{"body": v}
	}
	return nil
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func num(m map[string]any, k string) (int64, bool) {
	f, ok := m[k].(float64)
	return int64(f), ok
}

func (b *builder) header() {
	recs := b.in.Records
	h := &b.p.Header
	if len(recs) == 0 {
		*h = append(*h, kv{"Records", "none"})
		return
	}
	start, _ := time.Parse(time.RFC3339Nano, recs[0].TS)
	end, _ := time.Parse(time.RFC3339Nano, recs[len(recs)-1].TS)
	*h = append(*h, kv{"Started", recs[0].TS}, kv{"Ended", recs[len(recs)-1].TS})
	if !start.IsZero() && !end.IsZero() {
		*h = append(*h, kv{"Duration", end.Sub(start).Round(time.Millisecond).String()})
	}
	for _, r := range recs {
		m := body(r)
		switch r.Type {
		case "pansophical.process_start":
			cmd := m["command"]
			if b.opts.Mode != Full {
				cmd = programOnly(cmd)
			}
			*h = append(*h, kv{"Command", visible(display(cmd))})
			if enc := str(m, "encryption"); enc != "" {
				*h = append(*h, kv{"Encryption", visible(enc)})
			}
		case "pansophical.process_exit":
			if c, ok := num(m, "exit_code"); ok {
				*h = append(*h, kv{"Exit code", strconv.FormatInt(c, 10)})
			}
		}
	}
	if k := b.in.Meta.RecordingKeyID; k != "" {
		*h = append(*h, kv{"Recording key", visible(k)})
	}
	if v := b.in.Verify; v != nil && len(v.Signers) > 0 {
		*h = append(*h, kv{"Signing key", visible(strings.Join(v.Signers, ", "))})
	}
}

// display formats a decoded JSON value for one line of text.
func display(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case []any:
		parts := make([]string, len(t))
		allStr := true
		for i, e := range t {
			s, ok := e.(string)
			if !ok {
				allStr = false
				break
			}
			parts[i] = s
		}
		if allStr {
			return strings.Join(parts, ", ")
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(out)
}

// rawBytes is the value a redacted fingerprint is computed over: a string's
// text, anything else as compact JSON.
func rawBytes(v any) []byte {
	if s, ok := v.(string); ok {
		return []byte(s)
	}
	out, _ := json.Marshal(v)
	return out
}

// fields returns the body fields the mode allows, in a stable order: the
// spec's kept fields first, then the rest by name.
func (b *builder) fields(spec typeSpec, m map[string]any) []kv {
	keep := map[string]bool{}
	for _, k := range spec.keep {
		keep[k] = true
	}
	hash := map[string]bool{}
	for _, k := range spec.hashes {
		hash[k] = true
	}
	var order []string
	for _, k := range spec.keep {
		if _, ok := m[k]; ok {
			order = append(order, k)
		}
	}
	rest := slices.Sorted(maps.Keys(m))
	for _, k := range rest {
		if !keep[k] {
			order = append(order, k)
		}
	}
	var out []kv
	for _, k := range order {
		v := m[k]
		switch {
		case b.opts.Mode == Full:
		case keep[k] && b.opts.Mode == Summary && hash[k]:
			continue
		case keep[k]:
			if f, ok := reshape[k]; ok {
				v = f(v)
			}
		case b.opts.Mode == Redacted:
			out = append(out, kv{k, fingerprint(rawBytes(v))})
			continue
		default:
			continue
		}
		if k == "keys" {
			v = keyList(v)
		}
		out = append(out, kv{k, visible(display(v))})
	}
	return out
}

// keyList shows declared signing keys by ID and algorithm only.
func keyList(v any) any {
	ks, _ := v.([]any)
	var out []string
	for _, k := range ks {
		m, _ := k.(map[string]any)
		out = append(out, fmt.Sprintf("%s (%s)", str(m, "kid"), str(m, "alg")))
	}
	return strings.Join(out, ", ")
}

// recordFields are the record's own fields other than the body.
func (b *builder) recordFields(r adr.Record) []kv {
	var out []kv
	mode := b.opts.Mode
	if r.Actor != nil {
		out = append(out, kv{"actor", visible(r.Actor.Type + ": " + r.Actor.ID + verified(r.Actor.Verified))})
	}
	if r.OnBehalfOf != nil {
		switch mode {
		case Full:
			out = append(out, kv{"on behalf of", visible(r.OnBehalfOf.ID + verified(r.OnBehalfOf.Verified))})
		case Redacted:
			out = append(out, kv{"on behalf of", fingerprint([]byte(r.OnBehalfOf.ID))})
		}
	}
	if a := r.Action; a != nil {
		out = append(out, kv{"action", visible(strings.TrimSpace(a.Kind + " " + a.Name))})
		if a.Target != "" {
			t := a.Target
			if mode != Full && strings.Contains(t, "://") {
				t = hostOnly(t)
			}
			out = append(out, kv{"target", visible(t)})
		}
		if a.ArgsRawHash != "" && mode != Summary {
			out = append(out, kv{"arguments hash", a.ArgsRawHash})
		}
	}
	for _, c := range r.Context {
		s := c.SourceType + " " + c.SourceID
		if c.Trust != "" {
			s += " (" + c.Trust + ")"
		}
		if c.ContentHash != "" && mode != Summary {
			s += " " + c.ContentHash
		}
		out = append(out, kv{"context", visible(s)})
	}
	for _, l := range r.PII {
		out = append(out, kv{"personal data", visible(fmt.Sprintf("%s × %d", l.Type, l.Count))})
	}
	if c := r.Correlation; c != nil {
		if c.TraceID != "" {
			out = append(out, kv{"trace", visible(c.TraceID + " / " + c.SpanID)})
		}
	}
	return out
}

func verified(v bool) string {
	if v {
		return " (verified)"
	}
	return " (reported, not verified)"
}

// bodies returns the record's payloads as the mode allows.
func (b *builder) bodies(r adr.Record) []bodyView {
	var out []bodyView
	for _, bl := range r.Blobs {
		label := nonEmpty(bl.Role, "payload")
		switch b.opts.Mode {
		case Summary:
			out = append(out, bodyView{Label: label, Note: fmt.Sprintf("%d bytes, content not included in the summary", bl.Size)})
			continue
		case Redacted:
			out = append(out, bodyView{Label: label, Note: fmt.Sprintf("masked (%s, %d bytes)", bl.Hash, bl.Size)})
			continue
		}
		if b.in.Blob == nil {
			out = append(out, bodyView{Label: label, Note: "not available"})
			continue
		}
		if b.total >= b.opts.MaxTotal {
			out = append(out, bodyView{Label: label, Note: fmt.Sprintf("left out: the page reached its size limit (%d bytes, %s)", bl.Size, bl.Hash)})
			continue
		}
		data, err := b.in.Blob(bl.Hash)
		if err != nil {
			out = append(out, bodyView{Label: label, Note: visible("not available: " + err.Error())})
			continue
		}
		text, cut := prettyBody(data, b.opts.MaxBody)
		b.total += int64(len(text))
		bv := bodyView{Label: label + " (" + nonEmpty(bl.MediaType, "unknown type") + ")", Text: visible(text)}
		if cut {
			bv.Note = fmt.Sprintf("Showing the first %d of %d bytes.", b.opts.MaxBody, len(data))
		}
		out = append(out, bv)
	}
	return out
}

func (b *builder) rows() {
	recs := b.in.Records
	var start time.Time
	if len(recs) > 0 {
		start, _ = time.Parse(time.RFC3339Nano, recs[0].TS)
	}
	idSeq := map[string]int64{}
	reqByCall := map[string]int{} // tool_call_id -> row index of the request
	resByCall := map[string]int{} // tool_call_id -> row index of the result
	spanTraces := map[string]bool{}
	for _, r := range recs {
		idSeq[r.ID] = r.Seq
		if strings.HasPrefix(r.Type, "pansophical.span_") && r.Correlation != nil && r.Correlation.TraceID != "" {
			spanTraces[r.Correlation.TraceID] = true
			b.p.HasSpans = true
		} else if strings.HasPrefix(r.Type, "pansophical.span_") {
			b.p.HasSpans = true
		}
	}
	kinds := map[string]bool{}
	for _, r := range recs {
		spec := specFor(r.Type)
		m := body(r)
		ts, _ := time.Parse(time.RFC3339Nano, r.TS)
		rw := row{
			Anchor:  "r" + strconv.FormatInt(r.Seq, 10),
			Time:    r.TS,
			Kind:    spec.kind,
			Label:   visible(spec.label),
			Source:  spec.source,
			Hash:    r.Hash,
			KID:     r.KID,
			Problem: b.bad[r.Seq],
		}
		if !start.IsZero() && !ts.IsZero() {
			rw.Offset = fmt.Sprintf("+%.3fs", ts.Sub(start).Seconds())
		}
		rw.Title, rw.Class, rw.Status = b.describe(r, m)
		if ms, ok := num(m, "latency_ms"); ok {
			rw.Latency = strconv.FormatInt(ms, 10) + " ms"
		} else if ms, ok := num(m, "duration_ms"); ok && spec.kind == kindSpan {
			rw.Latency = strconv.FormatInt(ms, 10) + " ms"
		}
		if r.Type == "pansophical.model_call" && b.p.HasSpans {
			if tid := traceID(str(m, "traceparent")); tid == "" || !spanTraces[tid] {
				rw.Links = append(rw.Links, link{Label: "not reported by the app's traces"})
				b.p.HasUnreported = true
			}
		}
		if id := str(m, "model_call_id"); id != "" {
			if s, ok := idSeq[id]; ok {
				label := "asked for by model call"
				if r.Type == "pansophical.tool_result" {
					label = "sent back in model call"
				}
				rw.Links = append(rw.Links, link{Label: label, Anchor: "r" + strconv.FormatInt(s, 10)})
			}
		}
		if rw.Problem {
			rw.Class, rw.Status = clsErr, "verification problem"
		}
		rw.Fields = append(b.recordFields(r), b.fields(spec, m)...)
		rw.Bodies = b.bodies(r)
		idx := len(b.p.Rows)
		switch call := str(m, "tool_call_id"); {
		case call == "":
		case r.Type == "pansophical.tool_requested":
			reqByCall[call] = idx
		case r.Type == "pansophical.tool_result":
			resByCall[call] = idx
		}
		kinds[spec.kind] = true
		b.p.Rows = append(b.p.Rows, rw)
	}
	for call, i := range reqByCall {
		if j, ok := resByCall[call]; ok {
			b.p.Rows[i].Links = append(b.p.Rows[i].Links, link{Label: "result", Anchor: b.p.Rows[j].Anchor})
			b.p.Rows[j].Links = append([]link{{Label: "requested", Anchor: b.p.Rows[i].Anchor}}, b.p.Rows[j].Links...)
		}
	}
	for _, k := range []string{kindModel, kindTool, kindMCP, kindSpan, kindProcess, kindGap, kindChain, kindOther} {
		if kinds[k] {
			b.p.Kinds = append(b.p.Kinds, k)
		}
	}
}

// traceID returns the trace ID of a W3C traceparent header.
func traceID(tp string) string {
	parts := strings.Split(tp, "-")
	if len(parts) != 4 {
		return ""
	}
	return parts[1]
}

// describe returns a one-line title and a status for a row. Titles use
// only fields that every mode may show.
func (b *builder) describe(r adr.Record, m map[string]any) (title, class, status string) {
	class, status = clsInfo, ""
	name := ""
	if r.Action != nil {
		name = r.Action.Name
	}
	switch r.Type {
	case "pansophical.model_call":
		counts := "tokens not reported"
		if tokenWord(m, "input_tokens") != notReported || tokenWord(m, "output_tokens") != notReported {
			counts = tokenWord(m, "input_tokens") + " in / " + tokenWord(m, "output_tokens") + " out tokens"
		}
		title = fmt.Sprintf("%s %s · %s", str(m, "provider"), nonEmpty(str(m, "model"), "unknown model"), counts)
		if tc, _ := m["tool_calls"].([]any); len(tc) > 0 {
			title += fmt.Sprintf(" · asked for %d tool(s)", len(tc))
		}
		code, _ := num(m, "status")
		class, status = httpStatus(code, str(m, "error") != "")
	case "pansophical.tool_requested", "pansophical.tool_result":
		title = nonEmpty(str(m, "tool_name"), name)
		class, status = clsOK, ""
	case "pansophical.mcp_tool_call":
		title = nonEmpty(str(m, "tool_name"), name)
		class, status = mcpStatus(m)
	case "pansophical.mcp_tool_list":
		n, _ := num(m, "count")
		title = fmt.Sprintf("%d tool(s)", n)
		class, status = mcpStatus(m)
		if ch, _ := m["changed"].(bool); ch {
			class, status = clsWarn, "tool list changed"
		}
	case "pansophical.mcp_initialize":
		title = strings.TrimSpace(str(m, "server_name") + " " + str(m, "server_version"))
		class, status = mcpStatus(m)
	case "pansophical.mcp_request", "pansophical.mcp_notification":
		title = str(m, "method")
		class, status = mcpStatus(m)
	case "pansophical.process_start":
		title = display(programOnly(m["command"]))
	case "pansophical.process_exit":
		c, _ := num(m, "exit_code")
		title = fmt.Sprintf("exit code %d", c)
		class = clsOK
		if c != 0 {
			class = clsWarn
		}
	case "pansophical.refused":
		title = strings.TrimSpace(str(m, "method") + " " + nonEmpty(str(m, "path"), str(m, "host")))
		class, status = clsErr, "refused"
	case "pansophical.recovered":
		n, _ := num(m, "last_seq")
		title = fmt.Sprintf("closed after a crash; the last complete record was %d", n)
		if t, _ := num(m, "torn_bytes"); t > 0 {
			title += fmt.Sprintf(", followed by %d bytes of an unfinished record", t)
		}
		class, status = clsWarn, "ended unexpectedly"
	case "adr.gap":
		d, _ := num(m, "dropped")
		title = fmt.Sprintf("%d event(s) not recorded: %s", d, str(m, "reason"))
		class, status = clsErr, "gap"
	default:
		if strings.HasPrefix(r.Type, "pansophical.span_") {
			title = nonEmpty(str(m, "span_name"), name)
			if str(m, "status") == "error" {
				class, status = clsErr, "error"
			}
		} else {
			title = name
		}
	}
	return visible(oneLine(title, 160)), class, status
}

func httpStatus(code int64, failed bool) (string, string) {
	switch {
	case code >= 200 && code < 300 && !failed:
		return clsOK, strconv.FormatInt(code, 10)
	case code == 0:
		return clsErr, "no response"
	case code >= 400:
		return clsErr, strconv.FormatInt(code, 10)
	}
	return clsWarn, strconv.FormatInt(code, 10)
}

func mcpStatus(m map[string]any) (string, string) {
	if e, _ := m["is_error"].(bool); e {
		return clsErr, "tool error"
	}
	if c, ok := num(m, "error_code"); ok {
		return clsErr, "error " + strconv.FormatInt(c, 10)
	}
	if o := str(m, "outcome"); o != "" {
		return clsWarn, o
	}
	return clsOK, ""
}

func (b *builder) summary() {
	type mkey struct{ src, prov, model string }
	models := map[mkey]*modelRow{}
	type tkey struct{ src, name string }
	tools := map[tkey]int64{}
	offered := map[string]bool{}
	idents := map[string]bool{}
	var nModel, nSpan, nTool, nMCP, nGap, nErr int64
	servers := map[string]*server{}
	serverFor := func(r adr.Record) *server {
		key := "mcp"
		if r.Action != nil && r.Action.Target != "" {
			key = r.Action.Target
		}
		s := servers[key]
		if s == nil {
			s = &server{Name: strings.TrimPrefix(key, "mcp:")}
			servers[key] = s
		}
		return s
	}
	for i, r := range b.in.Records {
		m := body(r)
		if b.p.Rows[i].Class == clsErr {
			nErr++
		}
		switch {
		case r.Type == "pansophical.model_call" || r.Type == "pansophical.span_model_call":
			k := mkey{srcProxy, str(m, "provider"), str(m, "model")}
			if r.Type == "pansophical.span_model_call" {
				nSpan++
				k = mkey{srcTrace, str(m, "provider"), nonEmpty(str(m, "request_model"), str(m, "response_model"))}
			} else {
				nModel++
			}
			mr := models[k]
			if mr == nil {
				mr = &modelRow{Source: k.src, Provider: visible(k.prov), Model: visible(nonEmpty(k.model, "unknown"))}
				models[k] = mr
			}
			mr.Calls++
			mr.In.add(m, "input_tokens")
			mr.Out.add(m, "output_tokens")
			mr.Cached.add(m, "cached_input_tokens")
			mr.Write.add(m, "cache_write_tokens")
			mr.Reason.add(m, "reasoning_tokens")
			if b.p.Rows[i].Class == clsErr {
				mr.Errors++
			}
			if ts, _ := m["tools"].([]any); len(ts) > 0 {
				for _, t := range ts {
					if s, ok := t.(string); ok {
						offered[s] = true
					}
				}
			}
			for _, id := range identities(m) {
				idents[id] = true
			}
		case r.Type == "pansophical.tool_requested":
			nTool++
			tools[tkey{srcProxy, str(m, "tool_name")}]++
		case r.Type == "pansophical.mcp_tool_call":
			nMCP++
			tools[tkey{srcMCP, str(m, "tool_name")}]++
		case r.Type == "pansophical.span_tool_call":
			nSpan++
			tools[tkey{srcTrace, str(m, "tool_name")}]++
		case strings.HasPrefix(r.Type, "pansophical.span_"):
			nSpan++
		case r.Type == "adr.gap":
			nGap++
		}
		switch r.Type {
		case "pansophical.mcp_initialize":
			s := serverFor(r)
			s.Name = nonEmpty(str(m, "server_name"), s.Name)
			s.Version = str(m, "server_version")
			s.Protocol = str(m, "protocol_version")
		case "pansophical.mcp_tool_list":
			s := serverFor(r)
			if ch, _ := m["changed"].(bool); ch {
				s.Changed = true
			}
			hashes, _ := m["tool_hashes"].(map[string]any)
			s.Tools = s.Tools[:0]
			for _, n := range slices.Sorted(maps.Keys(hashes)) {
				h, _ := hashes[n].(string)
				s.Tools = append(s.Tools, kv{visible(n), h})
			}
		}
	}
	p := b.p
	p.Counts = []kv{
		{"Model calls (seen on the wire)", strconv.FormatInt(nModel, 10)},
		{"Tool calls asked for by the model", strconv.FormatInt(nTool, 10)},
		{"MCP tool calls", strconv.FormatInt(nMCP, 10)},
		{"Steps reported by the app's traces", strconv.FormatInt(nSpan, 10)},
		{"Errors and problems", strconv.FormatInt(nErr, 10)},
		{"Gaps in the recording", strconv.FormatInt(nGap, 10)},
	}
	for _, k := range slices.SortedFunc(maps.Keys(models), func(a, c mkey) int {
		return strings.Compare(a.src+"\x00"+a.prov+"\x00"+a.model, c.src+"\x00"+c.prov+"\x00"+c.model)
	}) {
		mr := *models[k]
		p.Models = append(p.Models, mr)
		if mr.Cached.Reported+mr.Write.Reported+mr.Reason.Reported > 0 {
			p.TokenDetails = true
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(tools), func(a, c tkey) int {
		return strings.Compare(a.src+"\x00"+a.name, c.src+"\x00"+c.name)
	}) {
		p.Tools = append(p.Tools, toolRow{Source: k.src, Name: visible(nonEmpty(k.name, "unknown")), Calls: tools[k]})
	}
	for _, t := range slices.Sorted(maps.Keys(offered)) {
		p.Offered = append(p.Offered, visible(t))
	}
	if b.opts.Mode == Full {
		for _, id := range slices.Sorted(maps.Keys(idents)) {
			p.Identities = append(p.Identities, visible(id))
		}
	} else if len(idents) > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("The app reported who %d call(s) were for; those identities are hidden in this copy.", len(idents)))
	}
	for _, k := range slices.Sorted(maps.Keys(servers)) {
		s := servers[k]
		s.Name, s.Version, s.Protocol = visible(s.Name), visible(s.Version), visible(s.Protocol)
		p.Servers = append(p.Servers, *s)
	}
}

func identities(m map[string]any) []string {
	ids, _ := m["reported_identity"].([]any)
	var out []string
	for _, x := range ids {
		e, _ := x.(map[string]any)
		if id := str(e, "id"); id != "" {
			out = append(out, str(e, "source")+": "+id)
		}
	}
	return out
}
