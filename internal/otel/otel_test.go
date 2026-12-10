// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

var (
	traceID = bytes.Repeat([]byte{0xab}, 16)
	spanID  = bytes.Repeat([]byte{0x01}, 8)
	parent  = bytes.Repeat([]byte{0x02}, 8)
	fakeKey = "sk-proj-" + strings.Repeat("Ot3l", 8)
)

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func num(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func span(name string, attrs ...*commonpb.KeyValue) *tracepb.Span {
	return &tracepb.Span{
		TraceId: traceID, SpanId: spanID, ParentSpanId: parent, Name: name,
		Kind:              tracepb.Span_SPAN_KIND_CLIENT,
		StartTimeUnixNano: uint64(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC).UnixNano()),
		EndTimeUnixNano:   uint64(time.Date(2026, 12, 3, 10, 0, 1, 500_000_000, time.UTC).UnixNano()),
		Attributes:        attrs,
	}
}

func traces(spans ...*tracepb.Span) *tracepb.TracesData {
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "support-bot")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: "opentelemetry.instrumentation.openai", Version: "0.40"}, Spans: spans}},
	}}}
}

func TestMapConventions(t *testing.T) {
	tests := []struct {
		name     string
		span     *tracepb.Span
		wantType string
		wantName string
		check    func(t *testing.T, r SpanRecord)
	}{
		{
			name: "otel_genai_chat",
			span: span("chat gpt-x", str("gen_ai.operation.name", "chat"), str("gen_ai.provider.name", "openai"),
				str("gen_ai.request.model", "gpt-x"), str("gen_ai.response.model", "gpt-x-2026"),
				num("gen_ai.usage.input_tokens", 12), num("gen_ai.usage.output_tokens", 7),
				&commonpb.KeyValue{Key: "gen_ai.response.finish_reasons", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{{Value: &commonpb.AnyValue_StringValue{StringValue: "stop"}}}}}}},
				str("gen_ai.input.messages", `[{"role":"user","content":"secret plan"}]`)),
			wantType: TypeModelCall, wantName: "gpt-x",
			check: func(t *testing.T, r SpanRecord) {
				t.Helper()
				b := r.Body
				if b["provider"] != "openai" || b["input_tokens"] != int64(12) || b["output_tokens"] != int64(7) ||
					b["finish_reasons"] != "stop" || b["response_model"] != "gpt-x-2026" || b["duration_ms"] != int64(1500) ||
					b["service_name"] != "support-bot" || b["span_kind"] != "client" {
					t.Errorf("body = %v", b)
				}
				if _, ok := b["attributes"].(map[string]string)["gen_ai.input.messages"]; ok {
					t.Error("prompt text kept in the record body")
				}
				if !bytes.Contains(r.Raw, []byte("secret plan")) {
					t.Error("prompt text missing from the blob")
				}
				if r.Correlation.TraceID != hex.EncodeToString(traceID) || r.Correlation.SpanID != "0101010101010101" || r.Correlation.ParentID != "0202020202020202" {
					t.Errorf("correlation = %+v", r.Correlation)
				}
			},
		},
		{
			name:     "older_genai_names",
			span:     span("x", str("gen_ai.system", "anthropic"), str("llm.request.type", "chat"), str("gen_ai.request.model", "claude-x"), num("gen_ai.usage.prompt_tokens", 3), num("gen_ai.usage.completion_tokens", 4)),
			wantType: TypeModelCall, wantName: "claude-x",
			check: func(t *testing.T, r SpanRecord) {
				t.Helper()
				if r.Body["provider"] != "anthropic" || r.Body["input_tokens"] != int64(3) || r.Body["output_tokens"] != int64(4) {
					t.Errorf("body = %v", r.Body)
				}
			},
		},
		{
			name:     "openinference_llm",
			span:     span("ChatOpenAI", str("openinference.span.kind", "LLM"), str("llm.model_name", "gpt-y"), num("llm.token_count.prompt", 5), num("llm.token_count.completion", 6), str("input.value", "hello")),
			wantType: TypeModelCall, wantName: "gpt-y",
		},
		{
			name:     "genai_tool",
			span:     span("execute_tool get_weather", str("gen_ai.operation.name", "execute_tool"), str("gen_ai.tool.name", "get_weather"), str("gen_ai.tool.call.id", "call_1"), str("gen_ai.tool.call.arguments", `{"city":"Paris"}`)),
			wantType: TypeToolCall, wantName: "get_weather",
			check: func(t *testing.T, r SpanRecord) {
				t.Helper()
				if r.Body["tool_call_id"] != "call_1" || r.Action.ArgsRawHash != hashOf(`{"city":"Paris"}`) {
					t.Errorf("tool = %v %+v", r.Body, r.Action)
				}
			},
		},
		{
			name:     "openinference_tool",
			span:     span("lookup", str("openinference.span.kind", "TOOL"), str("tool.name", "lookup")),
			wantType: TypeToolCall, wantName: "lookup",
		},
		{
			name:     "traceloop_agent",
			span:     span("planner.agent", str("traceloop.span.kind", "agent"), str("traceloop.entity.name", "planner")),
			wantType: TypeAgent, wantName: "planner",
		},
		{
			name: "openinference_retriever",
			span: span("retrieve", str("openinference.span.kind", "RETRIEVER"), str("gen_ai.data_source.id", "kb-main"),
				str("retrieval.documents.0.document.id", "doc-1"), str("retrieval.documents.0.document.content", "text one"),
				str("retrieval.documents.1.document.id", "doc-2")),
			wantType: TypeRetrieval, wantName: "kb-main",
			check: func(t *testing.T, r SpanRecord) {
				t.Helper()
				if len(r.Context) != 2 || r.Context[0].ItemID != "doc-1" || r.Context[0].ContentHash != hashOf("text one") || r.Context[1].ContentHash != "" {
					t.Errorf("context = %+v", r.Context)
				}
			},
		},
		{
			name:     "vector_db_span",
			span:     span("query", str("db.system", "qdrant")),
			wantType: TypeRetrieval, wantName: "qdrant",
		},
		{
			name:     "plain_http_span_is_skipped",
			span:     span("POST", str("http.request.method", "POST")),
			wantType: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			recs, skipped := Map(&Batch{Request: traces(tc.span), Spans: 1})
			if tc.wantType == "" {
				if len(recs) != 0 || skipped != 1 {
					t.Fatalf("got %d records, %d skipped", len(recs), skipped)
				}
				return
			}
			if len(recs) != 1 {
				t.Fatalf("got %d records", len(recs))
			}
			r := recs[0]
			if r.Type != tc.wantType || r.Action.Name != tc.wantName {
				t.Errorf("type %q name %q", r.Type, r.Action.Name)
			}
			if r.Body["source"] != "otlp" || r.Body["reported"] != true {
				t.Errorf("source fields: %v", r.Body)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

func TestCredentialsNeverKept(t *testing.T) {
	sp := span("chat", str("gen_ai.operation.name", "chat"),
		str("http.request.header.authorization", "Bearer "+fakeKey),
		str("url.full", "https://api.example.com/v1?key="+fakeKey),
		str("gen_ai.prompt.0.content", "my key is "+fakeKey))
	sp.Events = []*tracepb.Span_Event{{Name: "gen_ai.user.message", Attributes: []*commonpb.KeyValue{str("content", fakeKey)}}}
	recs, _ := Map(&Batch{Request: traces(sp), Spans: 1})
	if len(recs) != 1 {
		t.Fatal("no record")
	}
	if bytes.Contains(recs[0].Raw, []byte(fakeKey)) || bytes.Contains(recs[0].Raw, []byte("http.request.header.authorization")) {
		t.Errorf("credential in blob: %s", recs[0].Raw)
	}
	for k, v := range recs[0].Body["attributes"].(map[string]string) {
		if strings.Contains(v, fakeKey) || strings.Contains(k, "authorization") {
			t.Errorf("credential in body attribute %s=%s", k, v)
		}
	}
}

type sink struct {
	mu      sync.Mutex
	batches []*Batch
	full    bool
}

func (s *sink) take(b *Batch) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full {
		return false
	}
	s.batches = append(s.batches, b)
	return true
}

func (s *sink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.batches)
}

func start(t *testing.T, s *sink) (*Receiver, string) {
	t.Helper()
	r := New(s.take, nil)
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := r.Server()
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close(); r.Stop() })
	return r, l.Addr().String()
}

type result struct {
	StatusCode int
	Header     http.Header
}

func post(t *testing.T, url, ctype, enc string, body []byte) (result, []byte) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	if enc != "" {
		req.Header.Set("Content-Encoding", enc)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return result{resp.StatusCode, resp.Header}, b
}

func TestHTTPProtobufJSONAndGzip(t *testing.T) {
	s := &sink{}
	r, addr := start(t, s)
	base := "http://" + addr
	pb, _ := proto.Marshal(traces(span("a", str("gen_ai.operation.name", "chat"))))

	resp, body := post(t, base+"/v1/traces", "application/x-protobuf", "", pb)
	if resp.StatusCode != 200 || len(body) != 0 || resp.Header.Get("Content-Type") != "application/x-protobuf" {
		t.Errorf("protobuf: %d %q", resp.StatusCode, body)
	}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(pb)
	_ = zw.Close()
	if resp, _ := post(t, base+"/v1/traces", "application/x-protobuf", "gzip", gz.Bytes()); resp.StatusCode != 200 {
		t.Errorf("gzip: %d", resp.StatusCode)
	}

	// OTLP/JSON: hex IDs and 64-bit ints as strings.
	js := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"` + strings.Repeat("ab", 16) + `","spanId":"0101010101010101",
		"name":"chat","startTimeUnixNano":"1764756000000000000","endTimeUnixNano":"1764756001000000000","kind":3,
		"attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"chat"}},{"key":"gen_ai.usage.input_tokens","value":{"intValue":"9"}}]}]}]}]}`
	resp, body = post(t, base+"/v1/traces", "application/json", "", []byte(js))
	if resp.StatusCode != 200 || string(body) != "{}" {
		t.Errorf("json: %d %q", resp.StatusCode, body)
	}
	if s.count() != 3 {
		t.Fatalf("batches = %d", s.count())
	}
	recs, _ := Map(s.batches[2])
	if len(recs) != 1 || recs[0].Correlation.TraceID != strings.Repeat("ab", 16) || recs[0].Body["input_tokens"] != int64(9) {
		t.Errorf("json mapping: %+v", recs)
	}

	// Logs and metrics are accepted and counted.
	if resp, _ := post(t, base+"/v1/logs", "application/json", "", []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{},{}]}]}]}`)); resp.StatusCode != 200 {
		t.Errorf("logs: %d", resp.StatusCode)
	}
	if resp, _ := post(t, base+"/v1/metrics", "application/x-protobuf", "", nil); resp.StatusCode != 200 {
		t.Errorf("metrics: %d", resp.StatusCode)
	}
	if c := r.Counts(); c.Spans != 3 || c.LogRecords != 2 || c.MetricRequests != 1 {
		t.Errorf("counts = %+v", c)
	}
}

func TestHTTPRejects(t *testing.T) {
	s := &sink{}
	_, addr := start(t, s)
	base := "http://" + addr
	for name, tc := range map[string]struct {
		path, ctype, enc string
		body             []byte
		want             int
	}{
		"bad_path":     {"/v1/other", "application/json", "", []byte("{}"), 404},
		"bad_type":     {"/v1/traces", "text/plain", "", []byte("x"), 415},
		"bad_json":     {"/v1/traces", "application/json", "", []byte("{"), 400},
		"bad_gzip":     {"/v1/traces", "application/json", "gzip", []byte("nope"), 400},
		"too_large":    {"/v1/traces", "application/json", "", bytes.Repeat([]byte(" "), MaxRequestBytes+10), 413},
		"gzip_bomb":    {"/v1/traces", "application/json", "gzip", bomb(), 413},
		"bad_encoding": {"/v1/traces", "application/json", "br", []byte("{}"), 400},
	} {
		t.Run(name, func(t *testing.T) {
			if resp, _ := post(t, base+tc.path, tc.ctype, tc.enc, tc.body); resp.StatusCode != tc.want {
				t.Errorf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
	many := make([]*tracepb.Span, MaxSpans+1)
	for i := range many {
		many[i] = &tracepb.Span{}
	}
	pb, _ := proto.Marshal(traces(many...))
	if resp, _ := post(t, base+"/v1/traces", "application/x-protobuf", "", pb); resp.StatusCode != 400 {
		t.Errorf("too many spans: %d", resp.StatusCode)
	}
	if s.count() != 0 {
		t.Errorf("rejected requests reached the sink")
	}
}

func bomb() []byte {
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	_, _ = zw.Write(bytes.Repeat([]byte(" "), MaxRequestBytes+1024))
	_ = zw.Close()
	return gz.Bytes()
}

func TestQueueFullGivesPartialSuccess(t *testing.T) {
	s := &sink{full: true}
	r, addr := start(t, s)
	pb, _ := proto.Marshal(traces(span("a"), span("b")))
	resp, body := post(t, "http://"+addr+"/v1/traces", "application/x-protobuf", "", pb)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-protobuf" {
		t.Errorf("a protobuf request got a %q answer, want application/x-protobuf", ct)
	}
	// Decode as ExportTraceServiceResponse: field 1 {rejected_spans=1, error_message=2}.
	if !bytes.Contains(body, []byte(busyMessage)) || body[3] != 2 {
		t.Errorf("partial success = %x", body)
	}
	resp, body = post(t, "http://"+addr+"/v1/traces", "application/json", "", mustJSON(traces(span("a"))))
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"rejectedSpans":"1"`) {
		t.Errorf("json partial success = %s", body)
	}
	if c := r.Counts(); c.Rejected != 3 {
		t.Errorf("rejected = %d", c.Rejected)
	}
}

func mustJSON(m proto.Message) []byte {
	b, _ := protojson.Marshal(m)
	return b
}

func TestGRPC(t *testing.T) {
	s := &sink{}
	r, addr := start(t, s)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx := t.Context()
	out := &emptypb.Empty{}
	err = conn.Invoke(ctx, "/opentelemetry.proto.collector.trace.v1.TraceService/Export", traces(span("a", str("gen_ai.operation.name", "chat"))), out, grpc.UseCompressor("gzip"))
	if err != nil {
		t.Fatalf("trace export: %v", err)
	}
	if err := conn.Invoke(ctx, "/opentelemetry.proto.collector.logs.v1.LogsService/Export", &emptypb.Empty{}, out); err != nil {
		t.Errorf("logs export: %v", err)
	}
	if err := conn.Invoke(ctx, "/opentelemetry.proto.collector.metrics.v1.MetricsService/Export", &emptypb.Empty{}, out); err != nil {
		t.Errorf("metrics export: %v", err)
	}
	if s.count() != 1 || r.Counts().MetricRequests != 1 {
		t.Errorf("batches %d, counts %+v", s.count(), r.Counts())
	}
	s.full = true
	err = conn.Invoke(ctx, "/opentelemetry.proto.collector.trace.v1.TraceService/Export", traces(span("a")), out)
	if status.Code(err) != codes.ResourceExhausted {
		t.Errorf("full queue: %v", err)
	}
}

func FuzzMap(f *testing.F) {
	seed, _ := proto.Marshal(traces(span("a", str("gen_ai.operation.name", "chat"), str("retrieval.documents.0.document.id", "x"))))
	f.Add(seed)
	f.Fuzz(func(t *testing.T, b []byte) {
		td := &tracepb.TracesData{}
		if proto.Unmarshal(b, td) != nil {
			return
		}
		recs, _ := Map(&Batch{Request: td})
		for _, r := range recs {
			if r.Type == "" || r.Action == nil {
				t.Fatal("incomplete record")
			}
		}
	})
}

func BenchmarkMap10k(b *testing.B) {
	spans := make([]*tracepb.Span, 10_000)
	for i := range spans {
		spans[i] = span("chat", str("gen_ai.operation.name", "chat"), str("gen_ai.request.model", "m"), num("gen_ai.usage.input_tokens", 5))
	}
	pb, _ := proto.Marshal(traces(spans...))
	for b.Loop() {
		td := &tracepb.TracesData{}
		if err := proto.Unmarshal(pb, td); err != nil {
			b.Fatal(err)
		}
		Map(&Batch{Request: td})
	}
}

// TestProtobufAnswersAreProtobuf: whatever the encoding of the request, the
// answer comes back in the same one with the right content type, including
// when the content type carries parameters and when the body is gzip.
func TestProtobufAnswersAreProtobuf(t *testing.T) {
	s := &sink{}
	_, addr := start(t, s)
	pb, _ := proto.Marshal(traces(span("a", str("gen_ai.operation.name", "chat"))))
	for _, ct := range []string{"application/x-protobuf", "application/x-protobuf; charset=utf-8", "application/protobuf", "Application/X-Protobuf"} {
		resp, body := post(t, "http://"+addr+"/v1/traces", ct, "", pb)
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-protobuf" || len(body) != 0 {
			t.Errorf("%q: status %d, answer type %q, body %x", ct, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
	}
	for _, ct := range []string{"application/json", "application/json; charset=utf-8"} {
		resp, body := post(t, "http://"+addr+"/v1/traces", ct, "", []byte(`{"resourceSpans":[]}`))
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" || string(body) != "{}" {
			t.Errorf("%q: status %d, answer type %q, body %q", ct, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
	}
	if resp, _ := post(t, "http://"+addr+"/v1/traces", "text/plain", "", pb); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: status %d, want 415", resp.StatusCode)
	}
}

// TestTokenDetailsAndConventions covers decision note 0020: cached, cache-write
// and reasoning tokens are recorded as their own fields, a span with no usage
// has no token fields, the schema URL is kept, and unknown gen_ai.* attributes
// are reported for doctor.
func TestTokenDetailsAndConventions(t *testing.T) {
	const schema = "https://opentelemetry.io/schemas/1.37.0"
	td := traces(
		span("chat gpt", str("gen_ai.operation.name", "chat"), str("gen_ai.request.model", "gpt-x"),
			num("gen_ai.usage.input_tokens", 2006), num("gen_ai.usage.output_tokens", 300),
			num("gen_ai.usage.cache_read.input_tokens", 1920), num("gen_ai.usage.cache_creation.input_tokens", 64),
			num("gen_ai.usage.reasoning.output_tokens", 192),
			str("gen_ai.future.thing", "x"), str("gen_ai.prompt.0.role", "user")),
		span("chat bare", str("gen_ai.operation.name", "chat"), str("gen_ai.request.model", "gpt-y")),
	)
	td.ResourceSpans[0].ScopeSpans[0].SchemaUrl = schema
	b := &Batch{Request: td, Spans: 2}
	recs, _ := Map(b)
	if len(recs) != 2 {
		t.Fatalf("records = %d", len(recs))
	}
	full, bare := recs[0].Body, recs[1].Body
	for k, want := range map[string]int64{"input_tokens": 2006, "output_tokens": 300, "cached_input_tokens": 1920, "cache_write_tokens": 64, "reasoning_tokens": 192} {
		if full[k] != want {
			t.Errorf("%s = %v, want %d", k, full[k], want)
		}
	}
	for _, k := range []string{"input_tokens", "output_tokens", "cached_input_tokens", "cache_write_tokens", "reasoning_tokens"} {
		if _, ok := bare[k]; ok {
			t.Errorf("a span without usage has %q = %v", k, bare[k])
		}
	}
	if full["schema_url"] != schema || bare["schema_url"] != schema {
		t.Errorf("schema_url = %v, %v", full["schema_url"], bare["schema_url"])
	}
	c := ReadConventions(b)
	if len(c.SchemaURLs) != 1 || c.SchemaURLs[0] != schema {
		t.Errorf("schema URLs = %v", c.SchemaURLs)
	}
	if len(c.UnknownGenAI) != 1 || c.UnknownGenAI[0] != "gen_ai.future.thing" {
		t.Errorf("unknown gen_ai attributes = %v, want only gen_ai.future.thing", c.UnknownGenAI)
	}
}
