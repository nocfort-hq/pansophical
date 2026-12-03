# 0005. MCP proxy: `pansophical mcp` for stdio and HTTP servers

Status: Proposed
Date: 2026-12-03

## Context

Group 2 of the v0.1 plan. Agents increasingly reach their tools through MCP servers. The model proxy (0003) sees a tool call only as text inside a model response, and OpenTelemetry (0004) only when the app reports it. An MCP proxy sees each tool list and tool call on the wire, with the real arguments and results. PRD 4.9 says the MCP proxy framing is built once here and reused by the Guard gateway and sidecar.

Users: the same as 0003. A typical case is a platform engineer who wants to know what a coding agent or a support agent did through its MCP servers.

## Decision

### Commands

| Command | Does |
| --- | --- |
| `pansophical mcp [--out DIR] [--key FILE] -- CMD [ARGS]` | Runs a stdio MCP server as its child. The MCP client starts `pansophical mcp -- npx some-server` in place of `npx some-server`. Bytes pass through both ways unchanged; every message is recorded. Exits with the server's exit code |
| `pansophical mcp --http URL [--listen ADDR] [--out DIR] [--key FILE]` | Reverse proxy for a Streamable HTTP MCP server. Prints a local URL to give the client in place of URL. Runs until stopped (Ctrl-C), then seals the recording |

Each run is one session in the same folder and format as `record`, so `verify` and `sessions` work unchanged. When `pansophical mcp` runs inside `pansophical record` (the agent starts it as a child), `record` passes its session name in `PANSOPHICAL_PARENT_SESSION`, and the MCP session writes it in `process_start`, so the report (group 3) can show both together. One chain has one writer, so they stay two chains.

### Pass-through first

- stdio: three relays (stdin to the server, the server's stdout to ours, its stderr to ours). MCP stdio messages are one JSON-RPC message per line. The relay copies bytes as they come and, separately, cuts a copy into lines for the recorder. A line longer than 32 MiB is passed through in full but recorded as truncated.
- HTTP: the reverse proxy from 0003 (flushing, bounded copies), with one route to the given URL behind a 128-bit path secret. POST bodies may be one message or a batch; replies may be JSON or an SSE stream; GET opens a server-to-client SSE stream. All are parsed from the copies after forwarding. The `Mcp-Session-Id` header is passed through unchanged.
- The relay never waits on the recorder: copies go through the same bounded queue (1,024), and drops become `adr.gap` records.

### What is recorded

| Type | When | Key fields |
| --- | --- | --- |
| `pansophical.mcp_initialize` | `initialize` request and its result | client name and version, server name and version, protocol version, server capabilities (names only) |
| `pansophical.mcp_tool_list` | `tools/list` result | tool names, a hash per tool definition, a hash of the whole list, `changed` and the previous list hash when the list differs from the last one seen |
| `pansophical.mcp_tool_call` | `tools/call` request matched to its result or error by ID | tool name, argument hash, result hash and size, `isError`, JSON-RPC error code, latency, request and response blobs |
| `pansophical.mcp_request` | any other request with a result (resources/read, prompts/get, sampling/createMessage from the server...) | method, direction, latency, error code, blobs |
| `pansophical.mcp_notification` | `notifications/tools/list_changed`, `notifications/cancelled` | method, direction |

- Requests are matched to responses by ID separately for each direction, because servers also send requests to clients (sampling, elicitation, roots). Responses can arrive in any order. A request with no response when the session ends is recorded with `outcome: "no_response"` in its body. At most 10,000 requests wait for a response; beyond that a request is recorded at once with `outcome: "too_many_pending"`, so a peer that never answers cannot grow memory without bound.
- Other notifications (progress, logging) are counted in `process_exit`, not recorded one by one.
- `action.target` is `mcp:<server name>`; `actor` is the MCP client's name from `initialize` (`verified: false`); `decision.outcome` is `observed`.
- The tool list hash makes a changed tool description visible. A server that changes what a tool says it does after the client approved it is a known MCP attack.

## Data classification

| Data | Class | Where | Rule |
| --- | --- | --- | --- |
| Method names, tool names, IDs, hashes, timings, server and client names | C1 | record | Always |
| Tool arguments and results, resource contents, prompts | C2 | blobs, local | Kept, scrubbed for credentials, as in 0003 |
| Tokens in `Authorization` headers (HTTP) or in arguments | C3 | never written | Header scrubber; secret patterns in bodies |

## Threat model

| Threat | Mitigation |
| --- | --- |
| Hostile server output crashes the recorder | Parsing is on the recorder goroutine with recovery; parser fuzzed; a panic becomes a gap |
| Huge messages exhaust memory | 32 MiB copy cap per message; the relay itself streams |
| Recorder slows the agent | Copy, then queue; the relay never blocks on it |
| Another local process uses the HTTP proxy as a relay | 127.0.0.1 by default, path secret, the one upstream is fixed at start |
| `--listen` on a non-local address exposes the server | Refused unless the address is a loopback one; documented |
| Tool description changes after approval | Recorded with `changed: true` and both hashes |
| Secrets in arguments or results | Scrubber before writing; test with fake keys |

## Failure modes

- Server crashes: its exit code is passed back to the client's view (the process ends); the session is sealed with the code recorded.
- Client closes stdin: we close the server's stdin and wait for it to exit, as the client would.
- HTTP upstream down: the client gets 502, recorded as an error.
- Malformed JSON-RPC: passed through untouched; recorded as `mcp_request` with method `unparsed` and the blob.
- Disk full: as in 0003, one gap when writing works again.

## Performance

stdio relay adds one pipe hop and a memory copy per message; target under 1 ms per message. Measured (`BenchmarkRelay`, 1 KiB messages): under 1 µs per message for the copy into the recorder.

## Test plan

- stdio: a test MCP server (a helper process) that answers initialize, tools/list (twice, with a changed description the second time), tools/call (with one result out of order and one error), and sends a sampling request to the client. Check byte-for-byte pass-through, records, matching, the `changed` flag, exit code passthrough and `verify`.
- HTTP: a test Streamable HTTP server answering with JSON and with SSE, plus a GET stream; batches; session ID header.
- Secrets in arguments and in the Authorization header never appear in the session.
- Fuzz the JSON-RPC line parser and the SSE splitting.
- Benchmark the stdio relay.

## Alternatives considered

- **Record MCP inside `record` by rewriting the agent's MCP config:** every client stores it differently (Claude Desktop, Cursor, VS Code, agent code). Wrapping the server command works for all of them and is one line of config.
- **Old HTTP+SSE transport (2024-11-05):** deprecated in the MCP spec; its POST requests still pass through the HTTP proxy and are recorded, but the separate endpoint event is not rewritten. Revisit if users ask.
- **One chain for `record` and its MCP children:** needs a shared writer across processes; the parent link gives the same view in the report with no locking.

## Rollout and rollback

New command only. Rollback: revert the PR; users go back to starting the server directly.
