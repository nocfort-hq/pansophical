// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package otel receives OpenTelemetry traces (OTLP over HTTP and gRPC, on one
// port) and maps GenAI spans to NOCFort ADR records. See decision 0004.
package otel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	_ "google.golang.org/grpc/encoding/gzip" // OTLP exporters may compress
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// The collector service packages also carry grpc-gateway code, which would
// add a dependency. The export requests have the same wire format as
// TracesData, LogsData and MetricsData (field 1, repeated), and an empty
// response is an empty message, so those types are used instead.

// Limits from decision 0004.
const (
	MaxRequestBytes = 16 << 20
	MaxSpans        = 10_000
)

// Batch is one accepted export request.
type Batch struct {
	Request  *tracepb.TracesData
	Received time.Time
	Spans    int
}

// Sink takes a batch without blocking. It returns false when the batch was
// dropped (recorder queue full).
type Sink func(*Batch) bool

// Counts reports what the receiver saw.
type Counts struct {
	Spans, Rejected, LogRecords, MetricRequests int64
}

// Receiver serves OTLP/HTTP and OTLP/gRPC from one http.Handler.
type Receiver struct {
	sink  Sink
	clock func() time.Time
	grpc  *grpc.Server

	spans, rejected, logs, metrics atomic.Int64
}

// New builds a Receiver. clock defaults to time.Now.
func New(sink Sink, clock func() time.Time) *Receiver {
	if clock == nil {
		clock = time.Now
	}
	r := &Receiver{sink: sink, clock: clock}
	r.grpc = grpc.NewServer(grpc.MaxRecvMsgSize(MaxRequestBytes))
	r.grpc.RegisterService(serviceDesc("trace", func(ctx context.Context, dec func(any) error) (any, error) {
		req := &tracepb.TracesData{}
		if err := dec(req); err != nil {
			return nil, err
		}
		rejected, err := r.accept(req)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		if rejected > 0 {
			// No RetryInfo: the exporter drops the batch instead of retrying in a loop.
			return nil, status.Error(codes.ResourceExhausted, "recorder busy: spans dropped and marked as a gap")
		}
		return &emptypb.Empty{}, nil
	}), nil)
	r.grpc.RegisterService(serviceDesc("logs", func(_ context.Context, dec func(any) error) (any, error) {
		req := &logspb.LogsData{}
		if err := dec(req); err != nil {
			return nil, err
		}
		r.logs.Add(countLogs(req))
		return &emptypb.Empty{}, nil
	}), nil)
	r.grpc.RegisterService(serviceDesc("metrics", func(_ context.Context, dec func(any) error) (any, error) {
		if err := dec(&metricspb.MetricsData{}); err != nil {
			return nil, err
		}
		r.metrics.Add(1)
		return &emptypb.Empty{}, nil
	}), nil)
	return r
}

// Server returns an http.Server for r that speaks HTTP/1.1 and cleartext
// HTTP/2 (needed by gRPC clients).
func (r *Receiver) Server() *http.Server {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Server{Handler: r, ReadHeaderTimeout: 30 * time.Second, Protocols: &p}
}

// Counts returns totals so far.
func (r *Receiver) Counts() Counts {
	return Counts{Spans: r.spans.Load(), Rejected: r.rejected.Load(), LogRecords: r.logs.Load(), MetricRequests: r.metrics.Load()}
}

// Stop ends gRPC streams. Call after the http.Server has shut down.
func (r *Receiver) Stop() { r.grpc.Stop() }

// accept passes a trace request to the sink and returns how many spans were
// rejected.
func (r *Receiver) accept(req *tracepb.TracesData) (rejected int64, err error) {
	n := 0
	for _, rs := range req.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			n += len(ss.GetSpans())
		}
	}
	if n > MaxSpans {
		r.rejected.Add(int64(n))
		return int64(n), fmt.Errorf("%d spans in one request, the limit is %d", n, MaxSpans)
	}
	if n == 0 {
		return 0, nil
	}
	if !r.sink(&Batch{Request: req, Received: r.clock(), Spans: n}) {
		r.rejected.Add(int64(n))
		return int64(n), nil
	}
	r.spans.Add(int64(n))
	return 0, nil
}

func countLogs(req *logspb.LogsData) int64 {
	var n int64
	for _, rl := range req.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			n += int64(len(sl.GetLogRecords()))
		}
	}
	return n
}

// ServeHTTP routes gRPC (HTTP/2 with an application/grpc content type) to the
// gRPC server and everything else to OTLP/HTTP.
func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.ProtoMajor == 2 && strings.HasPrefix(req.Header.Get("Content-Type"), "application/grpc") {
		r.grpc.ServeHTTP(w, req)
		return
	}
	if req.Method != http.MethodPost {
		http.Error(w, "OTLP endpoints accept POST only", http.StatusMethodNotAllowed)
		return
	}
	switch req.URL.Path {
	case "/v1/traces", "/v1/logs", "/v1/metrics":
	default:
		http.NotFound(w, req)
		return
	}
	asJSON, ok := contentType(req.Header.Get("Content-Type"))
	if !ok {
		http.Error(w, "content type must be application/x-protobuf or application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := readBody(req)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), code)
		return
	}
	var partial []byte // encoded ExportTracePartialSuccess, when spans were rejected
	switch req.URL.Path {
	case "/v1/traces":
		tr := &tracepb.TracesData{}
		if err := unmarshal(body, asJSON, tr); err != nil {
			http.Error(w, "bad OTLP trace request: "+err.Error(), http.StatusBadRequest)
			return
		}
		rejected, err := r.accept(tr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if rejected > 0 {
			partial = partialSuccess(rejected, asJSON)
		}
	case "/v1/logs":
		lr := &logspb.LogsData{}
		if err := unmarshal(body, asJSON, lr); err != nil {
			http.Error(w, "bad OTLP logs request: "+err.Error(), http.StatusBadRequest)
			return
		}
		r.logs.Add(countLogs(lr))
	default:
		r.metrics.Add(1)
	}
	writeResponse(w, partial, asJSON)
}

func contentType(v string) (asJSON, ok bool) {
	mt, _, err := mime.ParseMediaType(v)
	if err != nil {
		return false, false
	}
	switch mt {
	case "application/x-protobuf", "application/protobuf":
		return false, true
	case "application/json":
		return true, true
	}
	return false, false
}

var errTooLarge = errors.New("request larger than 16 MiB")

func readBody(req *http.Request) ([]byte, error) {
	var rd io.Reader = req.Body
	switch strings.ToLower(req.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(io.LimitReader(req.Body, MaxRequestBytes+1))
		if err != nil {
			return nil, fmt.Errorf("bad gzip body: %w", err)
		}
		rd = zr
	default:
		return nil, errors.New("unsupported content encoding")
	}
	b, err := io.ReadAll(io.LimitReader(rd, MaxRequestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if len(b) > MaxRequestBytes {
		return nil, errTooLarge
	}
	return b, nil
}

// OTLP/JSON writes trace and span IDs as hex, where protojson expects base64.
var idFieldRe = regexp.MustCompile(`"(traceId|spanId|parentSpanId)"(\s*:\s*)"([0-9a-fA-F]*)"`)

func unmarshal(b []byte, asJSON bool, m proto.Message) error {
	if !asJSON {
		return proto.Unmarshal(b, m) //nolint:wrapcheck // caller adds context
	}
	b = idFieldRe.ReplaceAllFunc(b, func(match []byte) []byte {
		sub := idFieldRe.FindSubmatch(match)
		raw, err := hex.DecodeString(string(sub[3]))
		if err != nil {
			return match
		}
		var out bytes.Buffer
		out.WriteByte('"')
		out.Write(sub[1])
		out.WriteByte('"')
		out.Write(sub[2])
		out.WriteByte('"')
		out.WriteString(base64.StdEncoding.EncodeToString(raw))
		out.WriteByte('"')
		return out.Bytes()
	})
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, m) //nolint:wrapcheck // caller adds context
}

const busyMessage = "recorder busy: spans dropped and marked as a gap"

// partialSuccess encodes {partial_success: {rejected_spans, error_message}}
// (ExportTraceServiceResponse) without the collector package.
func partialSuccess(rejected int64, asJSON bool) []byte {
	if asJSON {
		return fmt.Appendf(nil, `{"partialSuccess":{"rejectedSpans":"%d","errorMessage":%q}}`, rejected, busyMessage)
	}
	var inner []byte
	inner = protowire.AppendTag(inner, 1, protowire.VarintType)
	inner = protowire.AppendVarint(inner, uint64(rejected)) //nolint:gosec // rejected is a positive span count
	inner = protowire.AppendTag(inner, 2, protowire.BytesType)
	inner = protowire.AppendString(inner, busyMessage)
	out := protowire.AppendTag(nil, 1, protowire.BytesType)
	return protowire.AppendBytes(out, inner)
}

// writeResponse writes an export response: empty, or the given body.
func writeResponse(w http.ResponseWriter, body []byte, asJSON bool) {
	if asJSON {
		w.Header().Set("Content-Type", "application/json")
		if body == nil {
			body = []byte("{}")
		}
	} else {
		w.Header().Set("Content-Type", "application/x-protobuf")
	}
	_, _ = w.Write(body)
}

// serviceDesc describes opentelemetry.proto.collector.<signal>.v1.<Signal>Service
// with its one unary Export method.
func serviceDesc(signal string, export func(context.Context, func(any) error) (any, error)) *grpc.ServiceDesc {
	name := "opentelemetry.proto.collector." + signal + ".v1." + strings.ToUpper(signal[:1]) + signal[1:] + "Service"
	return &grpc.ServiceDesc{
		ServiceName: name,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Export",
			Handler: func(_ any, ctx context.Context, dec func(any) error, ic grpc.UnaryServerInterceptor) (any, error) {
				if ic == nil {
					return export(ctx, dec)
				}
				info := &grpc.UnaryServerInfo{FullMethod: "/" + name + "/Export"}
				return ic(ctx, nil, info, func(ctx context.Context, _ any) (any, error) { return export(ctx, dec) })
			},
		}},
		Metadata: "opentelemetry/proto/collector/" + signal + "/v1/" + signal + "_service.proto",
	}
}
