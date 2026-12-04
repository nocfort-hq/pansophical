# 0010. Hardening: sealing crashed recordings, `--require-record`, chaos tests and the overhead budget

Status: Proposed
Date: 2026-12-04
Amended: 2026-12-04, while building the first pull request: `torn_frame` was a problem, not a warning, and now becomes one; only bytes that are not a complete JSON value count as a torn line.

## Context

Weeks 9-10 of the v0.1 plan ("harden"). Notes 0003 to 0009 built recording, failover, encryption and the report. The plan's failover section still has open rows, and its release gates need numbers we have not measured yet:

| Plan item | Where it stands |
| --- | --- |
| Crash or kill during a session: on the next start, seal the unfinished part with an "ended unexpectedly" record so `verify` still passes and shows where it stopped | Not built. A killed `record` leaves an unsealed chain; `verify` warns `unsealed`. A torn last line in a plain part is reported as a **problem** (bad record), so the recording looks tampered with when it was only cut off |
| Fail-closed option `--require-record` (approved 28 Nov 2026: off by default, an operator choice, not policy) | Not built |
| Chaos tests: kill -9 the recorder, kill -9 the proxy mid-stream, fill the disk, make the disk slow, take the upstream down, rotate during a stream, restart from a crashed session | Only the forwarder kill and crash-loop tests exist (0007) |
| Targets: forwarding adds under 5 ms p99 per call; memory stays capped with the queue full | Not measured |

Writing this note also turned up a bug: after a failed write to a **plain** part (for example a full disk that accepts half a record), the session keeps appending to the same file. The next record lands on the same line as the torn bytes, so one record is lost and `verify` reports a problem. Encrypted parts already handle this (0008 retires the part and starts a new one); plain parts must do the same.

Users: everyone who runs `record`, `proxy` or `mcp`; most of all the platform teams in customer UAT (`CUSTOMER-UAT-GUIDE.md`), where processes get killed by deploys, out-of-memory kills and full volumes.

Non-goals: `doctor` (note 0011, next), release packaging and the outside trial (note 0012), making `record` itself survive `kill -9` (0007 explains why), and any change to what is recorded.

## Decision

### 1. Every session holds a lock while it is open

- When a session starts, Pansophical creates `session.lock` in the session folder and holds an **operating-system lock** on it (`flock` on Linux, macOS and BSD; `LockFileEx` on Windows, from `golang.org/x/sys/windows`, which is already in the module graph). The kernel drops the lock when the process dies, including `kill -9` and out-of-memory kills, so a stale lock can never block anyone.
- The file holds one line: the process ID and the Pansophical version (C1). It is removed after the chain is sealed and the part is closed.
- So a folder with `session.lock` that nobody holds is a recording whose writer died. A folder without it is finished (or older than this note).

### 2. Sealing on the next start

- When `record`, `proxy` or `mcp` start, after the agent or listener is running (never delaying it), a background task looks in the same `--out` folder for crashed sessions: at most the 200 newest session folders, stopping after 2 seconds. For each one it takes the lock (try, never wait; a held lock means someone else is sealing it or it is live) and seals it.
- **Sealing never edits existing bytes.** It reads the chain to its last complete record, then writes a **new part** `part-N+1` that continues the chain:
  1. `adr.chain.part` linking to the last complete record (as rotation does today), declaring the sealer's signing key;
  2. a new event `pansophical.recovered`: `last_seq` (the last complete record), `torn_bytes` (bytes after it that do not form a record, 0 if none), `found` (time), `sealer_version`;
  3. `adr.chain.end` with reason `ended_unexpectedly` (already in the NOCFort ADR spec).
- Then it removes `session.lock`, prints one line (`sealed <name>: ended unexpectedly at <time>`) and writes the automatic report under 0009's rules (full report for plain, summary for encrypted when the key is here, nothing with `--no-report`). The report shows "Ended unexpectedly" in the header and the recovered record in the timeline.
- **Encrypted recordings** can only be sealed where the recording private key is (the sealer must read the last record's hash). On a machine with only the public key (sidecars), Pansophical prints once per session: `<name> ended unexpectedly; seal it where recording.key is: pansophical seal <name>`. It does not store any readable chain state to work around this, because the last record's hash would be a readable fingerprint of encrypted content (the same reason 0009's summary has no content hashes).
- New command **`pansophical seal SESSION`** does the same by hand (`--out`, `--key`, `--decrypt-key`, as `verify`). It refuses a session whose lock is held (still recording) and does nothing to one already sealed (exit 0, says so). A session written without a lock (see Failure modes) needs `--force`, after the user confirms nothing is still writing to it.
- `pansophical sessions` shows such sessions as `ended unexpectedly (not sealed)` until they are sealed.
- The sealer may use a different signing key from the one that wrote the session (a team key, a new machine). That is allowed by the spec (`adr.chain.part` declares its keys); `verify` with trusted keys then needs both, and the report names both signers.

### 3. Torn last lines are a warning, not tampering (NOCFort ADR change)

- Each record is written with one `write` call ending in `\n`. A crash or full disk can still leave a final line without its `\n`.
- **Spec change (`nocfort-adr/SPEC.md` section 6):** a verifier MUST NOT parse a part's final bytes that have no terminating `\n` as a record, and MUST warn `torn_line` with the byte count. Only bytes that are not a complete JSON value count as torn; a complete last record without `\n` stays valid, as section 1 of the spec already allows. The encrypted case, `torn_frame`, becomes a warning the same way (it was a problem until now; an earlier draft of this note wrongly said it already was a warning).
- Why this does not weaken tamper evidence: cutting bytes off the end of a part could already remove whole records, which shows only as `unsealed` or as a broken link to the next part; a torn line removes at most one record in the same way and is reported. A complete line that fails its hash or signature is still a problem. New test vectors: torn final line (warning), torn line followed by a valid sealing part (warning, intact), and a record written straight after torn bytes on the same line (problem: the bug in section 4).
- NOCFort ADR is still unreleased (0.1), so this is a spec edit, not a version bump.

### 4. Plain parts are retired after a failed write (bug fix)

`internal/session` treats a failed write to a plain part like a failed encrypted frame: close that part, and write the next record into a new part that continues the chain. The torn bytes stay at the end of the old part and become a `torn_line` warning. A regression test fills a size-limited writer halfway through a record and checks that the next records verify.

### 5. `--require-record`: stop forwarding when recording is known to be broken

- New flag on `record`, `proxy` and `mcp`. Off by default.
- With it, every new request is checked against one health flag before it is forwarded. The flag is down when: the session cannot write (the last write failed and no new part could be opened), the recorder queue is full (copies would be dropped), the forwarder has lost its pipe to `record`, or a forwarder restart is in progress.
- A request refused this way gets HTTP 503 with `Retry-After: 1` and a JSON error naming Pansophical and the flag (for MCP over stdio: a JSON-RPC error with the same message). It is written as a `pansophical.refused` record when the session can write, and counted in the next gap when it cannot.
- **What it does not promise,** written in the docs and the help text: a request that was already forwarded cannot be called back if its copy is lost afterwards; that loss is still a gap. The flag guarantees that no *new* request goes out while recording is known to be broken.
- The OpenTelemetry receiver is not on the agent's request path and is not affected.

### 6. Chaos tests

All run in CI on every pull request unless marked nightly. Each starts a real `pansophical` binary against the mock upstream (no real keys), drives a test client, then runs `verify` on the result.

| Scenario | How | Expected |
| --- | --- | --- |
| kill -9 the forwarder mid-stream | Existing test, extended to check the gap and that the next call succeeds | Stream breaks, next call works, gap recorded, `verify` intact |
| kill -9 `record` | Kill the supervisor while the agent runs; start `record` again in the same `--out` | Old session sealed `ended_unexpectedly`, `verify` intact with `unsealed` gone |
| kill -9 during a record write | Fault-injecting writer cuts a record in half, then the process is killed | `torn_line` warning, sealed, intact |
| Disk full | Linux job: a 4 MiB tmpfs mounted as `--out` (the runner has sudo); every OS: a size-limited writer | Agent's calls all succeed; gap written once space returns; no torn record inside a part; `--require-record` returns 503 instead |
| Slow disk | Writer that sleeps 200 ms per write | Forwarding latency unchanged within budget; drops counted when the queue fills; memory below the cap |
| Upstream down | Mock upstream closed, then returns 500, then times out | Agent sees exactly what it would see without Pansophical; each recorded as an error |
| Rotation during a stream | `--rotate-size` small enough to rotate mid-stream | Stream intact; chain spans parts; `verify` intact |
| Crashed session found on start | Leave a held-then-released lock and an unsealed chain; start `proxy` | Sealed in the background; listener ready before sealing finishes |
| Seal races | Two processes start together on the same `--out` | Exactly one seals each session; no duplicate `chain.end` |
| Public key only | Encrypted crashed session, no private key | Not sealed; one notice naming `pansophical seal` |

Process-kill tests use `os.Process.Kill` (SIGKILL on Unix, `TerminateProcess` on Windows), so they run on all three CI systems.

### 7. Overhead budget, measured

- A Go benchmark sends 1,000 calls (non-streamed and streamed) directly to the mock upstream and through `record`'s forwarder, and reports added latency at p50, p95 and p99, plus the supervisor's peak memory with the queue held full.
- CI runs it on every pull request and fails above **20 ms p99 added** or **256 MiB peak memory** (shared runners are noisy). The plan's real targets, **5 ms p99** and memory capped at the 0007 queue limits, are checked on a quiet machine before the release (Vignesh's Mac, script in `scripts/bench.sh`), and the numbers go in the release notes.
- A transparency test compares responses byte for byte, headers and status codes included, direct and through the proxy, for 429 with `Retry-After`, 5xx, a cancelled request, a 20 MiB request body and a 10-minute stream (the long stream is nightly).

## Data classification

| Data | Class | Where |
| --- | --- | --- |
| `session.lock`: process ID, Pansophical version | C1 | Session folder, removed when sealed |
| `pansophical.recovered`: last seq, torn byte count, times, version | C1 | Inside the chain (encrypted with the rest when encryption is on) |
| `pansophical.refused`: time, method, host, path without query, reason | C1 | Inside the chain |
| Torn bytes | As the record they belonged to (C2) | Left where they are; never copied, logged or shown in the report |

No new C2 or C3 data. The sealing notice and `sessions` show only names, times and counts.

## Threat model

| Threat | Mitigation |
| --- | --- |
| Someone deletes the end of a recording and calls it a crash | Sealing states the torn byte count and the last complete record in a signed record; deleted whole records still show as a broken link or `unsealed`, exactly as before; the report shows "ended unexpectedly" prominently |
| Someone seals another person's live session | The OS lock is held by the live writer; sealing needs the lock |
| A crafted session folder makes sealing write elsewhere | Sealing writes only inside the session folder, opened with `os.Root`; part and lock names are fixed patterns |
| A malicious or huge session in the folder slows every start | 200 folders and 2 seconds at most, in the background, after the agent is running |
| `--require-record` used to make the agent fail on purpose (denial of service) | It is the operator's own flag on their own agent; off by default |
| Readable chain state left next to an encrypted recording | Not done; public-key-only machines print a notice instead (section 2) |
| A 503 from Pansophical mistaken for the provider's | The body names Pansophical and the flag; it is recorded |

OWASP agentic mapping: none of this touches what the agent sees in normal operation; it protects the integrity and completeness of the evidence (repudiation) and the agent's availability.

## Failure modes

- **Sealing fails** (disk full, unreadable part, wrong key): one warning line, the lock stays unheld, the next start tries again; the agent is never affected.
- **The sealer crashes mid-seal:** it held the lock, so after it dies the session again looks crashed; the half-written new part has no `chain.end`, and the next sealer continues from its last complete record (the same rule applies to the new part).
- **Lock unsupported** (some network file systems): if taking the lock fails at session start, the session runs without one and prints a warning; such sessions are never auto-sealed (they cannot be told apart from live ones), only by `pansophical seal --force` after the user confirms nothing is writing.
- **Clock jumps:** sealing uses the current time for `found`; `verify` already warns when time goes backwards.

## Performance

Lock: one file and one system call per session. Sealing: reads only the last part (plus decrypting it, for encrypted sessions) and writes three records; bounded by the scan limits. `--require-record`: one atomic load per request. No change to the hot path otherwise.

## API and compatibility

- New command `seal`; new flag `--require-record`; new record types `pansophical.recovered` and `pansophical.refused` (the report renders both; older readers show them as "other").
- NOCFort ADR: new warning code `torn_line` and the spec rule in section 3; new test vectors. Existing chains verify as before, except that a torn final line is now a warning instead of a problem.
- Sessions written before this change have no lock file and are never auto-sealed; `pansophical seal` works on them.

## Test plan

- Unit: lock acquire, release and stale detection on all three systems; sealing a plain and an encrypted chain with and without torn bytes; sealing an already-sealed chain (no-op); the failed-write retirement for plain parts; the health flag transitions.
- NOCFort ADR: the three new vectors in `testvectors/manifest.json`; `FuzzVerify` seeded with torn lines.
- Chaos: section 6, as integration tests in `cmd/pansophical` (most) and a Linux-only CI job for the tmpfs disk-full case.
- Command: `seal` exit codes (0 sealed or already sealed, 1 cannot seal, 2 usage or key), `sessions` output, `--require-record` 503 and JSON-RPC error.
- Benchmarks: section 7, with the CI gate.
- Manual (Vignesh, level 1 Mac lab): kill a recorded agent with Activity Monitor's Force Quit, start it again, open the report.

## Alternatives considered

- **Seal in place by truncating the torn bytes.** Simpler files, but Pansophical would be editing evidence after the fact, which is exactly what the format exists to rule out. Rejected.
- **A PID file instead of an OS lock.** PIDs are reused, so a crashed session could look live forever, or a live one could look crashed. Rejected.
- **Seal on exit with a signal handler.** Does nothing for `kill -9` and out-of-memory kills, which are the cases that matter. Kept only as it is today (normal exits seal).
- **A plain "chain head" file so sidecars can seal encrypted sessions without the private key.** Works, but leaves a readable fingerprint of the last record next to the encrypted data. Rejected for now; the notice plus `pansophical seal` covers it.
- **Hard 5 ms gate in CI.** Shared runners vary by more than that, so the test would fail at random. Rejected in favour of a loose CI gate plus a quiet-machine check before release.

## Rollout and rollback

Three pull requests, each under the 400-line guideline where possible:

1. Plain-part retirement (bug fix) and the NOCFort ADR `torn_line` rule with vectors.
2. Session lock, sealing on start, `pansophical seal`, report and `sessions` changes, chaos tests for kill and restart.
3. `--require-record`, disk-full and slow-disk chaos tests, overhead benchmarks with the CI gate.

No feature flag: sealing only touches sessions that are provably dead and only adds files. Rollback is a revert; sealed sessions stay valid because sealing writes ordinary NOCFort ADR records.
