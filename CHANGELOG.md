# Changelog

All notable changes to this project are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- Post-quantum signatures (decision note 0008): NOCFort ADR adds the hybrid algorithm `Ed25519+ML-DSA-87`, where every record carries an Ed25519 and an ML-DSA-87 signature and both must verify. A key fixes its algorithm, so a hybrid key never accepts an Ed25519-only record (new problem code `alg_key_mismatch`). `nocfort-adr keygen` makes hybrid keys by default (`--alg ed25519` for the old kind); key files hold one PEM block per half. Pansophical signs hybrid by default and adds an ML-DSA-87 half to an existing Ed25519-only default key once, printing the new key ID; a key given with `--key` is used as it is, with a warning if it is Ed25519-only. Six new test vectors. Ed25519-only chains still verify.
- CI: fuzz tests run for 45 seconds per target on every pull request and 15 minutes each night, uploading any failing input; a licence check fails the build if a compiled-in dependency is not under Apache-2.0, BSD, MIT or ISC.
- Decision note 0008: post-quantum signatures (hybrid Ed25519 + ML-DSA-87) and encryption at rest (HPKE with ML-KEM-1024 + P-384), accepted for v0.1.
- `record` now runs the model proxy in its own process and restarts it on the same port if it dies, so a crash or `kill -9` of the proxy no longer cuts the agent off (on Linux and macOS, calls made during the restart wait instead of failing). Calls in progress when it died are recorded as a gap. The recorder's queue is also capped at 512 MiB of bodies. Decision note 0007.
- `pansophical proxy --upstream URL`: the model proxy on its own, for sidecars and long-running services, with `/healthz`, an optional OpenTelemetry receiver (`--otlp`), rotation, and a clean seal on SIGTERM. `pansophical env URL` prints the variables that point an agent at running proxies (sh, dotenv or PowerShell). Model calls now record who the app says the call is for (`on_behalf_of`, never verified) from OpenAI `user` / `safety_identifier`, `metadata.user_id`, or headers named with `--identity-header` / `PANSOPHICAL_IDENTITY_HEADERS`. Decision note 0006.
- `pansophical mcp -- SERVER` and `pansophical mcp --http URL`: record what an agent does through an MCP server (stdio or Streamable HTTP), with messages passed through unchanged. Records initialize, tool lists (with a flag when a tool's definition changes), tool calls matched to their results, and other requests in both directions. Decision note 0005.
- OpenTelemetry receiver in `pansophical record`: OTLP traces over HTTP (protobuf or JSON) and gRPC on one local port. GenAI spans (OpenTelemetry GenAI conventions, OpenInference, OpenLLMetry) are recorded as model call, tool call, agent and retrieval records, with the whole span stored as a blob. `--no-otel` leaves the app's OTLP settings alone. Decision note 0004.
- `pansophical record [--out DIR] [--key FILE] [--rotate DUR] [--rotate-size SIZE] [--keep DUR] -- CMD`: runs CMD with its OpenAI, Anthropic, OpenAI-compatible and Ollama calls sent through a local proxy (streaming passes through as it arrives), records each call, the tools the model asked for and the tool results sent back, seals the recording when CMD exits and returns CMD's exit code. Credentials are scrubbed before anything is written.
- `pansophical verify [--key FILE] SESSION`: checks the signed chain across all parts and every stored request and response body.
- `pansophical sessions` and `pansophical sessions prune --older-than DUR`.
- Decision note 0003: model proxy, `record` and sessions on disk.
- NOCFort ADR v0.1 (draft): record format specification (`nocfort-adr/SPEC.md`) with the optional `context` field, a non-normative JSON Schema, and 21 published conformance test vectors.
- Go library `nocfort-adr/adr`: chain writer with rotation into parts, gap and seal records; offline verifier that reports edited, deleted, inserted, reordered and cut-off records, wrong signers and format violations; Ed25519 key generation and PEM files. Standard library only.
- `nocfort-adr keygen` and `nocfort-adr verify` commands.
- Repository skeleton: `pansophical version`, CI (lint, tests on Linux, macOS and Windows, govulncheck, secret scanning), release workflow with signed artefacts, SBOMs and provenance, OpenSSF Scorecard, contribution and security policies.
