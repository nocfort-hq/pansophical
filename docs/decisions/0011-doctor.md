# 0011. `pansophical doctor`: can this app be recorded, and what one change makes it so

Status: Proposed
Date: 2026-12-04

## Context

The plan's "reaching customer agents" section (approved 28 Nov 2026) sorts apps into three cases:

| Case | Typical apps | What the user does |
| --- | --- | --- |
| 1. No change | Official OpenAI and Anthropic SDKs, which read `OPENAI_BASE_URL` / `ANTHROPIC_BASE_URL`; Ollama clients, which read `OLLAMA_HOST` | `pansophical record -- <start command>` |
| 2. One setting | LangChain4j, Spring AI, LiteLLM, n8n credentials, apps that set a base URL in their own config | Point that one setting at Pansophical |
| 3. Hard to reach | Model address written in the code, Bedrock and Vertex (signed requests), provider-hosted tools | App traces if the app sends them (v0.1), otherwise HTTPS interception (v0.2) |

Today a user only finds out which case they are in by recording and getting an empty or partial recording with no explanation. The plan calls that "the worst first impression Pansophical can make" and puts `doctor` in v0.1 to prevent it. Notes 0004 (OpenTelemetry receiver) and 0003 (`--out`) also hand checks to `doctor`: an app whose exporter points somewhere hard-coded, and a recordings folder that is not writable.

Users: a developer trying Pansophical for the first time (level 1, Mac lab), and the platform team in customer UAT checking each agent before turning recording on.

Non-goals: fixing anything for the user (doctor only reports), HTTPS interception (v0.2; doctor only says when it would help), checking MCP clients' config files (Cursor, Claude Desktop: their format differs per client and changes often; `pansophical mcp` is already the one-line wrapper), and Guard or Tyrant checks.

## Decision

### 1. Command

```
pansophical doctor [--out DIR] [--timeout DUR] [--keep-running] [--json] -- CMD [ARGS]
```

Doctor runs the app exactly as `record` would (same model proxy process from 0007, same OpenTelemetry receiver, same variables), watches what happens, and prints a verdict. **It writes no recording and no file**: what it sees is counted in memory and thrown away.

### 2. Checks before the app starts

| Check | Pass | Otherwise |
| --- | --- | --- |
| Recordings folder (`--out`, `$PANSOPHICAL_OUT`, default) | Writable | Names the folder and the error; in a container, suggests a mounted volume |
| Session lock on that folder (0010) | Lock can be taken | Warns that crashed recordings there cannot be sealed automatically (some network file systems) |
| Signing key | Found, or will be created on the first `record` | Unreadable key: names the file |
| Recording key (0008) | Found, or `--encrypt-to` / `PANSOPHICAL_ENCRYPT_TO` set | Says a new one will be created and must be backed up |
| `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL`, `OLLAMA_HOST` | Unset, or valid URLs | A bad value is named; a set value is shown as where `record` will forward those calls |
| `HTTPS_PROXY` / `HTTP_PROXY` already set | Unset | Says doctor cannot watch for calls that skip Pansophical (section 3) and runs without that part |

A failed folder or key check stops doctor before the app starts (exit 2), because `record` would fail the same way.

### 3. Watching calls that skip Pansophical

The base URLs only catch clients that read them. To see clients that do not, doctor also sets `HTTPS_PROXY` and `HTTP_PROXY` for the app to a local **tunnel** on 127.0.0.1 (and `NO_PROXY` to localhost, so calls to Pansophical itself go straight there). Many HTTP clients honour these variables (Python `requests` and `httpx`, Go, curl, and Node with a proxy agent). For HTTPS the tunnel sees only the `CONNECT host:port` line and then copies bytes both ways without reading them: no certificate, no decryption, nothing installed. Doctor keeps only the host names.

A host is matched against a short built-in list of model providers:

| Host | Shown as | Case and advice |
| --- | --- | --- |
| `api.openai.com`, `api.anthropic.com` | OpenAI, Anthropic | 2 or 3: the address is set in code or config; make the client read the base URL, or set its base URL setting to the one doctor prints |
| `api.deepseek.com`, `api.groq.com`, `api.mistral.ai`, `api.together.xyz`, `openrouter.ai`, `api.fireworks.ai` | That provider (OpenAI-compatible) | 2: set `OPENAI_BASE_URL` to the provider's address before `record`, and point the client's base URL setting at Pansophical |
| `*.openai.azure.com`, `bedrock-runtime.*.amazonaws.com`, `*aiplatform.googleapis.com`, `generativelanguage.googleapis.com` | Azure OpenAI, Bedrock, Vertex AI, Gemini API | 3: not captured by the proxy in v0.1; recorded from the app's traces if it sends GenAI spans; HTTPS interception is planned for v0.2 |

Other hosts are counted but not listed, so doctor does not print the app's whole network map. A client that ignores both the base URL and the proxy variables (for example Java's default HTTP client, or Node's built-in `fetch`) stays invisible; doctor says so when it saw nothing at all.

### 4. When it stops

By default doctor stops the app **2 seconds after the first model call reaches Pansophical** (time for parallel calls that skip it to show up), when the app exits, or after `--timeout` (default 60 s), whichever comes first. Stopping sends an interrupt and, after 5 seconds, kills the process (Windows: kills at once). `--keep-running` waits for the app to exit or the timeout instead. Doctor runs the real app, which may do real work; the help text and docs say to point it at a test setup where that matters.

### 5. Verdict

| Seen | Verdict | Exit |
| --- | --- | --- |
| Model calls through Pansophical, none skipping it | **Ready (case 1)**: prints the `record` command | 0 |
| Model calls through Pansophical and some skipping it | **Partly recorded**: lists the providers that skipped it, with the advice from section 3 | 1 |
| No calls through Pansophical, calls skipping it | **Case 2 or 3**: per provider, the one setting to change, with the base URL to use; if GenAI spans arrived too, says those calls will be recorded from traces without full payloads | 1 |
| Only GenAI spans | **Recorded from traces**: model calls appear, with the detail the app's instrumentation sends | 0 |
| Only non-GenAI spans | **Traces arrive but carry no model calls**: names the instrumentation package for the app's language (from `telemetry.sdk.language`: Python `opentelemetry-instrumentation-openai-v2`; others get a link to the OpenTelemetry GenAI page) | 1 |
| Nothing | **No model call seen**: either the app made none in this run (lengthen `--timeout`, or drive it to make one), or its client ignores both settings; lists the case 2 settings for common frameworks | 1 |

Every verdict ends with the rollback line from the plan: how to go back (remove `pansophical record --` from the start command, or point the setting back at the provider). `--json` prints the same as one JSON object for scripts and CI.

Usage errors and failed checks exit 2.

## Data classification

| Data | Class | Where |
| --- | --- | --- |
| Host names the app connects to | C1 | Memory only; provider hosts printed, others counted |
| Proxied call metadata (provider, path without query, status) | C1 | Memory only; counted |
| Request and response bodies, span contents | C2/C3 | Never kept: the proxy's copies go to a counting sink that drops them; spans are mapped to count GenAI work, then dropped |

Nothing is written to disk. Output passes through the scrubber, so a URL with credentials in it is printed redacted.

## Threat model

| Threat | Mitigation |
| --- | --- |
| The tunnel used by other local processes to reach the network | Listens on 127.0.0.1 only, on a random port, only while doctor runs; it is no more than the app could already do |
| The tunnel reading or changing traffic | HTTPS is copied as bytes after `CONNECT`; no certificate exists to decrypt it. Plain-HTTP requests are forwarded unchanged and only the host is kept |
| Doctor output leaking secrets | Only host names, counts and setting names are printed; values go through the scrubber |
| Doctor stopping an app mid-action | Documented; `--keep-running`; interrupt first so the app can clean up |

## Failure modes

- The app needs its own corporate proxy (`HTTPS_PROXY` already set): doctor leaves it alone and says that calls skipping Pansophical cannot be watched.
- The app crashes because of the proxy variables: unlikely, but doctor prints the app's exit code and stderr passes through, so the user sees it.
- The tunnel cannot reach a host: the app sees a 502 for `CONNECT`, as with any proxy failure; doctor still records the host.
- The app never makes a model call in the window: the "nothing seen" verdict says how to lengthen it.

## Performance

Doctor is a one-off command. The tunnel adds one local hop to calls that skip Pansophical; nothing changes for `record`.

## API and compatibility

New command `doctor`. No change to recordings, `record`, or NOCFort ADR. The JSON output is versioned with a `"doctor": 1` field.

## Test plan

- Unit: host classification (table, including wildcard matches and lookalike hosts such as `api.openai.com.example.net`), verdict for each row of section 5, environment checks, the tunnel (CONNECT recorded and spliced, plain HTTP forwarded, bad requests refused).
- Integration (`cmd/pansophical`, against the mock upstream, no real keys or network): a fake agent for each case: calls the base URL (ready), connects to a provider host through the proxy variables (case 2/3, with the test dialling a local listener instead of the internet), sends only non-GenAI spans (instrumentation advice), does nothing (nothing seen), and a mix (partly recorded). Checks exit codes, text and `--json`, and that no file was written under `--out`.
- Manual (Vignesh, level 1 Mac lab): run doctor on the seven test agents; `py-hardcoded-helpdesk` should come out as case 3 with OpenAI named.

## Alternatives considered

- **Read the app's code or dependencies to guess its case.** Works for a few languages, guesses wrong for the rest, and needs the source. Watching what the app actually does answers the real question. Rejected.
- **Packet capture or eBPF to see every connection.** Needs root, differs per OS, and is a later item in the capture plan. Rejected for v0.1.
- **Make doctor a dry-run mode of `record`.** Same code path, but a flag that silently turns off recording is easy to leave on by mistake. A separate command that writes nothing is clearer. The shared parts (proxy, receiver, child variables) are reused, not copied.
- **Keep running until the app exits by default.** Long-running agents and services never exit; the first-call stop gives an answer in seconds. Kept as `--keep-running`.

## Rollout and rollback

One pull request after this note: the command, the tunnel, tests and docs (README row already exists; a "Will my app record?" page in `docs/`). No flag: it is a new command. Rollback is a revert.
