// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/nocfort-hq/pansophical/internal/scrub"
	"github.com/nocfort-hq/pansophical/nocfort-adr/adr"
)

// Record types written for GenAI spans.
const (
	TypeModelCall = "pansophical.span_model_call"
	TypeToolCall  = "pansophical.span_tool_call"
	TypeAgent     = "pansophical.span_agent"
	TypeRetrieval = "pansophical.span_retrieval"
)

const (
	maxAttrs      = 64
	maxValueBytes = 1024
	maxDepth      = 16
	maxContext    = 50
)

// SpanRecord is one GenAI span ready to be written.
type SpanRecord struct {
	Type        string
	Action      *adr.Action
	Context     []adr.ContextItem
	Correlation *adr.Correlation
	Body        map[string]any
	// Raw is the whole span with its resource and scope, scrubbed, as OTLP JSON.
	Raw []byte
}

// Map returns the GenAI spans of a batch as records, and how many spans
// were skipped because they are not GenAI work.
func Map(b *Batch) (out []SpanRecord, skipped int) {
	for _, rs := range b.Request.GetResourceSpans() {
		res := flatten(rs.GetResource().GetAttributes())
		service := res["service.name"]
		for _, ss := range rs.GetScopeSpans() {
			scope := ss.GetScope()
			for _, sp := range ss.GetSpans() {
				rec, ok := mapSpan(sp, service, scope, nonEmpty(ss.GetSchemaUrl(), rs.GetSchemaUrl()))
				if !ok {
					skipped++
					continue
				}
				rec.Raw = rawSpan(rs, ss, sp)
				out = append(out, rec)
			}
		}
	}
	return out, skipped
}

func mapSpan(sp *tracepb.Span, service string, scope *commonpb.InstrumentationScope, schemaURL string) (SpanRecord, bool) {
	a := flatten(sp.GetAttributes())
	typ := classify(a)
	if typ == "" {
		return SpanRecord{}, false
	}
	body := map[string]any{
		"source":    "otlp",
		"reported":  true,
		"span_name": clean(sp.GetName(), 256),
		"span_kind": strings.ToLower(strings.TrimPrefix(sp.GetKind().String(), "SPAN_KIND_")),
		"status":    strings.ToLower(strings.TrimPrefix(sp.GetStatus().GetCode().String(), "STATUS_CODE_")),
	}
	if m := sp.GetStatus().GetMessage(); m != "" {
		body["status_message"] = clean(m, maxValueBytes)
	}
	if start := sp.GetStartTimeUnixNano(); start > 0 && start < 1<<62 {
		body["start"] = time.Unix(0, int64(start)).UTC().Format(time.RFC3339Nano)
		if end := sp.GetEndTimeUnixNano(); end >= start && end < 1<<62 {
			body["duration_ms"] = int64((end - start) / uint64(time.Millisecond))
		}
	}
	if service != "" {
		body["service_name"] = clean(service, 256)
	}
	if scope.GetName() != "" {
		body["scope"] = clean(scope.GetName()+" "+scope.GetVersion(), 256)
	}
	// The schema URL names the version of the semantic conventions the
	// sender says it follows (decision note 0020).
	setStr(body, "schema_url", schemaURL)
	if e := first(a, "error.type"); e != "" {
		body["error"] = clean(e, maxValueBytes)
	}
	rec := SpanRecord{Type: typ, Body: body, Correlation: correlation(sp)}

	switch typ {
	case TypeModelCall:
		model := first(a, "gen_ai.request.model", "llm.model_name", "llm.request.model", "gen_ai.response.model")
		rec.Action = &adr.Action{Kind: "model_call", Name: clean(model, 256)}
		setStr(body, "provider", first(a, "gen_ai.provider.name", "gen_ai.system", "llm.provider", "llm.system"))
		setStr(body, "operation", first(a, "gen_ai.operation.name", "llm.request.type"))
		setStr(body, "request_model", first(a, "gen_ai.request.model", "llm.model_name", "llm.request.model"))
		setStr(body, "response_model", first(a, "gen_ai.response.model"))
		setInt(body, "input_tokens", first(a, "gen_ai.usage.input_tokens", "gen_ai.usage.prompt_tokens", "llm.token_count.prompt", "llm.usage.prompt_tokens"))
		setInt(body, "output_tokens", first(a, "gen_ai.usage.output_tokens", "gen_ai.usage.completion_tokens", "llm.token_count.completion", "llm.usage.completion_tokens"))
		// Cached, cache-write and reasoning tokens stay apart from the input and
		// output counts: senders disagree on whether those include them.
		setInt(body, "cached_input_tokens", first(a, "gen_ai.usage.cache_read.input_tokens", "llm.token_count.prompt_details.cache_read"))
		setInt(body, "cache_write_tokens", first(a, "gen_ai.usage.cache_creation.input_tokens", "llm.token_count.prompt_details.cache_write"))
		setInt(body, "reasoning_tokens", first(a, "gen_ai.usage.reasoning.output_tokens", "llm.token_count.completion_details.reasoning"))
		setStr(body, "finish_reasons", first(a, "gen_ai.response.finish_reasons", "llm.response.finish_reason"))
		setStr(body, "response_id", first(a, "gen_ai.response.id"))
	case TypeToolCall:
		name := first(a, "gen_ai.tool.name", "tool.name", "traceloop.entity.name")
		rec.Action = &adr.Action{Kind: "tool_call", Name: nonEmpty(clean(name, 256), "unknown")}
		if args := first(a, "gen_ai.tool.call.arguments", "tool.parameters", "input.value", "traceloop.entity.input"); args != "" {
			rec.Action.ArgsRawHash = hashOf(args)
		}
		setStr(body, "tool_name", name)
		setStr(body, "tool_call_id", first(a, "gen_ai.tool.call.id", "tool_call.id"))
		setStr(body, "tool_type", first(a, "gen_ai.tool.type"))
	case TypeAgent:
		name := first(a, "gen_ai.agent.name", "agent.name", "traceloop.entity.name")
		rec.Action = &adr.Action{Kind: "other", Name: nonEmpty(clean(name, 256), "agent")}
		setStr(body, "agent_name", name)
		setStr(body, "agent_id", first(a, "gen_ai.agent.id"))
		setStr(body, "operation", first(a, "gen_ai.operation.name"))
	case TypeRetrieval:
		source := first(a, "gen_ai.data_source.id", "db.collection.name", "db.system.name", "db.system")
		rec.Action = &adr.Action{Kind: "retrieval", Name: nonEmpty(clean(source, 256), "retrieval")}
		setStr(body, "data_source", source)
		rec.Context = retrievalContext(a, nonEmpty(clean(source, 256), "unknown"))
	}
	body["attributes"] = summary(a)
	return rec, true
}

func classify(a map[string]string) string {
	switch a["gen_ai.operation.name"] {
	case "chat", "text_completion", "generate_content", "embeddings":
		return TypeModelCall
	case "execute_tool":
		return TypeToolCall
	case "invoke_agent", "create_agent":
		return TypeAgent
	case "retrieval":
		return TypeRetrieval
	}
	switch strings.ToUpper(a["openinference.span.kind"]) {
	case "LLM", "EMBEDDING":
		return TypeModelCall
	case "TOOL":
		return TypeToolCall
	case "AGENT":
		return TypeAgent
	case "RETRIEVER":
		return TypeRetrieval
	}
	switch a["traceloop.span.kind"] {
	case "tool":
		return TypeToolCall
	case "agent":
		return TypeAgent
	}
	switch {
	case a["llm.request.type"] != "":
		return TypeModelCall
	case a["gen_ai.tool.name"] != "":
		return TypeToolCall
	case vectorStores[strings.ToLower(first(a, "db.system.name", "db.system"))]:
		return TypeRetrieval
	}
	return ""
}

var vectorStores = map[string]bool{
	"chroma": true, "chromadb": true, "pinecone": true, "qdrant": true, "weaviate": true,
	"milvus": true, "pgvector": true, "lancedb": true, "elasticsearch": true, "opensearch": true,
}

// retrievalContext reads OpenInference retrieval.documents.N.document.*.
func retrievalContext(a map[string]string, source string) []adr.ContextItem {
	var items []adr.ContextItem
	for i := range maxContext {
		p := "retrieval.documents." + strconv.Itoa(i) + ".document."
		id, content := a[p+"id"], a[p+"content"]
		if id == "" && content == "" {
			break
		}
		it := adr.ContextItem{SourceType: "document", SourceID: source, Trust: "unknown"}
		if id != "" {
			it.ItemID = clean(id, 256)
		}
		if content != "" {
			it.ContentHash = hashOf(content)
		}
		items = append(items, it)
	}
	return items
}

// contentKey reports attributes that carry prompt or completion text. They
// stay in the blob only (decision 0004).
func contentKey(k string) bool {
	for _, p := range []string{
		"gen_ai.prompt", "gen_ai.completion", "gen_ai.input.messages", "gen_ai.output.messages",
		"gen_ai.system_instructions", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result",
		"input.value", "output.value", "llm.input_messages", "llm.output_messages", "llm.prompts",
		"traceloop.entity.input", "traceloop.entity.output", "retrieval.documents", "tool.parameters",
	} {
		if k == p || strings.HasPrefix(k, p+".") {
			return true
		}
	}
	return false
}

// headerKey reports HTTP header attributes that carry credentials.
func headerKey(k string) bool {
	for _, p := range []string{"http.request.header.", "http.response.header."} {
		if name, ok := strings.CutPrefix(k, p); ok {
			return scrub.IsSensitiveHeader(name)
		}
	}
	return false
}

// summary is the attribute map kept in the record body: no content, no
// credentials, at most 64 entries of 1 KiB.
func summary(a map[string]string) map[string]string {
	keys := make([]string, 0, len(a))
	for k := range a {
		if !contentKey(k) && !headerKey(k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	out := map[string]string{}
	for _, k := range keys {
		if len(out) == maxAttrs {
			break
		}
		out[clean(k, 128)] = clean(a[k], maxValueBytes)
	}
	return out
}

// flatten turns attributes into dotted keys and string values. Arrays become
// comma-separated lists; nested maps become dotted keys.
func flatten(kvs []*commonpb.KeyValue) map[string]string {
	out := map[string]string{}
	for _, kv := range kvs {
		flattenValue(out, kv.GetKey(), kv.GetValue(), 0)
	}
	return out
}

func flattenValue(out map[string]string, key string, v *commonpb.AnyValue, depth int) {
	if depth > maxDepth || len(out) > 4096 {
		return
	}
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		out[key] = x.StringValue
	case *commonpb.AnyValue_BoolValue:
		out[key] = strconv.FormatBool(x.BoolValue)
	case *commonpb.AnyValue_IntValue:
		out[key] = strconv.FormatInt(x.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		out[key] = strconv.FormatFloat(x.DoubleValue, 'g', -1, 64)
	case *commonpb.AnyValue_BytesValue:
		out[key] = base64.StdEncoding.EncodeToString(x.BytesValue)
	case *commonpb.AnyValue_ArrayValue:
		vals := x.ArrayValue.GetValues()
		parts := make([]string, 0, len(vals))
		for i, e := range vals {
			if _, nested := e.GetValue().(*commonpb.AnyValue_KvlistValue); nested {
				flattenValue(out, key+"."+strconv.Itoa(i), e, depth+1)
				continue
			}
			sub := map[string]string{}
			flattenValue(sub, "v", e, depth+1)
			parts = append(parts, sub["v"])
		}
		if len(parts) > 0 {
			out[key] = strings.Join(parts, ",")
		}
	case *commonpb.AnyValue_KvlistValue:
		for _, kv := range x.KvlistValue.GetValues() {
			flattenValue(out, key+"."+kv.GetKey(), kv.GetValue(), depth+1)
		}
	}
}

// rawSpan is the span with its resource and scope as OTLP JSON, without
// credential header attributes, scrubbed.
func rawSpan(rs *tracepb.ResourceSpans, ss *tracepb.ScopeSpans, sp *tracepb.Span) []byte {
	c := proto.Clone(sp).(*tracepb.Span) //nolint:forcetypeassert // Clone returns the same type
	c.Attributes = slices.DeleteFunc(c.Attributes, func(kv *commonpb.KeyValue) bool { return headerKey(kv.GetKey()) })
	one := &tracepb.ResourceSpans{
		Resource:  rs.GetResource(),
		SchemaUrl: rs.GetSchemaUrl(),
		ScopeSpans: []*tracepb.ScopeSpans{{
			Scope: ss.GetScope(), SchemaUrl: ss.GetSchemaUrl(), Spans: []*tracepb.Span{c},
		}},
	}
	b, err := protojson.Marshal(one)
	if err != nil {
		return nil
	}
	return scrub.Content(b)
}

func correlation(sp *tracepb.Span) *adr.Correlation {
	c := &adr.Correlation{}
	if id := sp.GetTraceId(); len(id) == 16 {
		c.TraceID = hex.EncodeToString(id)
	}
	if id := sp.GetSpanId(); len(id) == 8 {
		c.SpanID = hex.EncodeToString(id)
	}
	if id := sp.GetParentSpanId(); len(id) == 8 {
		c.ParentID = hex.EncodeToString(id)
	}
	if *c == (adr.Correlation{}) {
		return nil
	}
	return c
}

func first(a map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := a[k]; v != "" {
			return v
		}
	}
	return ""
}

func setStr(body map[string]any, k, v string) {
	if v != "" {
		body[k] = clean(v, maxValueBytes)
	}
}

func setInt(body map[string]any, k, v string) {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 && n < 1<<53 {
		body[k] = n
	}
}

// clean scrubs secrets and any switched-on PII rules, makes s valid UTF-8 and
// cuts it to n bytes.
func clean(s string, n int) string {
	s = strings.ToValidUTF8(scrub.ContentString(s), "�")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// knownGenAI is every gen_ai.* attribute name the OpenTelemetry GenAI
// semantic conventions define as of the version Pansophical was written
// against, including names that version marks deprecated. Spans can carry
// other names (newer conventions, or a vendor's own); those are still kept in
// the record's attribute summary, and pansophical doctor lists them.
var knownGenAI = map[string]bool{
	"gen_ai.agent.description": true, "gen_ai.agent.id": true, "gen_ai.agent.name": true,
	"gen_ai.completion": true, "gen_ai.prompt": true, "gen_ai.system": true,
	"gen_ai.conversation.id": true, "gen_ai.data_source.id": true,
	"gen_ai.embeddings.dimension.count": true,
	"gen_ai.evaluation.explanation":     true, "gen_ai.evaluation.name": true,
	"gen_ai.evaluation.score.label": true, "gen_ai.evaluation.score.value": true,
	"gen_ai.input.messages": true, "gen_ai.output.messages": true, "gen_ai.output.type": true,
	"gen_ai.operation.name": true, "gen_ai.provider.name": true,
	"gen_ai.request.choice.count": true, "gen_ai.request.encoding_formats": true,
	"gen_ai.request.frequency_penalty": true, "gen_ai.request.max_tokens": true,
	"gen_ai.request.model": true, "gen_ai.request.presence_penalty": true,
	"gen_ai.request.seed": true, "gen_ai.request.stop_sequences": true,
	"gen_ai.request.temperature": true, "gen_ai.request.top_k": true, "gen_ai.request.top_p": true,
	"gen_ai.response.finish_reasons": true, "gen_ai.response.id": true, "gen_ai.response.model": true,
	"gen_ai.system_instructions": true, "gen_ai.token.type": true,
	"gen_ai.tool.call.arguments": true, "gen_ai.tool.call.id": true, "gen_ai.tool.call.result": true,
	"gen_ai.tool.definitions": true, "gen_ai.tool.description": true, "gen_ai.tool.name": true, "gen_ai.tool.type": true,
	"gen_ai.usage.input_tokens": true, "gen_ai.usage.output_tokens": true,
	"gen_ai.usage.cache_read.input_tokens": true, "gen_ai.usage.cache_creation.input_tokens": true,
	"gen_ai.usage.reasoning.output_tokens": true,
	"gen_ai.usage.prompt_tokens":           true, "gen_ai.usage.completion_tokens": true,
}

// Conventions is what a batch says about the semantic conventions it follows.
type Conventions struct {
	// SchemaURLs are the distinct schema URLs of the resources and scopes that sent GenAI spans.
	SchemaURLs []string
	// UnknownGenAI are gen_ai.* attribute names that Pansophical does not
	// know, sorted and without duplicates.
	UnknownGenAI []string
}

// ReadConventions looks at the GenAI spans of a batch: the schema URLs they
// came with and the gen_ai.* attributes Pansophical does not know.
func ReadConventions(b *Batch) Conventions {
	urls, unknown := map[string]bool{}, map[string]bool{}
	for _, rs := range b.Request.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				a := flatten(sp.GetAttributes())
				if classify(a) == "" {
					continue
				}
				if u := nonEmpty(ss.GetSchemaUrl(), rs.GetSchemaUrl()); u != "" {
					urls[clean(u, 256)] = true
				}
				for k := range a {
					if strings.HasPrefix(k, "gen_ai.") && !knownGenAI[k] && !strings.HasPrefix(k, "gen_ai.prompt.") && !strings.HasPrefix(k, "gen_ai.completion.") {
						unknown[clean(k, 128)] = true
					}
				}
			}
		}
	}
	var c Conventions
	for u := range urls {
		c.SchemaURLs = append(c.SchemaURLs, u)
	}
	for k := range unknown {
		c.UnknownGenAI = append(c.UnknownGenAI, k)
	}
	slices.Sort(c.SchemaURLs)
	slices.Sort(c.UnknownGenAI)
	return c
}
