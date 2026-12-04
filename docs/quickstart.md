# Five-minute quickstart

This records one run of an agent on your own machine, opens its report, and checks that nothing in it was changed.

## 1. Check your app can be recorded

```sh
pansophical doctor -- python agent.py
```

Use the command you normally start your agent with. Doctor runs it once, records nothing, and says either **Ready**, or which one setting to change. Details: [Will my app record?](doctor.md).

## 2. Record a run

```sh
pansophical record -- python agent.py
```

Your agent runs as usual and `record` exits with its exit code. While it runs, `record`:

- points the agent's model SDKs at a local proxy (`OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL`, `OLLAMA_HOST`), for this process only. If you had already set one of these (for DeepSeek, vLLM, LiteLLM or a remote Ollama), calls still go there;
- points OpenTelemetry at a local receiver (`OTEL_EXPORTER_OTLP_ENDPOINT`), so frameworks that send traces report into the same recording (`--no-otel` turns this off);
- writes the recording to `~/.pansophical/sessions/<start time>-<id>/`.

The first run creates two key pairs in `~/.pansophical/keys/`: a signing key and a recording key. It prints the recording key's ID and a reminder. **Back up `recording.key`**, because nothing can read your recordings without it ([Keys and encryption](keys.md)).

## 3. Look at it

```sh
pansophical sessions
```

```text
NAME                        STARTED              RECORDS  SEALED  EXIT  COMMAND
20261204-101500-1a2b3c4d    2026-12-04 10:15:00  42       yes     0     python agent.py
```

An encrypted recording gets `summary.html` in its folder automatically: an outline of models, tools, counts and timings, with no content. To see everything:

```sh
pansophical report --open 20261204-101500-1a2b3c4d
```

This writes `20261204-101500-1a2b3c4d-report.html` in the current folder and opens it. The report holds the run unencrypted, so delete it when you're done. To share a run safely, add `--redact`: prompts, replies and arguments are replaced by their hash and length ([Reports](report.md)).

## 4. Check nothing was changed

```sh
pansophical verify 20261204-101500-1a2b3c4d
```

Exit code 0 means every record is intact, in order, sealed and signed by your key. Anyone with your public signing key (`~/.pansophical/keys/default.pub`) can run the same check ([Verify a recording](verify.md)).

## Next

- An agent that runs as a service: [Run as a sidecar](sidecar.md).
- An MCP server: [Record MCP servers](mcp.md).
- Recording on one machine and reading on another: [Keys and encryption](keys.md).
- Every command and flag: [Command reference](reference.md).
