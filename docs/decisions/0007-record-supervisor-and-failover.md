# 0007. `record` as a supervisor: the forwarder in its own process, restarted on failure

Status: Proposed
Date: 2026-12-03

## Context

Group 2 of the v0.1 plan, "Failover". The plan's rule is that Pansophical must never be the reason an agent stops working. Today (0003) `record` forwards model calls, parses and writes records, and receives OpenTelemetry traces in one process. A recorder panic is already recovered and becomes a gap, and a full disk is already survived. But anything that ends the process (an out-of-memory kill, a Go fatal error such as a concurrent map write, `kill -9`) also ends forwarding, and the agent's model calls fail until it is restarted without Pansophical.

The plan's failover table asks for:

| What fails | What Pansophical does | What the agent sees |
| --- | --- | --- |
| The recorder (bug, panic, slow disk) | Forwarder and recorder are separate; copies go through a bounded queue and are dropped and counted when it is full | Nothing |
| The proxy process, in `record` mode | `record` is a supervisor: the proxy runs as its own child process and is restarted on the same port within about a second | Calls in that second fail and are retried by the SDK; a stream in progress breaks |
| The proxy, in `proxy` (sidecar) mode | The platform restarts it, using `/healthz` (0006) | Same |
| Crash or kill during a session | On the next start, seal the unfinished part with an "ended unexpectedly" record | Nothing |

This note covers the first two rows. The sidecar row is done in 0006. Sealing a crashed session on the next start, and the chaos tests (kill -9, full disk, slow disk, upstream down, rotation during a stream), are the hardening weeks (9-10) and get their own note.

Users: the same as 0003. Non-goals: making the recorder itself survive `kill -9` (it is the supervisor; see "What still stops forwarding").

## Decision

### Processes

```
pansophical record                         (supervisor: session, recorder, OTLP receiver)
 ├── pansophical forward  (internal)       (forwarder: the model proxy listeners)
 └── the agent
```

- `record` starts a **forwarder** child, the same binary with the internal subcommand `forward` (not in the usage text; it refuses to run unless started by `record`, see below). The forwarder runs only the reverse proxies from 0003: no parsing, no disk writes, no signing.
- `record` keeps the session, the recorder and the OpenTelemetry receiver. The receiver is off the agent's request path (exporters retry or drop on their own), so it does not need its own process.
- The forwarder sends a copy of each finished exchange to `record` over a pipe (its stdout), encoded with `encoding/gob`. It also sends a small frame when a request starts, so `record` knows how many requests were in flight if the forwarder dies.
- The forwarder never waits on `record`: copies go into a bounded queue (64 frames) drained by one writer goroutine. When the queue is full, the copy is dropped and counted, and the count is sent in the next frame that fits; `record` writes it as a gap. When the pipe is broken (`record` is gone), copies are discarded and forwarding goes on until the forwarder is stopped.
- Configuration (the path secret, upstream URLs, capture size) goes to the forwarder on its stdin as one JSON object. `record` then keeps stdin open; when it closes (`record` finished, or died), the forwarder stops accepting, lets requests in flight finish for up to 5 seconds and exits. A forwarder started by hand has no configuration on stdin and exits with a usage error.
- The forwarder ignores SIGINT, SIGTERM and SIGHUP. Ctrl-C in a terminal reaches every process in the foreground group; the agent decides what to do with it (0003), and the forwarder must keep serving until the agent has exited and `record` closes its stdin.

### Same port across restarts

- **Linux and macOS:** `record` opens the listening sockets (main and Ollama) itself and passes them to the forwarder as inherited file descriptors. `record` keeps its copy open, so the port is never released: while a new forwarder starts, new connections wait in the socket's accept queue instead of failing, and no other local process can take the port.
- **Windows:** sockets cannot be passed this way, so `record` picks free ports at start and the forwarder binds them. On a restart the new forwarder binds the same ports again, retrying for up to 2 seconds. Connections during that window are refused, and in principle another local process could take the port in that window; the threat model lists it.

### Restart

- When the forwarder exits while the agent is still running, `record` starts a new one at once, writes an `adr.gap` record for the requests that were in flight (reason `forwarder restarted: <exit status>`), and prints one warning line.
- If a forwarder dies within 1 second of starting, the next start waits 100 ms, doubling up to 5 seconds. A forwarder that has run for 30 seconds resets the delay. There is no limit on restarts: the agent must not be stopped, and calls during a backoff fail exactly as they would with the provider down.
- `process_start` gains `forwarder_pid`; `process_exit` gains `forwarder_restarts`.
- At the first start `record` waits for the forwarder's ready frame (up to 10 seconds) before starting the agent, so the agent's first call never races the forwarder. If it never becomes ready, `record` exits with code 2 before the agent starts and says why.

### Recorder memory

The supervisor must stay up, so its memory is bounded by bytes as well as by count: the recorder queue holds at most 1,024 exchanges and at most 512 MiB of copied model-call bodies (span batches are already capped at 16 MiB each by 0004). Beyond either, copies are dropped and counted as now. Without the byte cap, 1,024 queued 32 MiB bodies could reach 64 GiB and get the supervisor killed.

### What still stops forwarding

If `record` itself is killed, the forwarder's stdin closes and it stops after draining, and the agent's calls fail from then on. The supervisor does no forwarding, recovers recorder panics, and has bounded memory, so this is the least likely failure; the documented rollback (remove the wrapper) covers it. Keeping the forwarder alive without its supervisor would need it to watch the agent process itself, which is platform-specific; revisit if the chaos tests show it matters.

## Data classification

No new data. The frames on the pipe carry the same exchange copies as the in-process queue did (C2 bodies, headers before scrubbing). The pipe is private to the two processes. Nothing new is written.

## Threat model

| Threat | Mitigation |
| --- | --- |
| Another local process takes the port while the forwarder restarts and receives API keys | Linux and macOS: the supervisor never releases the socket. Windows: a window of up to 2 seconds per restart; documented; restarts are rare and written to the recording |
| Someone runs `pansophical forward` by hand to get an open relay | It needs the configuration on stdin and inherited sockets or explicit ports from `record`; it listens on 127.0.0.1 only and keeps the path secret from 0003 |
| A crash loop burns CPU | Backoff up to 5 seconds |
| Hostile frames on the pipe | Only the forwarder (the same binary, started by `record`) can write to it; gob decoding errors end the read, and `record` restarts the forwarder |
| Supervisor out of memory | Byte cap on the recorder queue |

## Failure modes

- Forwarder crashes or is killed mid-stream: that stream breaks; the agent's SDK sees a connection error and usually retries; on Linux and macOS new requests wait in the accept queue and are served by the new forwarder within about 100 ms; a gap records the requests that were in flight.
- Forwarder hangs (stops accepting but does not exit): not detected in v0.1. The hardening weeks add a liveness check from the supervisor.
- `record` killed: see "What still stops forwarding". The unsealed session is sealed on the next start (hardening weeks).
- Pipe full because the supervisor is slow: the forwarder drops copies and counts them; forwarding is unaffected.

## Performance

The extra cost per exchange is one gob encode and decode and a pipe write of the copied bodies, off the request path (after the reply has been sent, as before). Target: forwarding adds under 5 ms p99 per call (plan). Measured with `BenchmarkFrames` (1 KiB request and response, encode, pipe and decode): about 9 µs per exchange on a 4-core cloud machine, after the reply has already reached the agent. Forwarding itself is the same reverse proxy as before, now in another process; the p99 target is checked in the hardening weeks.

## Test plan

- Supervisor component test using the test binary as the forwarder: requests pass through; kill -9 the forwarder; the next requests succeed after the restart; the recording has both exchanges and one gap; `verify` is clean. On Linux and macOS, a request sent while the forwarder is down is served, not refused.
- Crash loop: a forwarder that exits at once is restarted with growing delays, and `record` still ends when the agent ends.
- The forwarder exits when its stdin closes; it ignores SIGINT; it refuses to run without configuration.
- Dropped copies in the forwarder become a gap in the recording.
- Recorder byte cap: large bodies beyond 512 MiB queued are dropped and counted.
- The existing `record` end-to-end test runs unchanged through the forwarder (byte-for-byte pass-through, records, exit code).
- Windows: the same tests through the rebinding path in CI.

## Alternatives considered

- **Keep one process, rely on recovered panics:** no protection against the process ending, which is what the plan's table is about.
- **Forwarder as the parent, recorder as the child:** the forwarder would also have to supervise the agent and handle signals, which puts more code in the process that must not fail.
- **Restart the forwarder as a goroutine:** a goroutine cannot be killed or isolated; fatal errors still end the process.
- **Pass sockets on Windows too (`WSADuplicateSocket`):** possible, but needs Windows-specific system calls and tests; rebinding is enough for v0.1.
- **Shared memory or a socket instead of a pipe for copies:** a pipe is portable and is closed by the operating system when either side dies, which is the signal both sides need.

## Rollout and rollback

Internal change to `record`; its flags, variables and recordings stay the same, except two new fields in `process_start` and `process_exit` and restart gaps. Rollback: revert the PR, which restores the in-process forwarder.
