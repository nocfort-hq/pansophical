# Decision notes

Numbered, immutable records of architecture and design decisions. To change a decision, add a new note that supersedes the old one and mark the old one "Superseded by NNNN"; do not rewrite history.

These are called decision notes, not ADRs, because in this project "ADR" means the NOCFort ADR agent decision record format.

| # | Title | Status |
| --- | --- | --- |
| [0001](0001-language-and-repository-layout.md) | Go, one repository, and where decisions live | Accepted |
| [0002](0002-nocfort-adr-record-format.md) | NOCFort ADR v0.1: record format, hash chain, signatures and verifier | Accepted |
| [0003](0003-model-proxy-and-record.md) | Model proxy, `pansophical record`, sessions on disk | Accepted |
| [0004](0004-opentelemetry-receiver.md) | OpenTelemetry receiver (OTLP over HTTP and gRPC) in `pansophical record` | Proposed |
| [0005](0005-mcp-proxy.md) | MCP proxy: `pansophical mcp` for stdio and HTTP servers | Proposed |
| [0006](0006-sidecar-proxy-env-and-identity.md) | Sidecar proxy (`pansophical proxy`), `pansophical env`, and identity reported by the app | Proposed |
| [0007](0007-record-supervisor-and-failover.md) | `record` as a supervisor: the forwarder in its own process, restarted on failure | Proposed |
| [0008](0008-post-quantum-signatures-and-encryption-at-rest.md) | Post-quantum signatures (hybrid Ed25519 + ML-DSA) and encryption at rest | Accepted |
| [0009](0009-html-report.md) | The HTML report: `pansophical report` and a reusable renderer | Accepted |
| [0010](0010-hardening-crash-sealing-and-chaos-tests.md) | Hardening: sealing crashed recordings, `--require-record`, chaos tests and the overhead budget | Proposed |
| [0011](0011-doctor.md) | `pansophical doctor`: can this app be recorded, and what one change makes it so | Accepted |
| [0012](0012-v0.2-interception-providers-collect-export.md) | v0.2: HTTPS interception, more providers, `collect`, export, and the gaps found in review | Accepted (gaps); rest moved to NOCFort Tyrant |
| [0013](0013-open-source-release-installer-and-outside-trial.md) | Open-source release, one-line installer and the outside trial | Accepted |
| [0014](0014-conformance-suite.md) | Conformance suite: fixture agents on the official SDKs, checked against their own tool logs on three operating systems | Accepted |
| [0015](0015-provider-matrix-and-release-model-check.md) | Provider and SDK matrix, Azure OpenAI and LiteLLM, the weekly job, the release model check and the "Supported and tested" table | Accepted; LiteLLM placement superseded by 0016 |
| [0016](0016-litellm-in-the-pull-request-job.md) | LiteLLM in the pull request job | Accepted |
| [0017](0017-load-soak-and-platform-runs.md) | Load, soak and platform runs: what is measured, where each runs, and what a dropped copy means | Accepted |
| [0018](0018-chaos-tests.md) | Chaos tests: provider faults, clock jumps, kills under load, kills during sealing and key rotation, out-of-memory kill | Accepted |
| [0019](0019-security-self-review.md) | Security self-review (ASVS level 2), OSV-Scanner and Semgrep in CI, dot-segment paths refused | Accepted |
| [0020](0020-token-honesty.md) | Token counts as reported, cached and reasoning tokens kept apart, OpenTelemetry conventions version | Accepted |
| [0021](0021-pre-release-checks-from-the-competitor-review.md) | Pre-release checks from the competitor review: client-stops test, redaction leak fuzz, OpenTelemetry checks, two docs pages, maintenance promise | Accepted |
| [0022](0022-adr-0.2-decision-result-links-reproducibility-erasure.md) | NOCFort ADR 0.2 proposal: decision and result links, delegation, reproducibility fields, erasure marker | Proposed |
| [0023](0023-multi-tenant-saas-conformance-fixture.md) | Multi-tenant SaaS conformance fixture: per-tenant attribution, cross-tenant and unattributed calls, approvals, secrets and card redaction | Accepted |

## Template

```markdown
# NNNN. Title

Status: Proposed | Accepted | Superseded by NNNN
Date: YYYY-MM-DD

## Context
## Decision
## Consequences
## Alternatives considered
```

Feature design notes also cover: users, scope and non-goals, data flow and trust boundaries, data classification (C0-C3), threat model, failure modes, performance budget, test plan, and rollback.
