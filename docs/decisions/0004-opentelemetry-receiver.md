# 0004. OpenTelemetry receiver (OTLP over HTTP and gRPC) in `pansophical record`

Status: Proposed
Date: 2026-12-03

## Context

Group 2 of the v0.1 plan (weeks 5-6). The model proxy (0003) sees calls on the wire but not the agent's structure: which agent or sub-agent made a call, local tools that never touch the network, retrieval steps. Agent frameworks already report that through OpenTelemetry using the GenAI semantic conventions (OpenLLMetry, OpenInference, Spring AI, Semantic Kernel, Vercel AI SDK, OpenAI Agents SDK). PRD 4.9 says the OTLP receiver and GenAI span mapping are built once here and reused by the Guard sidecar. Vignesh decided on 3 Dec 2026 that v0.1 includes gRPC, accepting the `google.golang.org/grpc` dependency.

Users: the same as 0003. Platform and security teams evaluating an agent, and AI-as-feature SaaS engineers preparing a security review.

## Decision

### Scope

- In: OTLP traces over HTTP (protobuf and JSON, gzip allowed) and over gRPC, on one local port, started by `record` next to the model proxy. GenAI spans become NOCFort ADR records in the same session.
- Accepted but not recorded in v0.1: OTLP logs and metrics. They get a success reply so SDKs do not log errors or retry, and their counts go into `process_exit`.
- Not in scope: forwarding telemetry to the user's own collector (v0.2 "OTel export"), the `proxy` sidecar mode (0006), the report's merged view (group 3).

### How the agent is reached

`record` listens on `127.0.0.1` (random free port) and sets, for the child only:

| Variable | Value |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://127.0.0.1:R` |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | removed, so the variable above applies |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` (gRPC exporters need it for plain HTTP/2) |

`OTEL_EXPORTER_OTLP_PROTOCOL` is left as the app sets it: the same port serves both. Requests with `content-type: application/grpc` over HTTP/2 cleartext go to the gRPC server; everything else is OTLP/HTTP on `/v1/traces`, `/v1/logs` and `/v1/metrics`. Go's standard library serves cleartext HTTP/2 (`http.Protocols.SetUnencryptedHTTP2`), and grpc-go plugs into it through `grpc.Server.ServeHTTP`, so one listener is enough.

If the user already set an OTLP endpoint (their own collector), `record` replaces it for the child and prints the old value once, because v0.1 cannot forward. `--no-otel` leaves the user's settings alone and starts no receiver.

There is no path secret: gRPC clients ignore paths, and this port only receives, it never forwards anything, so the worst another local process can do is add spans. Every record from this source is marked as reported by the app (below), never as observed.

### Mapping spans to records

A span is recorded when it looks like GenAI work. Others (HTTP client spans, database spans, framework internals) are counted, not recorded.

| Record type | Span is recognised by | Key fields kept |
| --- | --- | --- |
| `pansophical.span_model_call` | `gen_ai.operation.name` in chat, text_completion, generate_content, embeddings; or OpenInference kind LLM/EMBEDDING; or `llm.request.type` (OpenLLMetry) | provider (`gen_ai.provider.name` or `gen_ai.system`), request and response model, input and output tokens, finish reasons, error |
| `pansophical.span_tool_call` | `gen_ai.operation.name = execute_tool`, OpenInference kind TOOL, or a `gen_ai.tool.name` | tool name, tool call ID, arguments hash |
| `pansophical.span_agent` | `invoke_agent` or `create_agent`, OpenInference kind AGENT, `traceloop.span.kind = agent` | agent name and ID |
| `pansophical.span_retrieval` | OpenInference kind RETRIEVER, `gen_ai.operation.name = retrieval`, or a `db.system` that is a vector store | data source, document IDs and scores as `context` items (IDs and hashes only) |

Every record carries:

- `correlation.trace_id`, `span_id`, `parent_id` from the span, so the report can line spans up with the proxy's `model_call` records (which carry the `traceparent` the app sent).
- `body.source = "otlp"` and `body.reported = true`; `actor.verified = false`; `decision.outcome = "observed"`.
- Span name, kind, status, start time and duration, service name, and the instrumentation scope.
- The whole span (all attributes and events), scrubbed, as one gzip blob with role `other` and media type `application/json`. Prompt and completion text sent as attributes or span events (C2) ends up only in that blob.

Attribute values in the record body are capped at 1 KiB each and 64 attributes. Floats become strings, because records hold integers only (0002).

### Merging with proxy records

v0.1 records both sources and links them, rather than merging at recording time. Spans arrive in batches, seconds after the call and out of order, so a recording-time merge would need to hold records back. The `report` command (group 3) merges a `span_model_call` and a `model_call` into one row when they share a trace ID and the proxy record's parent span is the GenAI span or its HTTP client child. The chain stays append-only and both views remain checkable.

### Limits and back-pressure

- At most 16 MiB per request after decompression (HTTP and gRPC), 10,000 spans per request.
- Spans go through the recorder's bounded queue, sharing the 1,024 slots with model exchanges. When it is full, the batch is dropped and counted and an `adr.gap` is written. Over HTTP the exporter gets an OTLP partial-success reply naming the rejected spans; over gRPC it gets `RESOURCE_EXHAUSTED` without retry information. In both cases OTLP exporters drop the batch instead of retrying in a loop.
- The receiver never makes outbound calls.

## Data classification

| Data | Class | Where | Rule |
| --- | --- | --- | --- |
| Span names, model, tokens, tool and agent names, IDs, timings | C1 | record | Always |
| Prompts, completions, tool arguments and results in attributes or events | C2 | blob only, local | Kept, as in 0003; `report --redact` makes a shareable copy |
| Credentials that leak into attributes (headers recorded by HTTP instrumentation, keys in URLs) | C3 | never written | Scrubber on every attribute key and value before writing; attributes named like `http.request.header.authorization` are dropped |

## Threat model

| Threat | Mitigation |
| --- | --- |
| Another local process sends fake spans | 127.0.0.1 only, random port; records are marked reported, not observed; proxy records stay the ground truth on the wire |
| Huge or deeply nested payloads | 16 MiB cap after gzip; span count cap; protobuf decoding has no recursion beyond `AnyValue` nesting, capped at depth 16 when flattening |
| Decompression bomb | Gzip read through a limit reader |
| Hostile attribute values crash the mapper | Mapper fuzzed; panic recovered and written as a gap |
| Credentials in span attributes | Header attributes dropped; scrubber on keys and values; test with fake keys |
| gRPC dependency vulnerabilities | Pinned in go.mod, govulncheck and Dependabot in CI; only the server side and the OTLP collector service are used |

## Failure modes

- App sends no telemetry: nothing changes; the proxy still records.
- App uses a protocol we do not speak (Zipkin, Jaeger Thrift): not supported; `doctor` (group 3) will say so.
- App's exporter points somewhere hard-coded: those spans are missed; `doctor` will detect it.
- Recorder slow: queue full, partial-success reply, gap record.
- Pansophical stops first: the exporter's retries fail; that is the app's normal behaviour without a collector.

## Performance

The receiver is off the agent's request path: exporters batch and send in the background, and mapping runs on the recorder goroutine. Target: map a 10,000-span batch (an unusually large one) in under 500 ms. Measured (`BenchmarkMap10k`): about 0.2 s on a 4-core cloud machine, most of it encoding each span as JSON for its blob. The scrubber now skips each secret pattern unless a literal hint (`sk-`, `AKIA`, `eyJ`...) appears, which also speeds up scrubbing of model-proxy bodies.

## Dependencies

- `google.golang.org/grpc` (approved 3 Dec 2026) and `google.golang.org/protobuf`.
- `go.opentelemetry.io/proto/otlp`: the generated OTLP message types, maintained by the OpenTelemetry project. Smaller than the collector's `pdata`, which would pull in the collector itself. Only the data packages (`trace/v1`, `logs/v1`, `metrics/v1`) are imported: the collector service packages also contain grpc-gateway code, which would add another dependency. Export requests have the same wire format as `TracesData`, `LogsData` and `MetricsData`, so the gRPC services are registered by hand with those types.

## Test plan

- HTTP protobuf, HTTP JSON (with OTLP's hex trace IDs and string 64-bit ints), gzip, and gRPC, all on the same port.
- Golden mapping tests for each convention: OTel GenAI (current and the older `gen_ai.system` / `prompt_tokens` names), OpenInference, OpenLLMetry.
- Non-GenAI spans counted, not recorded.
- Limits: oversized body, too many spans, gzip bomb; queue full gives partial success and a gap.
- Secrets: fake keys in attributes, events and header attributes never appear in the session.
- End to end: the helper agent from 0003 also exports spans over HTTP and gRPC; `verify` stays clean.
- Fuzz: the span mapper and the JSON decoder path.
- Benchmark: 10,000-span batch.

## Alternatives considered

- **HTTP only:** no gRPC dependency, but Python and Java OTLP exporters often default to gRPC, and users would have to change a setting. Rejected by Vignesh's decision of 3 Dec 2026.
- **Two ports (4317-style gRPC and 4318-style HTTP):** simpler code, but two variables to set and explain. One port with protocol sniffing covers both.
- **Embed the OpenTelemetry Collector:** full feature set, but tens of dependencies and a large binary. Rejected for a single small tool.
- **Merge spans into proxy records when recording:** rejected, see "Merging with proxy records".

## Rollout and rollback

On by default in `record`; `--no-otel` turns it off. Rollback: revert the PR. For users, `--no-otel` restores their own OTLP settings.
