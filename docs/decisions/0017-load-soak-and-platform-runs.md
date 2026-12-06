# 0017. Load, soak and platform runs

Status: Accepted
Date: 2026-12-06

## Context

The conformance suite (0014, 0015) proves a recording is complete for one session. It does not show what happens with many sessions at once, a very large session, hours of traffic, or on systems other than the three in the pull request job. The maintainer approved closing these gaps (P3 of the test-gap plan) on 6 Dec 2026, with the 24-hour soak run on his own Mac.

Users: maintainers before a release; operators deciding whether to put the recorder in front of busy agents.

Non-goals: benchmarking providers; proving anything about Windows memory; chaos and fault injection (P4).

## Decision

1. **Harness** in `conformance/load/`. A client process makes model and tool calls against its own scripted model that loops a short script, under `pansophical record`. The client writes its own counts; the test compares them with the recording (model calls, tool calls, results), runs `verify`, and samples the memory and open files of the whole process tree. A direct run of the same client first gives the baseline latency.
2. **Tests:** `TestLoad` (concurrent sessions), `TestBigSession` (bytes sent, paced), `TestSoak` (time-boxed, writes `soak.csv`), `TestLifecycle` (verify, report full and redacted, index, decrypt after load), plus two tests that prove the checks can fail (`TestCheckCatchesALostCall`, `TestPlateauCatchesGrowth`). A run passes only if every call is recorded, the recording is intact and sealed, the added p99 stays under a ceiling, and memory and open files plateau (late median at most 50% plus 20 MiB above the early median; open files grow by at most 5).
3. **Where each runs.** Short load (8 sessions) in the normal test run. Weekly `Soak` workflow, Saturdays: 50 sessions by 200 turns and a 1 GiB session; a 5-hour soak; a 2-hour stream. The 24-hour soak runs by hand on the maintainer's Mac with `scripts/soak.sh` before each release, because a GitHub-hosted job cannot run that long.
4. **Pacing.** Big and soak tests send at a fixed rate (2 turns per second with 2 MiB bodies). The recorder never holds up the agent, so an unpaced sender is faster than the writer, the queue grows and copies are dropped.
5. **Platforms.** Linux Arm64 (`ubuntu-24.04-arm`) joins the `test` and `conformance` matrices. The release check starts the container image with the proxy on a mounted volume, sends 20 requests with a fake key, stops it, then verifies and decrypts the recording with the host binary and asserts 20 model calls and that the key is absent. `install.ps1` and the Scoop manifest were already installed on a clean Windows runner by the release check.
6. LiteLLM on the pull request job, Linux only (0016) is delivered in the same change.

## Measured (4-core Linux sandbox, stand-in model)

- Paced 8 to 16 MiB/s of request bodies: memory about 75 to 80 MiB. About 32 MiB/s: about 300 MiB. Unpaced about 66 MiB/s: memory climbs towards the 512 MiB queue cap, then copies are dropped and pansophical prints "N model call(s) or span(s) could not be recorded (marked as a gap in the recording)".
- 60-second soak: no growth in memory or open files.

The drop is the designed behaviour (the agent is never blocked), not a bug. It is stated in `docs/compatibility.md`. Operators with bursty agents can raise `--queue-memory`.

## Data, threat model and failure modes

- Synthetic data and fake keys only; no network beyond loopback; the container check asserts the key never reaches the plain copy.
- Cost: weekly workflow minutes (about 6 hours of runner time a week at most). It runs on `main` only, with read-only permissions and no secrets.
- A flaky soak must not block unrelated pull requests, so the heavy jobs are weekly and manual, not in the pull request job. The release checklist makes the maintainer look at them.
- Windows: open files and memory are not sampled; the lifecycle and recording checks still run.

## Alternatives considered

- Unpaced big session as the pass criterion: rejected, it tests the queue limit, which is documented, not completeness.
- 24-hour soak on GitHub: rejected, job limit is 6 hours on hosted runners.
- Soak on every pull request: rejected, too slow and too noisy.

## Test plan

`go test ./conformance/load/` passes locally; CI shows the Arm64 legs and the container step green on the pull request; the first weekly run is triggered by hand after merge and its summary is read. Rollback: delete `soak.yml` and the container step; nothing in the product changes.
