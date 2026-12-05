# Record MCP servers

`pansophical mcp` sits in front of one MCP server and records what an agent does through it. Messages pass through unchanged, byte for byte.

## Stdio servers

Put `pansophical mcp --` in front of the server's command in your MCP client's settings:

```json
{
  "mcpServers": {
    "files": {
      "command": "pansophical",
      "args": ["mcp", "--", "npx", "@modelcontextprotocol/server-filesystem", "/home/me/work"]
    }
  }
}
```

This works the same in Claude Desktop, Claude Code, Cursor, VS Code or your own agent code, because only the command changes. `pansophical mcp` exits with the server's exit code.

## HTTP servers

```sh
pansophical mcp --http https://mcp.example.com/mcp
# prints a local URL such as http://127.0.0.1:53817/mcp; give that to your client
```

It proxies a Streamable HTTP MCP server and listens on loopback only (`--listen` picks the port). Ctrl-C stops it and seals the recording. The old HTTP+SSE transport (2024-11-05) is passed through, but its endpoint event is not rewritten.

## What is recorded

- `initialize`: client and server names, versions and capabilities.
- `tools/list`: every tool's name, description and schema, with a fingerprint. When a tool's definition changes between lists, the record says so. A changed description is how tool poisoning shows up.
- `tools/call`: each call matched to its result by ID, including errors and results that arrive out of order.
- Other requests in both directions, such as resources, prompts and sampling requests from the server.

A stdio line longer than 32 MiB is passed through in full but recorded as truncated.

## Inside `record`

When your agent starts MCP servers itself and runs under `pansophical record`, each `pansophical mcp` child writes its own recording and names the parent recording in `process_start`, so the report can show them together.

## Flags

`--out`, `--key`, `--encrypt-to`, `--no-encrypt`, `--no-report`, `--queue-size` (default 1,024 messages) and `--require-record` work as in `record`. With `--require-record`, stdio clients get a JSON-RPC error (code -32000) while recording is broken, and notifications are held back. `--require-durable-out` applies with `--http`. See the [Command reference](reference.md).
