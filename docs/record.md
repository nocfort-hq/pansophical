# Record a local app

`pansophical record -- CMD [ARGS]` runs your app with its model calls and OpenTelemetry traces recorded, and exits with your app's exit code. Use it on a laptop, in CI, or anywhere you start the agent with a command. For services that nobody starts with a command, use [`proxy`](sidecar.md).

```sh
pansophical record -- python agent.py
pansophical record --rotate 1h --keep 14d -- node server.js
pansophical record --out ./recordings --no-encrypt -- ./run-evals.sh
```

## How the agent is reached

`record` starts a model proxy and an OpenTelemetry receiver on `127.0.0.1`, each on a free port, then starts your command with these variables set for it only:

| Variable | Set to | Read by |
| --- | --- | --- |
| `OPENAI_BASE_URL` | The proxy's OpenAI route | OpenAI SDKs and most OpenAI-compatible clients |
| `ANTHROPIC_BASE_URL` | The proxy's Anthropic route | Anthropic SDKs |
| `OLLAMA_HOST` | The proxy's Ollama address | Ollama clients |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The receiver | OpenTelemetry SDKs and agent frameworks |

If one of the first three was already set, the proxy forwards to that address, so DeepSeek, vLLM, LiteLLM or a remote Ollama keep working. If your client has its own base URL setting instead (LangChain4j `base-url`, Spring AI `spring.ai.openai.base-url`, LiteLLM `api_base`, an n8n credential), point it at the proxy, or run `pansophical doctor` to see what's needed.

The proxy runs in its own process. If it fails, it is restarted on the same port at once, and calls made while it restarts wait instead of failing (Linux and macOS). Calls in progress when it died are recorded as a gap. Pansophical is never the reason your agent stops working.

## What is recorded

| Record | When | What it holds |
| --- | --- | --- |
| `pansophical.process_start` | Start | Command (secrets removed), proxy addresses, upstreams, recording key or `"encryption":"off"`, flags in force |
| `pansophical.model_call` | Each model exchange | Provider, API, model, streaming, HTTP status, latency, input and output tokens (left out when the reply carried none), cached input, cache-write and reasoning tokens (only when reported, kept apart from the other two), tools offered, finish reason, request and reply bodies (as blobs), `traceparent`, who the app says the call is for |
| `pansophical.tool_requested` | A reply asks for a tool | Tool call ID, tool name, arguments and their hash |
| `pansophical.tool_result` | The next request carries the tool's output | Tool call ID, content hash and size |
| `pansophical.span_model_call`, `span_tool_call`, `span_agent`, `span_retrieval` | A GenAI span arrives | What the trace reports: model and tokens (same fields as above), the semantic-conventions version it names (`schema_url`), tool name, agent, retrieved document IDs and scores (IDs and hashes only) |
| `pansophical.process_exit` | Your command exits | Exit code, duration |
| `adr.gap` | Copies were lost | How many, and why |
| `adr.chain.end` | End | How the recording ended |

Formats parsed: OpenAI Chat Completions and Responses (and compatible APIs), Anthropic Messages, Ollama `/api/chat` and `/api/generate`. Anything else (embeddings, unknown paths) is still forwarded and recorded with its bodies and `api: unknown`.

Tool calls are rebuilt from the model traffic, including tool-call pieces spread over a stream. Each tool result is recorded once, the first time its ID is seen.

## Secrets

Before anything is written, Pansophical removes authentication headers (`Authorization`, `x-api-key`, `api-key`, `cookie`, `x-goog-api-key` and similar) and replaces known secret patterns in bodies, arguments and the command line (`sk-...`, `sk-ant-...`, bearer tokens, AWS access keys, GitHub and Slack tokens, private key blocks) with `[REDACTED:<kind>]`. Prompts and replies are otherwise kept in full, because seeing them is the point. They are encrypted on disk. To mask personal data too (e-mail, cards, phone numbers, your own patterns), see [Redaction](redaction.md).

## Who a call is for

If your app sends who a call is for, every model call records it as `on_behalf_of`, always marked as reported by the app and never verified:

- OpenAI `safety_identifier` or `user`, and `metadata.user_id` (OpenAI and Anthropic), are read automatically.
- A header of your own: `--identity-header X-Helpdesk-Operator`, or `PANSOPHICAL_IDENTITY_HEADERS`. Credential headers such as `Authorization` are refused.

Prefer opaque IDs over emails or names: the value is written as sent.

## Long runs

- `--rotate 1h` or `--rotate-size 100MB` starts a new part after that long or at that size. The chain continues across parts, and `verify` checks all of them. Sizes are powers of 1024.
- `--keep 14d` deletes recordings older than that when `record` starts. `pansophical sessions prune --older-than 14d` does the same on its own.

## Under load

Recording never slows a call. Copies wait in a queue for the disk; if the disk can't keep up, copies that don't fit are dropped and counted, and written as one `adr.gap` once there is room. The end of the run prints how many copies were lost.

- `--queue-size N` (default 1,024 calls) and `--queue-memory SIZE` (default 512MiB) give the queue more room. A faster disk helps more.
- `--require-record` turns this around for teams whose rules say "no recording, no agent". While recording is known to be broken, new calls get HTTP 503 with `Retry-After: 1` and a JSON error naming Pansophical, instead of going out unrecorded. A call already forwarded can't be taken back if its copy is lost later; that is still a gap.

## Crashes

While a recording is open it holds an operating-system lock on `session.lock`, which the kernel releases however the process dies. When `record`, `proxy` or `mcp` next start, they find recordings whose writer died and close them: a new part continues the chain from the last complete record, adds a `pansophical.recovered` record and ends with reason `ended_unexpectedly`. Nothing already written is edited. An encrypted recording can be closed only where its recording key is; elsewhere Pansophical prints the `pansophical seal` command to run. See [Troubleshooting](troubleshooting.md).

## Signals and exit codes

- On Linux and macOS, SIGTERM, SIGHUP and SIGQUIT are passed to your command. Ctrl-C reaches it directly through the terminal.
- `record` returns your command's exit code, 128 + the signal if it was killed by a signal, 127 if it couldn't start, and 2 for its own usage errors.
- A report failure never changes the exit code.

## Files on disk

```
~/.pansophical/
  keys/
    default.key  default.pub          signing key pair
    recording.key  recording.pub      recording (encryption) key pair
    recording-<id>.key/.pub           older recording keys after rotation
  sessions/
    20261204-101500-1a2b3c4d/
      part-0001.jsonl.enc             the signed chain, one encrypted frame per record
      part-0002.jsonl.enc             after rotation
      blobs/<keyed name>.gz.enc       request and reply bodies
      session.lock                    held while the recording is open
      summary.html                    outline with no content (encrypted recordings)
      report.html                     full report (plain recordings)
```

`--out DIR` or `PANSOPHICAL_OUT` changes the recordings folder; `PANSOPHICAL_HOME` moves the whole `~/.pansophical` folder. With `--no-encrypt`, parts are `part-NNNN.jsonl` and blobs are `blobs/<sha256>.gz`.
