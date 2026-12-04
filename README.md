# Pansophical

**Record what your AI agent really did. Signed, offline, no account.**

Pansophical is a free, single-binary command-line tool that records every model call and tool call an AI agent makes, with no code change. It also reads the OpenTelemetry traces your agent framework already sends, and turns the run into a signed, tamper-evident record and an offline HTML report.

> **Status: early development.** `record`, `verify` and `sessions` work for apps that call OpenAI, Anthropic, OpenAI-compatible APIs or Ollama, `record` also receives OpenTelemetry traces, `mcp` records MCP servers, `proxy` runs the model proxy on its own as a sidecar, and `report` builds an offline HTML report (a summary is written automatically after each encrypted run, the full report after each plain run). Recordings use the [NOCFort ADR](nocfort-adr/README.md) format. Follow the [CHANGELOG](CHANGELOG.md) for progress.

## Try it

```sh
go build ./cmd/pansophical
./pansophical record -- python agent.py     # runs your agent; exits with its exit code
./pansophical sessions                      # lists recordings in ~/.pansophical/sessions
./pansophical verify 20261203-101500-1a2b3c4d   # checks nothing was changed
```

To record an MCP server, put `pansophical mcp --` in front of its command in your MCP client's settings, for example `pansophical mcp -- npx @modelcontextprotocol/server-filesystem ~/work`. For a remote server, run `pansophical mcp --http https://example.com/mcp` and give your client the local URL it prints.

For an agent that runs as a service (a Kubernetes pod, an ECS task, a compose service), run `pansophical proxy --upstream https://api.openai.com/v1` next to it and point the agent's base URL at the address it prints; `pansophical env` prints the variables to set. See [running as a sidecar](docs/sidecar.md).

If your app sends who a call is for (OpenAI `user` or `safety_identifier`, Anthropic `metadata.user_id`, or a header you name with `--identity-header`), each call records it, marked as reported by the app and never as verified.

`record` points your agent's model SDKs at a local proxy by setting `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL` and `OLLAMA_HOST` for the agent only. If you already set one of these (for DeepSeek, vLLM, LiteLLM or a remote Ollama), calls still go there. It also sets `OTEL_EXPORTER_OTLP_ENDPOINT`, so agent frameworks that send OpenTelemetry traces (OpenLLMetry, OpenInference, Spring AI and others) report their agents, tools and retrieval steps into the same recording; `--no-otel` turns that off. API keys are passed through to the provider and never written to disk. The proxy runs in its own process and is restarted at once if it fails, so Pansophical is never the reason your agent stops working. How it works: [decision note 0003](docs/decisions/0003-model-proxy-and-record.md).

Recordings are signed with two signatures (Ed25519 and the post-quantum ML-DSA-87) and encrypted on disk with a post-quantum key (ML-KEM-1024 + P-384). Both keys are created on first use in `~/.pansophical/keys/`. Back up `recording.key`: without it, recordings cannot be read. To record on a machine that cannot read recordings, give it only the public key with `--encrypt-to`. See [keys](docs/keys.md).

## What it will do (v0.1)

| Command | What it does |
| --- | --- |
| `pansophical record -- python agent.py` | Runs your agent through a local model proxy and OpenTelemetry receiver, and records every model and tool call |
| `pansophical mcp -- <mcp server command>` | Records every tool list and tool call to one MCP server (stdio or HTTP) |
| `pansophical report <session>` | Builds a self-contained HTML report; `--redact` makes a shareable copy |
| `pansophical verify <session>` | Checks the hash chain and signatures, so anyone can confirm nothing was edited |
| `pansophical doctor -- <command>` | Tells you whether your app can be recorded as is, and what one setting to change if not ([Will my app record?](docs/doctor.md)) |
| `pansophical proxy` / `pansophical env` | Runs the model proxy on its own for sidecars and long-running services |
| `pansophical sessions` | Lists and prunes local recordings |
| `pansophical seal <session>` | Closes a recording whose writer was killed or crashed; `record`, `proxy` and `mcp` do this on their own when they next start |

## What it will never do

- Block or change your agent's actions. It only observes.
- Send data anywhere. No telemetry, no update check, no account, no NOCFort server.
- Run a server or dashboard.
- Get in your agent's way. A full or slow disk costs copies, which the recording marks as a gap, never calls (unless you ask for that with `--require-record`). Added latency is measured on every pull request, and CI fails above 20 ms p99; the target, checked on a quiet machine before each release with `scripts/bench.sh`, is 5 ms.

## Install

Not released yet. Releases will ship static binaries for macOS, Linux and Windows with checksums, a cosign signature, an SBOM and build provenance.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Every commit needs a DCO sign-off (`git commit -s`).

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE). Pansophical is part of the NOCFort open-source projects and will always work on its own, without any NOCFort account or product.
