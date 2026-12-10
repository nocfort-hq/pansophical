# 0021. Pre-release checks from the competitor review

Status: Accepted
Date: 2026-12-06

## Context

The competitor review of 6 Dec 2026 (observability and tracing tools) listed pains that users of those tools report and that Pansophical could meet, or fail, in the same way: spans lost when a stream is abandoned, redaction that leaks, wrong token counts, OpenTelemetry spec bugs, and unclear lines between the open core and the paid product. The maintainer approved P1 to P5 and the maintenance promise before the v0.1.0 tag. Token honesty (P3), cached and reasoning tokens (D1) and the conventions version (D2) are in note 0020.

Users: people deciding whether to trust a recorder, and maintainers who need to show that each of those pains was tried on Pansophical.

Non-goals: new features. Everything here is a test, a document or a promise.

## Decision

| Item | What was added | Pass means |
| --- | --- | --- |
| P1 Client stops reading a stream | `TestClientStopsReadingAStream` (`cmd/pansophical/client_stops_test.go`): a slow streamed OpenAI reply with a tool call in pieces; the client reads part of it and goes away | The record says the client closed the call; the part of the reply that was sent, including the tool name and the part of its arguments that arrived, is kept and recorded as a tool request; nothing the client never received is invented; the session seals and verifies. Found no bug |
| P2 Redaction leak test | `FuzzRedactedLeak` and `TestRedactedHasNoPayloadText` (`report/redact_leak_test.go`); the fuzz target is in the weekly fuzz matrix | For text placed in every payload-carrying place (request and reply bodies with multi-turn messages, content blocks and nested JSON keys, a streamed reply, a body over 1 MiB, tool arguments and results, errors, identities, headers, span attributes, the command line), no run of 8 characters of it appears in a redacted or summary report, as written or HTML-escaped. A companion test proves the check finds the same text in a full report. Runs of hex digits are exempt, because a redacted report shows hashes by design. Found no bug |
| P4 OpenTelemetry checks | `TestProtobufAnswersAreProtobuf` and a stronger partial-success test (`internal/otel`); `TestOpenTelemetryIntake` now runs the official Python exporters over OTLP/HTTP and over OTLP/gRPC (`conformance/`, `opentelemetry-exporter-otlp-proto-grpc` pinned in the fixture requirements) | A protobuf request, with any content-type spelling, gets a protobuf answer with `application/x-protobuf`; JSON gets JSON; anything else gets 415; the gRPC exporter's spans are recorded exactly like the HTTP ones |
| P5 Two docs pages | `docs/tracing-tools.md` and `docs/what-stays-free.md`, linked from the README and the introduction | The line between Pansophical, tracing tools and Tyrant is written down, with the promises that hold for every release |
| Maintenance promise | A section in `CONTRIBUTING.md`, one line in the README, an integration-request issue template | First reply within a week; bugs that lose or corrupt a recording first; an integration request is answered with "works at the wire, run doctor" |

## Consequences

- The fuzz job count goes from seven to eight targets.
- The gRPC exporter and `grpcio` become test-only dependencies of the Python fixture.
- "What stays free" is a promise. Changing it later needs a new decision note and cannot reach code released before it.
- The first week's issue replies are now a commitment the maintainer has to keep; the `needs-triage` label shows what is waiting.
