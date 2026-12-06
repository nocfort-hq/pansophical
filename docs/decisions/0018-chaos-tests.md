# 0018. Chaos tests

Status: Accepted
Date: 2026-12-06

## Context

Note 0010 built the first chaos tests (killed forwarder, killed proxy, full and slow disk). P4 of the test-gap plan (6 Dec 2026) asked for the rest: a provider whose network drops or that is slow, wall clock jumps forwards and back, an out-of-memory kill, and kills during sealing and during key rotation. Each must end with `verify` passing, and with the agent seeing what it would have seen without Pansophical. The maintainer approved starting P4 and P5 on 6 Dec 2026.

Users: operators whose processes get killed by deploys and memory limits; the maintainer, who must be able to say what a kill costs.

Non-goals: making `record` survive `kill -9` (0007), recording what was queued when a kill came (impossible without writing before answering, which would hold the agent back), anything in the recorded format.

## Decision

Add the tests below, fix what they found, and document what is left. Everything runs in the normal test job except the container out-of-memory kill, which needs Docker and has its own workflow.

| Fault | How | Pass means |
| --- | --- | --- |
| Provider resets, cuts a stream off, stalls then drops, answers slowly, sends bytes that are not JSON, errors then recovers, or is down | `TestProviderFaults`, `TestProviderDown` (`cmd/pansophical/chaos_provider_test.go`): a misbehaving local provider, each fault called directly and through the proxy | Same status and bytes as direct (a 502 where direct has no answer); each call recorded once with its error and latency; the recording verifies and is sealed |
| Wall clock jumps | `TestClockJumps`, `TestRotationResumesAfterClockCorrection` (`internal/recorder/clock_test.go`): +1 year, +30 years, back to the start, 48 hours before the session began, 1970, forward again, with a gap in the middle and time-based rotation on | Intact and sealed, every call recorded or counted as dropped, `time_backwards` warning shown, parts neither one per record nor stuck |
| Kill at a random moment under load | `TestKillUnderLoad`: 12 `kill -9` rounds at reproducible times against a proxy with 6 clients; saturated and realistic (about 150 calls a second) | Every dead session is sealed on the next start; every recording verifies; no recording holds more calls than were answered; realistic load loses at most 25 calls per kill |
| Kill the sealer | `TestSealerKilledAtEachStep`, `TestKillDuringSealAtEveryOffset`, `TestKillAfterSealBeforeUnlock` | Whatever a kill leaves behind verifies without a problem; sealing again finishes; no half part under a final name |
| Kill during key rotation | `TestKillDuringKeyRotation`: the key folder in each state a kill can leave | The old recording stays readable; recording works; running the rotation again completes it with no leftovers |
| Out-of-memory kill of the image | `.github/workflows/chaos.yml`: container with a 96 MiB limit and no swap, 24 clients sending 4 MiB bodies; a check that the kernel did kill it (`OOMKilled`), then a restart that seals, then `verify` on the host | OOMKilled is true; the session is sealed as ended unexpectedly and verifies |

### What the tests found, and the fixes

1. **A killed sealer left a part that looked like tampering.** Sealing wrote its part directly under its final name. A kill in its header or first records left a part `verify` reports as `bad_frame` (a problem), and sealing again added another part after it without repairing it. The sealer now writes `part-N.jsonl[.enc].sealing`, syncs it and renames it into place, so a kill leaves either nothing or a whole part. A leftover temporary file from a dead sealer is replaced.
2. **A killed key rotation could not be finished.** `keygen --rotate` moves the old private key aside, then the old public key, then writes the new pair. A kill after the first move left no `recording.key` but the old `recording.pub`, so running it again failed ("no recording key to rotate") and plain `keygen` failed on the leftover public key. Key files were also written in place, so a kill could leave a torn `recording.key`. Key files are now written to `.tmp` and renamed (never replacing an existing key), the rotation resumes from any of its states, and a private key missing its public copy gets it back on the next start.
3. **A stream cut off by the provider was recorded as "client went away during the response".** The reverse proxy aborts the handler the same way in both cases, and the proxy blamed the client. If the capture holds the provider's read error, that error is recorded.
4. **Time-based rotation could stall after a clock correction.** With a clock that ran years ahead and was then corrected, rotation waited for the clock to reach the old future. With `time.Now` the monotonic reading already prevented this; a clock without one did not. The session now counts from the corrected time.

### What the tests measured, and what stays true

- **Throughput limit in calls, not bytes:** every record is signed twice, and one session records about 200 model calls a second on a 4-core machine; faster senders have their copies dropped and marked as a gap, as 0017 found for bytes. Now in `docs/compatibility.md`.
- **A kill loses what is still queued, unmarked.** The gap record would be written by the process that died. At 150 calls a second 12 kills lost 8 answered calls; with a sender far faster than the recorder most of the queue is lost. The sealed record says the recording ended unexpectedly after record N. This is the price of never holding the agent back and is documented. `--require-record` remains the option for operators who prefer refusing calls to losing them.
- An out-of-memory kill under the cgroup limit happened within two seconds of traffic with the default queue size. Operators who set a container memory limit below `--queue-memory` (512 MiB by default) will be killed rather than drop copies. `docs/sidecar.md` now says to set `--queue-memory` well below the container limit.

## Data, threat model and failure modes

- Fake keys and synthetic data only; the container job uses loopback and a scripted provider.
- The temporary key file holds a private key for a moment before it is renamed; it has mode 0600 like the final file, and a leftover from a kill is replaced the next time a key is written. It is never used until renamed.
- The new `.sealing` and `.tmp` names do not match the part or key file names, so no reader treats them as data.
- Failure mode of the fixes: a rename that fails (a full disk, a read-only folder) leaves the old state and returns an error, as before.

## Test plan and rollback

All of the above; the out-of-memory flow was also run here against a memory-limited cgroup (killed in under two seconds, next start sealed it, `verify` passed) before it went into CI. The container step runs for the first time in this pull request's CI. Rollback: revert; no recorded format changed.
