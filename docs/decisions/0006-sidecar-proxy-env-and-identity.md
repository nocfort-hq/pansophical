# 0006. Sidecar proxy (`pansophical proxy`), `pansophical env`, and identity reported by the app

Status: Proposed
Date: 2026-12-03

## Context

Group 2 of the v0.1 plan ("Running in customer environments"). `record` (0003) wraps a start command, which suits a laptop or a CI job. Many agents run instead as long-lived services: a Kubernetes pod, an ECS task, a docker compose service. There nobody types a start command, so Pansophical has to run beside the agent as a sidecar and the agent's base URL has to point at it. The plan asks for:

- `pansophical proxy --upstream <provider URL> [--listen 127.0.0.1:7080]`, with `/healthz`, loopback by default and a warning on any other address.
- `env`, so the user gets the right variables for the agent without guessing.
- "Who asked, as the app reports it": the standard fields some apps already send (OpenAI `user` and `safety_identifier`, request `metadata`) and any header the customer names (for example `X-Helpdesk-Operator`), always marked as reported, never verified. The test lab agent `py-hardcoded-helpdesk` sends its operator this way.

The supervisor and failover for `record` (the proxy as a restartable child process) are a separate note, 0007, because they change how `record` is built and need their own tests.

Users: platform engineers who run agents as services and want the same recording they get from `record`, and SaaS teams who need to show which of their customers' users each model call was made for.

Non-goals: a hosted server or dashboard (the no-server rule stands: this is a local process next to the agent); verifying identity, enforcing rules or approvals (NOCFort Guard); forwarding to more than one upstream from one process.

## Decision

### `pansophical proxy`

```
pansophical proxy --upstream URL [--provider openai|anthropic|ollama] [--listen ADDR]
                  [--otlp ADDR] [--agent NAME] [--identity-header NAME]...
                  [--out DIR] [--key FILE] [--rotate DUR] [--rotate-size SIZE] [--keep DUR]
```

- One upstream per process, forwarded with no path prefix: the agent's base URL is just `http://127.0.0.1:7080`. The proxy joins the request path onto the upstream's path, as in 0003, so `--upstream https://api.openai.com/v1` with OpenAI's SDK and `--upstream https://api.anthropic.com` with Anthropic's both work. An agent that uses two providers runs two sidecars.
- `--provider` decides how bodies are parsed. If it is not given: host `api.anthropic.com` means `anthropic`, port 11434 means `ollama`, anything else is `openai` (OpenAI and every OpenAI-compatible server). The choice is printed at start.
- `--listen` defaults to `127.0.0.1:7080`. In a pod or an ECS task with `awsvpc`, containers share loopback, so the default works. Separate docker compose containers do not share loopback, so another address is allowed, but Pansophical prints a warning that anything that can reach the address can use the proxy. (`mcp --http` refuses non-loopback addresses; the model proxy allows them because compose setups need it and the upstream is fixed at start.)
- No path secret. A sidecar's address is written into a manifest, so it cannot change on each start, and the proxy never adds credentials: whoever uses it needs their own API key. What another process on the same host could do is add calls to the recording; the threat model covers it.
- `GET /healthz` (and `HEAD`) is answered by the proxy itself and never forwarded. It returns 200 with a small JSON body: `status`, `provider`, `session`, `recording` (`ok`, or `degraded` while records are being dropped or cannot be written), the dropped count and the OTLP address when `--otlp` is on. It stays 200 when recording is degraded: restarting the container would not fix a full disk, and forwarding must go on.
- Runs until SIGINT or SIGTERM. On a signal it stops accepting connections, lets requests in flight finish for up to 25 seconds (Kubernetes gives 30 by default), then seals the session. Exit code 0 after a clean stop.
- `--otlp ADDR` also starts the OpenTelemetry receiver from 0004 at that address (off by default; the same loopback warning). The agent then sets `OTEL_EXPORTER_OTLP_ENDPOINT` itself, or uses `env`.
- `--rotate`, `--rotate-size` and `--keep` work as in `record`; a long-running sidecar should set `--rotate`, and the setup docs say so.
- One process run is one session in the usual folder and format, so `verify` and `sessions` work unchanged. `process_start` has `mode: "proxy"`, the upstream (scrubbed), the listen address, the provider and whether OTLP is on; `process_exit` has the duration, counts and the reason it stopped. The actor on model calls is `agent` with the name from `--agent`, by default the host name (in Kubernetes the pod name, in compose the container ID), falling back to `proxy`. No name has to be unique: every run has its own session folder and chain. The default only makes recordings from different sidecars easy to tell apart when nobody sets `--agent`.
- The setup docs ship a Kubernetes sidecar snippet (with `/healthz` probes and `restartPolicy`), an ECS task definition fragment and a compose service with `restart: unless-stopped`. Each also names the rollback: point the base URL back at the provider.

### `pansophical env`

```
pansophical env [--format sh|dotenv|powershell] [--provider P] [--otlp URL] URL...
```

Prints the variables that point an agent at one or more running proxies, for example `eval "$(pansophical env http://127.0.0.1:7080)"`, or `--format dotenv` for a compose `env_file`.

- For each URL it reads `/healthz` to learn the provider and whether OTLP is on, then prints `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL` or `OLLAMA_HOST` with the URL as given (the address the agent uses, which may differ from the proxy's listen address), plus `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_INSECURE=true` when the proxy receives OTLP.
- With `--provider` (and `--otlp`), it prints without contacting anything, for writing a manifest before the proxy exists.
- Only `http` URLs, a 3-second timeout, and the reply is capped at 64 KiB. Values are quoted for the chosen shell.

### Identity reported by the app

Applies to every model call, in `record` and in `proxy`.

| Source | Where it is read |
| --- | --- |
| Header named by the customer | `--identity-header NAME`, repeatable, or `PANSOPHICAL_IDENTITY_HEADERS=A,B` for containers. Request header, first value |
| OpenAI `safety_identifier` | Chat Completions and Responses request body |
| OpenAI `user` | Chat Completions and Responses request body (older field, still sent by many apps) |
| `metadata.user_id` | Anthropic Messages request body; also OpenAI `metadata.user_id` when present |

- `on_behalf_of` on the `model_call` record (and the tool records that come from the same call) is the first value found, in the order of the table and, for headers, the order given. `verified` is always `false`.
- The body gets `reported_identity`: every value found, as `{source, id}`, at most 8, where source is `header:<Name>`, `openai.safety_identifier`, `openai.user` or `metadata.user_id`.
- Values are scrubbed for secrets, stripped of control characters and capped at 256 bytes.
- Credential headers (`Authorization`, `x-api-key`, `Cookie` and the rest of the scrubber's list) are refused as identity headers at start, so a misconfiguration cannot copy a key into the record.
- A config file (the plan's `identity_headers: [X-Helpdesk-Operator]`) waits until there is a second setting that needs one; a flag and an environment variable cover sidecars and laptops now, and a config file will read into the same option.
- MCP sessions do not read identity yet; MCP has no standard field for it. Revisit with the Guard MCP gateway.

## Data classification

| Data | Class | Where | Rule |
| --- | --- | --- | --- |
| Provider, upstream host, listen address, health state, counts | C1 | record, `/healthz` | Always |
| Identity values reported by the app (user IDs, operator names, sometimes an email) | C2 | record (`on_behalf_of`, `reported_identity`) | Kept in the record because showing who asked is the point; capped and scrubbed. Docs advise apps to send opaque IDs, as OpenAI also recommends. `report --redact` (group 3) replaces them |
| Bodies | C2 | blobs, local | As in 0003 |
| API keys, auth headers | C3 | never written | Scrubber, as in 0003; credential headers cannot be configured as identity headers |

## Threat model

| Threat | Mitigation |
| --- | --- |
| Another process on the host adds calls to the recording (no path secret) | Loopback by default; non-loopback needs `--listen` and prints a warning; the proxy adds no credentials, so it is no relay for anyone without a key; records are what was seen on that port |
| The proxy is used to reach other hosts | The one upstream is fixed at start; the request path is joined onto it, never used as a URL |
| Identity spoofing (an app or user sends someone else's ID) | Always `verified: false` and labelled as reported by the app; proving identity is Guard's job |
| Identity header misconfigured to a credential header | Refused at start |
| Hostile or huge identity values | 256-byte cap, control characters removed, scrubbed, at most 8 values |
| `/healthz` leaks data | Returns only provider, session name, health, counts and the OTLP address; no upstream URL or headers |
| `env` used against a hostile URL | Only http, 3-second timeout, 64 KiB cap, only known fields used, values shell-quoted |

## Failure modes

- Upstream down: the agent gets the upstream's error, or 502 when it cannot be reached; recorded as an error (as 0003).
- Disk full or folder not writable: forwarding goes on, `/healthz` says `degraded`, one gap record when writing works again (as 0003).
- Proxy process killed: the platform restarts it (restart policy, `/healthz` liveness probe). The killed run's session stays unsealed; sealing it on the next start is in the hardening weeks (plan: "restart from a crashed session").
- Port already in use: exits at start with a clear message and exit code 2, before any session is created.
- SIGTERM with a long stream in flight: the stream gets up to 25 seconds, then is cut; the exchange is recorded with its error.
- `env` cannot reach the proxy: prints an error naming the URL and exits 2; nothing is printed to stdout, so `eval` does nothing.

## Performance

Same forwarding path as `record` (0003): one extra hop on loopback, target under 5 ms p99 per call added. Identity reading looks at a few headers and the fields already parsed from the request body, so it adds no extra decode. `/healthz` reads counters only.

## Test plan

- `proxy` end to end: run the binary with `--upstream` pointed at a fake provider for each of OpenAI, Anthropic (path joining) and Ollama; check pass-through byte for byte, `/healthz`, records, `process_start`/`process_exit`, SIGTERM drain and seal, `verify`.
- Provider inference table; `--listen` warning for non-loopback; port in use.
- `--otlp`: spans recorded in the proxy's session.
- `env`: each format, quoting of hostile values, offline mode, an unreachable URL, an oversized or malformed `/healthz` reply.
- Identity: each source, priority order, header from flag and from the environment variable, credential header refused, cap and control characters, `on_behalf_of.verified == false`, the tool records carry it too.
- Secrets: fake keys in headers, bodies and identity values never appear in the session.

## Alternatives considered

- **Several upstreams on one port under path prefixes (`/openai`, `/anthropic`):** one sidecar per agent, but base URLs need the prefix and the provider choice moves into the path. One upstream per process is simpler to explain and to probe.
- **A path secret, read from a file or variable:** possible later if users run the proxy on shared hosts. In a pod it adds a secret to manage for little gain.
- **Refuse non-loopback `--listen`, as `mcp --http` does:** breaks docker compose, the most common local setup after `record`.
- **A config file now:** one setting does not justify a format and a parser; see "Identity reported by the app".
- **Hash identity values at record time:** hides who asked, which is the point of the field. Redaction belongs to the shareable copy (`report --redact`).

## Rollout and rollback

New commands and a new flag only; `record` behaves as before unless `--identity-header` is set, and model calls gain `on_behalf_of` only when the app already sends one of the fields. Rollback: revert the PR; sidecar users point the base URL back at the provider.
