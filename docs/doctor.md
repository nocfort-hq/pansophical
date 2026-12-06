# Will my app record?

Run `pansophical doctor` before your first recording. It starts your app the way `pansophical record` would, watches where its model calls go, and tells you whether the app records as it is or which one setting to change. Design: [decision note 0011](decisions/0011-doctor.md).

```sh
pansophical doctor -- python agent.py
```

Doctor writes no recording and no file. What it sees is counted in memory and thrown away when it ends. It runs your real app, which may do real work, so point the app at a test setup where that matters.

## Options

| Option | Default | What it does |
| --- | --- | --- |
| `--out DIR` | `$PANSOPHICAL_OUT`, else the usual recordings folder | The folder `record` would write to; doctor only checks that it is writable |
| `--timeout DUR` | `60s` | Stop the app after this long if nothing else stopped it |
| `--keep-running` | off | Wait for the app to exit (or the timeout) instead of stopping it 2 seconds after its first model call |
| `--json` | off | Print the result as one JSON object (`"doctor": 1`) for scripts and CI |

Doctor stops the app 2 seconds after the first model call reaches Pansophical, when the app exits, or at the timeout, whichever comes first. It sends an interrupt and kills the app 5 seconds later if it is still running (on Windows it kills at once). The app's own output goes to stderr, so `--json` output stays clean.

## What it checks before the app starts

- The recordings folder is writable, and the session lock works on it (some network file systems do not support it; crashed recordings there cannot be sealed automatically). On Linux it also warns when the folder is on a container's own disk or in memory, where recordings are lost when the container stops.
- The signing key and the recording key can be read, or will be created on the first `record`. Doctor creates neither.
- `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL` and `OLLAMA_HOST`, if set, are valid; they show where `record` will forward those calls.
- `HTTPS_PROXY` or `HTTP_PROXY` already set: doctor leaves your proxy alone and cannot watch for calls that go around Pansophical.

A folder or key that fails stops doctor before the app starts, with exit code 2, because `record` would fail the same way.

## How it sees calls that go around Pansophical

The base URL variables only catch clients that read them. Doctor also gives the app `HTTPS_PROXY` and `HTTP_PROXY` pointing at a small local tunnel on 127.0.0.1, and sets `NO_PROXY` so calls to Pansophical itself go straight there. For HTTPS the tunnel reads only the `CONNECT host:port` line and then copies the encrypted bytes both ways without looking at them: no certificate, nothing to install, nothing decrypted. Doctor keeps only the host names, and prints only hosts of known model providers. Other hosts are counted, not listed.

A client that ignores both the base URL and the proxy variables (for example Java's built-in HTTP client, or Node's built-in `fetch`) is invisible to doctor. If doctor sees nothing at all, it says so.

## Verdicts

| Verdict | What it means | What to do | Exit |
| --- | --- | --- | --- |
| **Ready** | Model calls reached Pansophical and none went around it | `pansophical record -- <your start command>` | 0 |
| **Partly recorded** | Some calls reached Pansophical, others went around it | Follow the advice for each provider listed | 1 |
| **Not recorded as it is** (case 2 or 3) | Calls went around Pansophical | Change the one setting named for each provider | 1 |
| **Recorded from traces** | No call reached the model proxy, but the app sends OpenTelemetry GenAI model-call spans | Nothing needed; for full requests and replies, point the client's base URL at Pansophical | 0 |
| **Traces carry no model calls** | Spans arrive, none is GenAI work | Add the GenAI instrumentation doctor names for your language | 1 |
| **No model call seen** | Nothing reached Pansophical or a known provider | Give the app longer (`--timeout`) or make it call the model; otherwise its client ignores both settings, so set its base URL | 1 |

Usage errors and failed checks exit 2.

### Providers doctor knows

| Hosts | Advice |
| --- | --- |
| `api.openai.com`, `api.anthropic.com` | The app sets that address itself. Make the client read `OPENAI_BASE_URL` / `ANTHROPIC_BASE_URL`, or point its base URL setting at Pansophical |
| `api.deepseek.com`, `api.groq.com`, `api.mistral.ai`, `api.together.xyz`, `openrouter.ai`, `api.fireworks.ai` | OpenAI-compatible: set `OPENAI_BASE_URL` to the provider's address (doctor prints it) before `record`, and make the client read it |
| `*.openai.azure.com` | Azure OpenAI: its client ignores `OPENAI_BASE_URL`. Set `OPENAI_BASE_URL=https://HOST` before `record`, and give the client the proxy's address as its `azure_endpoint` (case 2) |
| `bedrock-runtime.*.amazonaws.com`, `*aiplatform.googleapis.com`, `generativelanguage.googleapis.com` | Bedrock, Vertex AI, Gemini API: the model proxy cannot record them. They are recorded from the app's traces if it sends GenAI spans |

### Common base URL settings

LangChain4j `base-url`, Spring AI `spring.ai.openai.base-url`, LiteLLM `api_base`, and the base URL field of an n8n credential. For a long-running service, run `pansophical proxy --upstream URL` and use the URL it prints (see [sidecar.md](sidecar.md)).

## Example

```text
$ pansophical doctor -- python helpdesk.py
Pansophical doctor

Checks
  ok    recordings folder: /home/me/.pansophical/recordings is writable
  ok    session lock: crashed recordings in /home/me/.pansophical/recordings can be sealed automatically
  ...

App
  python helpdesk.py
  exited with code 0 after 3.4s

Seen
  model calls through Pansophical: none
  calls around Pansophical to known model providers: api.openai.com 1
  OpenTelemetry spans: 0 (0 GenAI, 0 model calls)

Verdict
  Not recorded as it is: calls to OpenAI went around Pansophical (case 2).

What to change
  - OpenAI calls went straight to api.openai.com, so the app sets that address itself (case 2 if it is a setting, case 3 if it is in the code). Make the client read OPENAI_BASE_URL, ...

To go back at any time, start the app without `pansophical record --` (or point the setting you changed back at the provider).
```

If the app sends OpenTelemetry spans, doctor also prints the semantic-conventions version they name (the schema URL) and a **Notes** line listing any `gen_ai.*` attribute this Pansophical does not know. That happens when the app's instrumentation follows newer conventions than this Pansophical. Nothing is lost: the attribute is still kept in the span's attribute summary, but fields Pansophical fills from known names (model, tokens, tool name) may be missing for it. The note never changes the verdict.

**Rollback:** doctor changes nothing in your app or on disk; stop using it.
