# 0014. Conformance suite: the recording must equal what the agent did

Status: Accepted
Date: 2026-12-06

## Context

Until now Pansophical was checked by Go unit and end-to-end tests that use hand-made HTTP mocks, and by a manual lab run on one Mac with a 7B local model. The 5 Dec review of that lab (the testing-approach report) found that the lab proves the recording is complete for seven app shapes on one machine, and nothing else: no real SDK versions, no automatic comparison against an answer key, nothing on Windows or in CI. Pansophical has no rules and blocks nothing, so the one question every test must answer is: **does the recording match exactly what happened?**

Users: the maintainer before every release, contributors on every pull request, and the outside trial (0013), which needs a known-good baseline to compare a customer's environment against.

Non-goals (later pull requests of the same plan): load, soak and platform runs (P3), chaos tests on the provider side (P4), provider and SDK version matrix and the release model check (P2), security self-review (P5). Real model providers in CI (declined 5 Dec). Field-level PII masking (moved to Tyrant).

## Decision

### 1. One scripted model, in Go

`conformance/scripted` is an HTTP handler that is **not a model**. It replays a fixed script (tool calls, then a final answer) in the OpenAI Chat Completions, OpenAI Responses and Anthropic Messages wire formats, streamed or not. Streams split tool arguments across chunks the way real providers do. The standard script has two parallel tool calls (one with non-ASCII arguments), a call to a tool that fails, and a final answer. Same script, same traffic, every run. It also offers `FailFirst`, which makes the first N requests answer 429, to prove retries.

### 2. Fixture agents on the official SDKs

Each fixture is a minimal tool loop on an SDK as users run it. The **fixture itself appends every tool it runs to a log file** (`$CONFORMANCE_TOOL_LOG`). That log is the answer key, written by the code under test's counterpart, not by Pansophical.

| Fixture | SDK | Covers |
| --- | --- | --- |
| `python/agent.py` | `openai` | Chat Completions and Responses, each streamed and not |
| `python/agent.py` | `anthropic` | Messages, streamed and not |
| `node/agent.mjs` | `openai` (Node) | Chat Completions, streamed and not |
| `java/` | LangChain4j on OpenAI | A framework that hides call ids |
| `python/mcp_fixture.py` | `mcp` | stdio and Streamable HTTP, through `pansophical mcp` |
| `python/otel_spans.py` | OpenTelemetry SDK | OTLP/HTTP intake of GenAI spans |

### 3. The check

`go test ./conformance/` builds the binary, runs each fixture under `pansophical record` (or `mcp`) pointed at the scripted model, then compares:

- the recorded tool requests (name, canonical-JSON arguments, order, call id) with the fixture's log, equal;
- every tool result recorded exactly once;
- recorded model calls with requests the scripted model served (a retried request counts: failed attempts are recorded, not hidden);
- MCP: `initialize` once, `tools/list` once, each `tools/call` with its name and error flag, in order;
- OpenTelemetry: the record types and each tool span's arguments hash;
- `verify` passes and the session is sealed; one run uses the default encrypted recording and reads it back with the recording key.

A self-test proves the comparison can fail: a missing, extra, reordered, renamed or changed call and a missing or doubled result are each reported.

### 4. Where it runs

A new `conformance` CI job on Linux, macOS and Windows, using the Python, Node, Java and Maven that GitHub's runner images carry (no new third-party actions). Python packages are pinned in `requirements.txt` and Node's in `package-lock.json`; Dependabot watches both and the pom. With `CONFORMANCE_REQUIRE=1` (set in CI) a missing toolchain fails the test; without it, as in a contributor's `go test ./...`, it skips with the reason.

### 5. A bug it found, fixed in the same pull request

`pansophical mcp --http URL` forwarded the client's request to `URL` plus a trailing slash (`/mcp` became `/mcp/`), because the proxy turned an empty path into `/` and Go's `SetURL` joined the two. Servers that serve `/mcp` only (the official MCP Python SDK's FastMCP, for one) answer `/mcp/` with a redirect to their own address, which sends the client around the recorder. The proxy now sends the upstream's URL as written when the client uses the proxy's own URL as the endpoint. Regression test in `internal/proxy`. A related limit stays: a redirect from the upstream with an absolute `Location` still points past the proxy; it is recorded as a 3xx, and left for a follow-up (rewriting `Location` needs a decision of its own).

## Consequences

- Every pull request is now checked against an answer key on three operating systems, on real SDK code, instead of by one manual run.
- Fixtures are test code: they carry no real credentials (`conformance` is the placeholder key), no real provider calls and only synthetic data. They live in the repository, unlike the local lab, which never goes in a pull request.
- The CI job adds a few minutes per pull request; Python packages are downloaded each run.
- Transitive Python dependencies are not hash-pinned (only the direct ones are). Accepted for test-only code; revisit with the supply-chain review (P5).

## Threat model (test code only)

Fixtures run in CI with `contents: read` and no secrets. A compromised fixture dependency could run code in CI; mitigated by pinned direct versions, Dependabot review, no secrets in the job, and `persist-credentials: false`. The scripted model listens on loopback only. No data leaves the runner except package downloads.

## Failure modes

A toolchain missing in CI fails the job (`CONFORMANCE_REQUIRE`), never skips silently. A flaky port or timeout in a fixture fails one subtest with the fixture's output in the message.

## Test plan

The suite is the test plan. Added with it: `TestComparerCatchesDifferences`, `TestComparerWithoutCallIDs` and the proxy regression test `TestSecretOnlyPathReachesUpstreamAsWritten`.

## Alternatives considered

- **Reuse the lab agents in CI.** Rejected: the lab is local only by decision (it carries test data meant for people to read and run), and its agents depend on local models.
- **Hand-written HTTP mocks instead of SDKs.** That is what existed; it cannot catch what a real SDK sends (headers, retries, stream framing, SDK version changes).
- **Record and compare against checked-in golden recordings.** Brittle: signatures, ids and timestamps change per run. Comparing against the fixture's own log keeps the answer key independent of Pansophical.
- **A Python-only test harness.** Rejected: a Go harness fits the repo's tooling and runs on every OS the same way.

## Rollout and rollback

Merge, watch the three-OS job across a few pull requests, then make `conformance` a required check. Rollback: remove the job (the Go tests skip without toolchains).
