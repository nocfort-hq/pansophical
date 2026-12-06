# What Pansophical is

Pansophical records what an AI agent really did. It sits between your agent and the services it talks to: model providers, MCP servers, and the OpenTelemetry collector your framework already reports to. It writes every call into a signed, tamper-evident recording on your own disk, then turns that recording into an offline HTML report.

It is one file with nothing else to install. It needs no account, sends nothing anywhere, and never blocks or changes what your agent does.

## Who it is for

- **Developers** who want to see what their agent sent to the model, which tools it asked for, and what came back.
- **Platform and security teams** checking an agent before it goes near real customers or data.
- **Vendors** who need to show a customer's security reviewer what their agent did, with a record the reviewer can check without trusting the vendor.

## What it records

| Source | How Pansophical gets it | What you see |
| --- | --- | --- |
| Model calls to OpenAI, Anthropic, any OpenAI-compatible API (DeepSeek, Groq, Mistral, Together, vLLM, LiteLLM and others) and Ollama | A local model proxy. `record` points the agent's SDK at it through `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL` and `OLLAMA_HOST` | Full request and reply, model, tokens, timing, streaming, errors, the tools the model asked for and the results sent back |
| OpenTelemetry traces from agent frameworks (OpenLLMetry, OpenInference, Spring AI, LangChain, Semantic Kernel, Vercel AI SDK, OpenAI Agents SDK) | A local OTLP receiver (HTTP and gRPC) | Agents, sub-agents, tool calls (including local tools with no network call), retrieval steps, model calls the proxy can't reach |
| MCP servers (stdio and Streamable HTTP) | `pansophical mcp` in front of the server | Initialize, tool lists (with a flag when a tool's definition changes), each tool call matched to its result |

When the same model call is seen by both the proxy and a trace, the two are linked by their W3C `traceparent`.

## What it does not record

- Calls that go straight to a provider without reading the base URL settings and without sending traces. Run `pansophical doctor` to find out whether your app has any, and what one setting fixes it ([Will my app record?](doctor.md)).
- Gemini API, Vertex AI and Bedrock calls through the proxy. They are recorded from your app's traces when it sends GenAI spans. Azure OpenAI works with one setting ([Supported and tested](compatibility.md)).
- Anything inside the provider, such as a provider's built-in web search. It shows up only as part of the model call.

## Promises

- **It only observes.** It never blocks, edits or delays a call on purpose. A slow or full disk costs copies, which the recording marks as a gap, never calls. The one exception is `--require-record`, which you turn on yourself.
- **Your data stays with you.** No telemetry, no update check, no account, no NOCFort server. API keys pass through to the provider and are never written to disk.
- **Records anyone can check.** Every record is signed twice (Ed25519 and the post-quantum ML-DSA-87) and chained to the one before, so an edited, removed, added or reordered record is caught by `pansophical verify` or the standalone `nocfort-adr verify`.
- **Encrypted by default.** Recordings are encrypted on disk with a post-quantum key (ML-KEM-1024 + P-384).
- **Open source for good.** Apache-2.0, fully usable on its own, never capped or time-limited. [What stays free](what-stays-free.md) lists the promises; [Pansophical and tracing tools](tracing-tools.md) says how it differs from Phoenix, Langfuse and similar tools.

## Words used in these docs

| Word | Meaning |
| --- | --- |
| Recording (session) | One run, in its own folder named by start time, for example `20261204-101500-1a2b3c4d` |
| Part | One file of a recording's chain. Long runs rotate into several parts |
| Blob | A stored request or reply body, compressed and (by default) encrypted |
| Gap | A signed record saying some copies were lost, with how many and why |
| Sealed | The recording ended with a closing record, so nothing can be added to it unnoticed |
| NOCFort ADR | The open record format Pansophical writes ([format](nocfort-adr.md)) |
