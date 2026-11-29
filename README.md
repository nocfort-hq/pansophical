# Pansophical

**Record what your AI agent really did. Signed, offline, no account.**

Pansophical is a free, single-binary command-line tool that records every model call and tool call an AI agent makes, with no code change. It turns the run into a signed, tamper-evident record, an offline HTML report, and a "what would my rules have blocked" replay.

> **Status: early development.** Nothing here is usable yet. This repository currently holds the project skeleton, CI and policies. Follow the [CHANGELOG](CHANGELOG.md) for progress.

## What it will do (v0.1)

| Command | What it does |
| --- | --- |
| `pansophical record -- python agent.py` | Runs your agent through a local proxy and records every model and tool call |
| `pansophical mcp -- <mcp server command>` | Records every tool list and tool call to one MCP server (stdio or HTTP) |
| `pansophical report <session>` | Builds a self-contained HTML report; `--redact` makes a shareable copy |
| `pansophical replay <session> --policy rules.yaml` | Checks recorded tool calls against your rules offline; non-zero exit when anything would be blocked |
| `pansophical verify <session>` | Checks the hash chain and signature, so anyone can confirm nothing was edited |

## What it will never do

- Block or change your agent's actions. It only observes and replays.
- Send data anywhere. No telemetry, no update check, no account, no NOCFort server.
- Run a server or dashboard.

## Install

Not released yet. Releases will ship static binaries for macOS, Linux and Windows with checksums, a cosign signature, an SBOM and build provenance.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Every commit needs a DCO sign-off (`git commit -s`).

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE). Pansophical is part of the NOCFort open-source projects and will always work on its own, without any NOCFort account or product.
