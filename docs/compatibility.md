# Supported and tested

What Pansophical records, which SDKs and versions each row was tested with, and what "tested" means. A row is "tested" only if an automatic test records a real SDK talking to a stand-in model and compares the recording with what the agent did, call for call ([conformance suite](decisions/0014-conformance-suite.md)).

## Model providers and clients

| Client | Versions tested | What you set | Status |
| --- | --- | --- | --- |
| OpenAI Python SDK, Chat Completions and Responses, streamed or not | The version pinned in the repo, the previous major and the newest release | Nothing: `record` sets `OPENAI_BASE_URL` | Tested |
| OpenAI Node SDK, Chat Completions, streamed or not | Same | Nothing | Tested |
| Anthropic Python SDK, Messages, streamed or not | Same | Nothing: `record` sets `ANTHROPIC_BASE_URL` | Tested |
| Azure OpenAI (`AzureOpenAI` in the Python and Node SDKs), Chat Completions | Same | Set `OPENAI_BASE_URL=https://YOUR-RESOURCE.openai.azure.com` before `record`, and give the client the proxy's address (read from `OPENAI_BASE_URL`, without a trailing `/v1`) as its `azure_endpoint` | Tested against a stand-in, not against the live Azure service |
| LiteLLM used as a library (`api_base`) | The version pinned in the repo and the newest release | Point `api_base` at the proxy | Tested |
| LangChain4j with OpenAI (Java) | The version pinned in the repo | Point `base-url` at the proxy | Tested; the framework hides the model's call ids, so calls are matched by name, arguments and order |
| Ollama (native API) | Unit tests and the manual lab, not the conformance suite | Nothing: `record` sets `OLLAMA_HOST` | Supported |
| OpenAI-compatible APIs (DeepSeek, Groq, Mistral, Together, vLLM, OpenRouter, Fireworks) | Recorded in the OpenAI Chat Completions format. Not tried against each vendor | Set `OPENAI_BASE_URL` to the vendor's address before `record` | Supported |
| Amazon Bedrock, Google Vertex AI, Gemini API | Not parsed by the proxy | None | **Not supported.** Recorded only from your app's OpenTelemetry traces, if it sends them |

## Other sources

| Source | What was tested | Status |
| --- | --- | --- |
| MCP over stdio and Streamable HTTP | The official MCP Python SDK, through `pansophical mcp` | Tested |
| OpenTelemetry GenAI traces over OTLP/HTTP | The OpenTelemetry Python SDK exporter | Tested. OTLP/gRPC is covered by unit tests only |

## Systems

The conformance suite and the unit tests run on every pull request on Linux (x86-64 and Arm64), macOS (Arm) and Windows (x86-64). Before each release the container image is also started on a clean runner, sent traffic through its proxy, and its recording is verified and decrypted outside the container. The Windows installer and the Scoop manifest are installed on a clean Windows runner by the release check. macOS on Intel and Windows on Arm are built but not run.

## Load and long runs

Numbers measured on a 4-core Linux machine with a stand-in model, so treat them as a guide and not a promise ([decision note 0017](decisions/0017-load-soak-and-platform-runs.md)):

- The recorder copies each request and response to a queue and writes them behind the agent. The agent is never held up by it. If an agent sends faster than the recorder can write, the queue grows up to `--queue-memory` (512 MiB by default), then copies are dropped and the recording marks each one as a gap. `pansophical record` prints how many.
- Paced at 8 to 16 MiB/s of request bodies, the recorder stayed near 80 MiB of memory. At about 32 MiB/s it reached about 300 MiB. Unpaced at about 66 MiB/s it filled the queue and dropped copies. Typical agent traffic is far below this.
- Every week, 50 sessions at once, a 1 GiB session and a 5-hour run check that recordings stay complete and that memory and open files stop growing. Before each release the maintainer runs a 24-hour soak.
- Memory was not measured on Windows.

## What "tested" does not mean

- No real provider is called in automatic tests: it would cost money, need secret keys and give different answers every run. Before each release the maintainer runs the shared test agents against real models by hand and checks that each recording equals the agent's own log ([Releasing](releasing.md)).
- A stand-in model proves the recording is complete and accurate for the traffic an SDK sends. It does not prove that a real model behaves well; Pansophical records behaviour and never judges it.
- A new SDK release can change what goes on the wire. A weekly job runs the suite against the newest release of each SDK, so a change is found within a week.

If your stack is not in the table, `pansophical doctor` tells you whether your app can be recorded as it is ([Will my app record?](doctor.md)).
