# Command reference

Every command prints its own flags with `-h`. Flags take one dash or two (`-out` and `--out` are the same). Durations look like `30s`, `1h` or `14d`; sizes like `100MB` or `1GiB` (powers of 1024).

## Commands

| Command | What it does |
| --- | --- |
| `init [--out DIR] [--no-encrypt] [-- CMD [ARGS]]` | Make the keys that are missing, check the recordings folder, and with CMD run `doctor` ([quickstart](quickstart.md)) |
| `status [--out DIR] [--json \| --watch]` | List what is recording on this machine now, with counts |
| `record [flags] -- CMD [ARGS]` | Run CMD with its model calls and traces recorded; exit with CMD's code ([guide](record.md)) |
| `doctor [flags] -- CMD [ARGS]` | Run CMD as `record` would, record nothing, and say whether it records and what to change ([guide](doctor.md)) |
| `proxy --upstream [NAME=]URL... [flags]` | Run the model proxy on its own for sidecars and services ([guide](sidecar.md)) |
| `env [flags] URL...` | Print the variables that point an agent at running proxies |
| `mcp [flags] -- SERVER [ARGS]` / `mcp --http URL [flags]` | Record a stdio or HTTP MCP server ([guide](mcp.md)) |
| `report [flags] SESSION` | Write a recording's HTML report ([guide](report.md)) |
| `verify [flags] SESSION` | Check signatures, chain and stored bodies ([guide](verify.md)) |
| `sessions [flags]` | List recordings, newest first |
| `sessions prune --older-than DUR [--out DIR]` | Delete recordings older than DUR |
| `seal [flags] SESSION` | Close a recording whose writer was killed or crashed |
| `decrypt [flags] --to DIR SESSION` | Write a plain copy of an encrypted recording |
| `keygen --recording [--rotate] [--dir DIR]` | Make (or replace) the recording key pair ([guide](keys.md)) |
| `version` | Print the version |

`SESSION` is a recording's name (looked up in the recordings folder) or a path to its folder.

## Flags shared by `record`, `proxy` and `mcp`

| Flag | Default | What it does |
| --- | --- | --- |
| `--out DIR` | `$PANSOPHICAL_OUT`, else `~/.pansophical/sessions` | Folder for recordings |
| `--key FILE` | `~/.pansophical/keys/default.key`, made on first use | Private signing key (PEM) |
| `--encrypt-to FILE` | `$PANSOPHICAL_ENCRYPT_TO`, else `~/.pansophical/keys/recording.pub`, made on first use | Recording public key to encrypt to |
| `--no-encrypt` | off | Write the recording unencrypted |
| `--no-report` | off | Write no report or summary when the recording ends |
| `--queue-size N` | 1024 | Calls (or MCP messages) that can wait for the disk before copies are dropped and counted as a gap |
| `--queue-memory SIZE` | 512MiB | Memory those waiting copies may use (`record`, `proxy`) |
| `--require-record` | off | Refuse new calls while recording is known to be broken, instead of forwarding them unrecorded |
| `--require-durable-out` | off | Refuse to start when `--out` is on a container's own disk or tmpfs (Linux) |

## `record`

| Flag | What it does |
| --- | --- |
| `--rotate DUR` | Start a new part after this long |
| `--rotate-size SIZE` | Start a new part at this size |
| `--keep DUR` | First delete recordings older than this |
| `--no-otel` | Don't receive OpenTelemetry traces; leave the app's OTLP settings alone |
| `--redact-pii KINDS` | Also mask personal data in recorded content: `email`, `card`, `iban`, `ssn`, `phone`, `ip`, or `all` (also `$PANSOPHICAL_REDACT_PII`; [Redaction](redaction.md)) |
| `--redact-config FILE` | YAML with your own patterns and JSON field names to mask (also `$PANSOPHICAL_REDACT_CONFIG`) |
| `--redact-model URL` | A local detector service (a model such as GLiNER-PII) that names personal data to mask; also `--redact-model-labels`, `--redact-model-sha256`, `--redact-model-remote` ([Redaction](redaction.md)) |
| `--identity-header NAME` | Request header that names who a call is for (repeatable; also `$PANSOPHICAL_IDENTITY_HEADERS`) |

Exit codes: your command's code, 128 + signal if it was killed, 127 if it couldn't start, 2 for usage errors.

## `proxy`

| Flag | Default | What it does |
| --- | --- | --- |
| `--upstream URL` or `NAME=URL` | required | Provider to forward to. Repeat as `NAME=URL` to serve several providers, each under `/NAME`. `healthz` is reserved; Ollama needs its own proxy |
| `--provider P` | from the URL | `openai`, `anthropic` or `ollama` (one upstream only) |
| `--listen ADDR` | `127.0.0.1:7080` | Address to listen on |
| `--otlp ADDR` | off | Also receive OpenTelemetry traces here, for example `127.0.0.1:4318` |
| `--agent NAME` | host or pod name | Agent name written on every call |
| `--identity-header NAME` | none | As in `record` |
| `--rotate`, `--rotate-size`, `--keep` | off | As in `record` |

`GET /healthz` answers `{"status","provider","session","recording","dropped","routes"}`. `recording` is `degraded` while records are being lost. SIGTERM gives requests in flight up to 25 seconds, then seals the recording.

## `env`

| Flag | Default | What it does |
| --- | --- | --- |
| `--format` | `sh` | `sh`, `dotenv` or `powershell` |
| `--provider P` | asks the proxy | Provider of the one URL given, so nothing is contacted |
| `--otlp URL` | none | OpenTelemetry endpoint to print (with `--provider`) |

Without `--provider`, `env` reads each proxy's `/healthz`. For a proxy with named routes it prints one variable per route.

## `mcp`

| Flag | Default | What it does |
| --- | --- | --- |
| `--http URL` | none | Proxy this Streamable HTTP server instead of running a stdio command |
| `--listen ADDR` | `127.0.0.1:0` (loopback only) | Local address for the HTTP proxy |

## `doctor`

| Flag | Default | What it does |
| --- | --- | --- |
| `--out DIR` | as `record` | Folder to check (nothing is written) |
| `--timeout DUR` | `1m` | Stop the app after this long if it hasn't made a model call or exited |
| `--keep-running` | off | Wait for the app to exit instead of stopping it 2 seconds after its first model call |
| `--json` | off | Print one JSON object (`"doctor": 1`) |

Exit codes: 0 ready (or recorded from traces), 1 a change is needed, 2 usage error or a failed folder or key check.

## `report`

| Flag | Default | What it does |
| --- | --- | --- |
| `--redact` | off | Mask payloads as hash and length, safe to share |
| `--to FILE` | `report.html` in the session folder; `SESSION-report.html` in the current folder for encrypted recordings | Where to write |
| `--open` | off | Open it in the system browser |
| `--key FILE` | `~/.pansophical/keys/default.pub` | Trusted public key for the verify result |
| `--decrypt-key FILE` | see below | Recording private key (repeatable) |
| `--out DIR` | as `record` | Recordings folder, when SESSION is a name |

## `verify`

`--key FILE` (trusted public key), `--decrypt-key FILE` (repeatable), `--out DIR`, `--json`. Exit codes: 0 intact, 1 changed or damaged, 2 usage or missing key, 3 intact with warnings.

## `sessions`, `seal`, `decrypt`

- `sessions [--out DIR] [--decrypt-key FILE] [--index]`. `--index` writes `index.html` in the recordings folder: an offline page with a row per recording (start time, agent, events, size, the result of a fresh check) that links to its report or summary. Once it exists, it is rewritten each time a recording ends. It runs no script and loads nothing.
- `seal [--out DIR] [--key FILE] [--decrypt-key FILE] [--force] [--no-report] SESSION`. `--force` seals a session with no lock file, only when nothing is still writing to it.
- `decrypt [--decrypt-key FILE] [--out DIR] --to DIR SESSION`. The copy is unencrypted: protect it and delete it when done.

## `init`

`init [--out DIR] [--no-encrypt] [-- CMD [ARGS]]` gets a machine ready for its first recording. It makes the signing key and the recording key if they are missing (never replacing one; `--no-encrypt` skips the recording key, for machines that record with `--no-encrypt` or `--encrypt-to`). It checks that the recordings folder can be written, that the session lock works there and that it outlives the container. With a command, it then runs `doctor` on it. It asks no questions, so it works the same in a script. Exit code 2 if a key or the folder fails.

## `status`

`status [--out DIR] [--json | --watch]` lists the recordings in the folder that are running now or stopped without being sealed: name, state, mode (`record`, `proxy`, `mcp`), agent, process ID, listen address, start time, events, size, queue fill, copies dropped, and whether it is encrypted. It reads a small `status.json` that each running recording rewrites every 2 seconds with counts only (no content) and removes when it ends. A running recording whose file is more than 10 seconds old is shown as `no update for …`. `--json` prints one object with `"status": 1`; `--watch` redraws every 2 seconds until Ctrl-C. It never stops or changes a recording, and it only sees recordings in the folder you point it at on this machine.

## Finding the recording key

`verify`, `report`, `sessions`, `seal` and `decrypt` open each recording with the key it names. They look in: every `--decrypt-key` given; else `$PANSOPHICAL_DECRYPT_KEY` (a list separated like `PATH`); else `~/.pansophical/keys/recording.key` and every `recording-*.key`.

## Environment variables

| Variable | Used by | Meaning |
| --- | --- | --- |
| `PANSOPHICAL_HOME` | all | Replaces `~/.pansophical` (keys and default recordings folder) |
| `PANSOPHICAL_OUT` | all | Recordings folder |
| `PANSOPHICAL_ENCRYPT_TO` | `record`, `proxy`, `mcp` | Recording public key to encrypt to |
| `PANSOPHICAL_DECRYPT_KEY` | readers | Recording private keys, separated like `PATH` |
| `PANSOPHICAL_IDENTITY_HEADERS` | `record`, `proxy` | Headers naming who a call is for, comma-separated |
| `PANSOPHICAL_REDACT_PII`, `PANSOPHICAL_REDACT_CONFIG`, `PANSOPHICAL_REDACT_MODEL` | `record`, `proxy`, `mcp` | Same as `--redact-pii`, `--redact-config` and `--redact-model` |
| `PANSOPHICAL_PARENT_SESSION` | `mcp` (set by `record`) | Links an MCP recording to the `record` run that started it |
