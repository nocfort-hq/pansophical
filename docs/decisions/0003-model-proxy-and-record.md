# 0003. Model proxy, `pansophical record`, sessions on disk

Status: Accepted (Vignesh, 2026-12-03)
Date: 2026-12-03

## Context

Weeks 3-4 of the v0.1 plan. A user must be able to run `pansophical record -- python agent.py` and get a signed recording of every model call the agent made, with no code change, for apps that use the official OpenAI or Anthropic SDKs, OpenAI-compatible clients (DeepSeek, vLLM, LiteLLM) or the native Ollama API (PRD 9; capture decisions of 30 Nov 2026). OpenTelemetry, MCP, the sidecar mode and the supervisor follow in weeks 5-6 (gRPC included, decided 3 Dec 2026).

Users: platform and security teams evaluating an agent, and AI-as-feature SaaS engineers preparing a security review (plan section 1).

## Decision

### Commands in this step

| Command | Does |
| --- | --- |
| `pansophical record [--out DIR] [--key FILE] [--rotate DUR] [--rotate-size SIZE] [--keep DUR] -- CMD [ARGS]` | Starts CMD with its model SDKs pointed at a local proxy, records every call, seals the session when CMD exits, returns CMD's exit code |
| `pansophical verify [--key FILE] SESSION` | Verifies the NOCFort ADR chain across all parts and every referenced blob |
| `pansophical sessions [--out DIR]` / `sessions prune --older-than DUR` | Lists or deletes local sessions |

Subcommands use the standard library `flag` package, not cobra: one fewer dependency, and the CLI is small.

### How the agent is reached

`record` starts listeners on `127.0.0.1` (random free ports) and sets, for the child process only:

| Variable | Value | Upstream used |
| --- | --- | --- |
| `OPENAI_BASE_URL` | `http://127.0.0.1:P/<secret>/openai` | the user's own `OPENAI_BASE_URL` if set (DeepSeek, vLLM, Ollama's OpenAI endpoint...), else `https://api.openai.com/v1` |
| `ANTHROPIC_BASE_URL` | `http://127.0.0.1:P/<secret>/anthropic` | the user's `ANTHROPIC_BASE_URL`, else `https://api.anthropic.com` |
| `OLLAMA_HOST` | `127.0.0.1:Q` (own port) | the user's `OLLAMA_HOST`, else `127.0.0.1:11434` |

The secret is 128 random bits in the path. It stops other local processes from using the proxy as a relay into the recording. Ollama gets its own port without a path secret, because Ollama clients drop the path from `OLLAMA_HOST`; that listener only forwards to the Ollama upstream.

### Proxy: traffic first, recording second

- `httputil.ReverseProxy` with immediate flushing (`FlushInterval: -1`), so streamed tokens reach the agent as they arrive.
- Request and response bodies are teed into bounded buffers (32 MiB each; beyond that the copy is marked truncated, forwarding continues). The agent always gets the original bytes; the proxy never parses before forwarding.
- When the body has been forwarded, the copy goes to the recorder through a bounded queue (1,024 exchanges). If the queue is full the copy is dropped and counted, and the recorder writes an `adr.gap` record. Forwarding never waits on the recorder.
- Upstream errors pass through unchanged and are recorded as errors.
- Only the path secret is removed before forwarding; headers, including the user's API key, go to the upstream unchanged.

### What is recorded

Events are NOCFort ADR records with the `pansophical.` prefix, `decision.outcome = "observed"` and `actor.verified = false`:

| Type | From | Key fields |
| --- | --- | --- |
| `pansophical.process_start` | `record` | command (scrubbed), proxy addresses, upstreams |
| `pansophical.model_call` | each exchange | provider, API, model, stream, HTTP status, latency, input/output tokens, tool names offered, finish reason, request and response blobs, `traceparent` |
| `pansophical.tool_requested` | a model response asking for a tool | tool call ID, tool name, arguments (scrubbed) and their hash |
| `pansophical.tool_result` | the next request carrying the tool's output | tool call ID, content hash and size |
| `pansophical.process_exit` | `record` | exit code, duration |

Tool calls are rebuilt from the model traffic, including tool-call fragments spread over streamed chunks. Because the whole conversation is resent on every request, each tool result is recorded once, the first time its ID is seen.

Parsed formats: OpenAI Chat Completions and Responses (and compatible APIs), Anthropic Messages, Ollama `/api/chat` and `/api/generate`. Anything else (embeddings, unknown paths, other providers behind a compatible URL) is still forwarded and recorded as a `model_call` with blobs and `api = "unknown"`.

### Sessions on disk

```
<out>/<YYYYMMDD-HHMMSS>-<8 hex>/
  part-0001.jsonl      NOCFort ADR chain, part 1
  part-0002.jsonl      after rotation
  blobs/<sha256>.gz    request/response bodies, gzip, named by SHA-256 of the raw bytes
```

- Default `<out>` is `~/.pansophical/sessions`; `--out` or `PANSOPHICAL_OUT` override it. `record` checks the folder is writable before starting the child.
- Blobs use gzip from the standard library instead of zstd, to avoid a dependency. The record holds the hash of the uncompressed bytes, so the compression can change later without breaking verification.
- `--rotate 1h` and `--rotate-size 100MB` start a new part with `adr.chain.part`; `verify` checks the whole chain. `--keep 14d` deletes sessions older than that when `record` starts.
- Keys: on first use `record` creates `~/.pansophical/keys/default.key` (0600) and `default.pub`; `--key` uses your own. `verify` uses `default.pub` unless `--key` is given.

### Credentials and secrets

Before anything is written, a scrubber removes authentication headers (`Authorization`, `x-api-key`, `api-key`, `cookie`, `proxy-authorization`, `x-goog-api-key` and similar) and replaces known secret patterns in bodies, arguments and the command line (`sk-...`, `sk-ant-...`, bearer tokens, AWS access keys, GitHub and Slack tokens, private key blocks) with `[REDACTED:<kind>]`. A test sends known fake keys through the proxy and asserts they appear in no file in the session.

### Implementation details (decided while building)

- **Bodies on disk.** Gzip or deflate response bodies are decompressed before parsing and storage (other encodings are stored as sent). Stored bodies pass through the scrubber first, so a blob's hash is the hash of the scrubbed, decompressed bytes.
- **No write buffering.** Each record is one `Write` to the part file. If a write fails (disk full), the chain does not advance, and the lost calls are written as one `adr.gap` once writing works again.
- **Client gone mid-stream.** The exchange is still recorded, with the error, before the proxy unwinds.
- **Ollama tool IDs.** Ollama sends no tool-call IDs, so Pansophical makes them from the call's position, name and arguments (`ollama:<hash>`). Tool results get IDs from their position in the conversation, which stay the same when the conversation is resent, so each result is still recorded once. Ollama results cannot be linked to the request by ID.
- **Signals.** On macOS and Linux, SIGTERM, SIGHUP and SIGQUIT are passed to the child. SIGINT is not resent, because Ctrl-C in a terminal already reaches the child through its process group. A child killed by a signal gives exit code 128 + signal, as in shells. On Windows the console delivers Ctrl-C to the child.
- **Exit codes.** `record` returns the child's code, 127 if the command could not start, and 2 for its own usage errors. `verify` uses the NOCFort ADR codes: 0 clean, 1 changed or damaged (including a bad blob), 2 usage, 3 warnings.
- **Sizes.** `--rotate-size` units are powers of 1024 (100MB = 100 MiB). `--keep` and `prune --older-than` accept `d` for days.
- **Measured overhead.** Benchmark against a local mock upstream: about 0.15 ms added to the first streamed byte (well under the 5 ms target).

## Data classification

| Data | Class | Where | Rule |
| --- | --- | --- | --- |
| Model, tokens, latency, status, tool names | C1 | record | Always |
| Prompts, completions, tool arguments and results | C2 | blobs and record bodies, local only | Kept by default: the user owns the machine and the point is to see what happened (plan, "Data handling defaults"). `report --redact` (weeks 7-8) makes a shareable copy |
| API keys and other credentials | C3 | never written | Stripped by the scrubber; tested |
| Private signing key | C3 | `~/.pansophical/keys`, 0600 | Never logged or recorded |

Nothing leaves the machine. No telemetry, no update check.

## Threat model

| Threat | Mitigation |
| --- | --- |
| Another local process uses the proxy (relay, polluting the record) | Listens on 127.0.0.1 only; path secret for OpenAI/Anthropic; Ollama port forwards only to the Ollama upstream |
| Secrets written to disk | Header and pattern scrubber before every write; test with fake keys |
| Hostile model or tool output crashes the recorder | Parsers are fuzzed; a parse failure records the call as `unknown` with blobs; a recorder panic is recovered and becomes a gap |
| Recorder slows or breaks the agent | Copies are taken after forwarding; bounded queue; drops become gap records |
| Huge payloads exhaust memory | 32 MiB capture cap per body; queue bounded |
| Session files edited later | NOCFort ADR chain and signatures; blob hashes checked by `verify` |
| Path traversal through blob names | Blob names are hex hashes generated by us, never taken from input |
| SSRF through the proxy | Upstreams are fixed at start from the user's own settings, never from requests |

## Failure modes

- Upstream down or slow: the agent sees the same error or delay it would without Pansophical; recorded as an error.
- Disk full or unwritable: forwarding continues; the failed writes become one gap record when writing works again.
- Child crashes: exit code passed through; session sealed with `completed` and the exit code recorded.
- Pansophical itself killed: the session is left unsealed; `verify` warns. Crash recovery (sealing it as `ended_unexpectedly`) is weeks 9-13.

## Performance

Target under 5 ms added per call (p95). The proxy adds one local hop and a memory copy; parsing and signing happen on the recorder goroutine, off the request path. A benchmark measures added latency to the first streamed byte against a local mock upstream.

## Test plan

- Transparency: through vs direct against a mock upstream, byte-for-byte bodies, status codes, headers, streaming, 429 with `retry-after`, 5xx, client cancellation.
- Parsers: golden request/response files per format (stream and non-stream, tool calls split across chunks, tool results in follow-up requests).
- Record end to end: a test helper process acting as an agent, run under `record`; check events, exit code, sealed chain, `verify`.
- Rotation: by size and time (injected clock); `verify` across parts.
- Secrets: fake keys in headers, bodies, arguments and argv never appear in the session folder.
- Fuzz: the parsers and the SSE reader.
- Overhead benchmark.

## Alternatives considered

- **HTTPS interception now:** catches apps with hard-coded addresses, but needs a local CA; decided for v0.2, opt-in.
- **One port per provider for all three:** simpler routing, but three ports to explain and no path secret; kept only for Ollama, where clients force it.
- **cobra:** better help and completions; not worth a dependency for seven subcommands.
- **zstd blobs:** smaller files, but a new dependency; gzip is in the standard library and can be swapped later.

## Rollout and rollback

New commands only; nothing else changes. Rollback: revert the PR. For users, rollback is running the agent without `pansophical record --`.
