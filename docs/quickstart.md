# Five-minute quickstart

This installs Pansophical, records one run of an agent on your own machine, opens its report, and checks that nothing in it was changed.

## 1. Install and set up

```sh
curl -fsSL https://github.com/nocfort-hq/pansophical/releases/latest/download/install.sh | sh
pansophical init -- python agent.py
```

On Windows, install with `irm https://github.com/nocfort-hq/pansophical/releases/latest/download/install.ps1 | iex`. Other ways (Homebrew, Scoop, a container): [Install](install.md).

Use the command you normally start your agent with. `init` makes two key pairs in `~/.pansophical/keys/`: a signing key and a recording key. **Back up `recording.key`**, because nothing can read your recordings without it ([Keys and encryption](keys.md)). Then it runs `doctor`, which starts your agent once, records nothing, and says either **Ready** or which one setting to change ([Will my app record?](doctor.md)).

## 2. Record a run

```sh
pansophical record -- python agent.py
```

Your agent runs as usual and `record` exits with its exit code. While it runs, `record`:

- points the agent's model SDKs at a local proxy (`OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL`, `OLLAMA_HOST`), for this process only. If you had already set one of these (for DeepSeek, vLLM, LiteLLM or a remote Ollama), calls still go there;
- points OpenTelemetry at a local receiver (`OTEL_EXPORTER_OTLP_ENDPOINT`), so frameworks that send traces report into the same recording (`--no-otel` turns this off);
- writes the recording to `~/.pansophical/sessions/<start time>-<id>/`.

If you skipped `init`, the first run creates the keys itself and prints the same reminder. In another terminal, `pansophical status` shows what is recording now and how much it has written.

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

For one page that lists every recording with a link to each report, run `pansophical sessions --index` and open `~/.pansophical/sessions/index.html`.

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
