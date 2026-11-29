# 0001. Go, one repository, and where decisions live

Status: Accepted
Date: 2026-11-29

## Context

Pansophical is a local recorder: a process wrapper, a model API reverse proxy, an MCP proxy, a hash-chained signed record, an offline HTML report and a rules replay. It must ship as one static binary for macOS, Linux and Windows, add under 5 ms p95 latency, and reuse its record format, decoding and rules engine later in other NOCFort projects. It is built by one maintainer part time, with every line reviewed.

## Decision

1. **Language: Go** (latest stable, `CGO_ENABLED=0`). Reasons: the rules engine is OPA, which is a Go library; the standard library has the reverse proxy, TLS and Ed25519 we need; cross-compiling to six OS/arch pairs is one command; the official MCP Go SDK, sigstore-go and cosign are Go; Go code is quick to write and easy to review line by line.
2. **One repository** for the CLI, the NOCFort ADR record specification and its Go library, and published test vectors. Split the record format into its own repository when writers in other languages arrive.
3. **Decision notes live in `docs/decisions/`**, not `docs/adr/`, because "ADR" in this project means the NOCFort ADR evidence format.

## Consequences

- Binary size will be roughly 30-40 MB once OPA is embedded. Acceptable for a CLI.
- Embedding the engine inside Python, TypeScript or Java processes is harder from Go than from Rust. This does not affect Pansophical, which runs as a separate process.

## Alternatives considered

- **Rust.** Smaller binaries, no garbage collector, compile-time data-race safety, and much better packaging as a native library for Python (PyO3), Node (napi-rs) and Java. Rejected for now: the Rego implementation in Rust (regorus) does not cover all of OPA, development and review are roughly 1.5-2 times slower for a solo maintainer, and Go already meets the latency target. **Revisit trigger:** if a future in-process engine for other languages cannot meet its latency target or becomes painful to package, prototype that one component in Rust and evaluate Cedar (Rust-native) alongside Rego.
- **Objective-C / Swift.** Apple platforms only; does not meet the cross-platform requirement.
