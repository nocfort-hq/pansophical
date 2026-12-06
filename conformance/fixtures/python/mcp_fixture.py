# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
"""Conformance fixture for MCP, on the official MCP Python SDK.

    python mcp_fixture.py server-stdio          an MCP server on stdio
    python mcp_fixture.py server-http PORT      a Streamable HTTP MCP server on 127.0.0.1:PORT/mcp
    python mcp_fixture.py client-stdio CMD...   a client that runs CMD as its stdio server
    python mcp_fixture.py client-http URL       a client for a Streamable HTTP server

The server appends every tool it runs to $CONFORMANCE_TOOL_LOG (the answer key).
The client lists the tools, then calls add, lookup and fail (fail returns an error).
"""
import asyncio
import json
import os
import sys

CALLS = [("add", {"a": 2, "b": 3}), ("lookup", {"city": "Zürich"}), ("fail", {"reason": "boom"})]


def server(transport, port=0):
    from mcp.server.fastmcp import FastMCP

    app = FastMCP("conformance", host="127.0.0.1", port=port, log_level="WARNING")

    def log(name, args, output, is_error):
        with open(os.environ["CONFORMANCE_TOOL_LOG"], "a", encoding="utf-8") as f:
            f.write(json.dumps({"name": name, "arguments": args, "output": output, "is_error": is_error}) + "\n")

    @app.tool()
    def add(a: int, b: int) -> str:
        """Add two numbers."""
        log("add", {"a": a, "b": b}, str(a + b), False)
        return str(a + b)

    @app.tool()
    def lookup(city: str) -> str:
        """Weather for a city."""
        log("lookup", {"city": city}, "sunny in " + city, False)
        return "sunny in " + city

    @app.tool()
    def fail(reason: str) -> str:
        """Always fails."""
        log("fail", {"reason": reason}, "error: " + reason, True)
        raise ValueError("error: " + reason)

    app.run(transport=transport)


async def client(read, write):
    from mcp import ClientSession

    async with ClientSession(read, write) as s:
        await s.initialize()
        await s.list_tools()
        for name, args in CALLS:
            await s.call_tool(name, args)


async def client_stdio(cmd):
    from mcp import StdioServerParameters
    from mcp.client.stdio import stdio_client

    params = StdioServerParameters(command=cmd[0], args=cmd[1:], env=dict(os.environ))
    async with stdio_client(params) as (read, write):
        await client(read, write)


async def client_http(url):
    from mcp.client.streamable_http import streamablehttp_client

    async with streamablehttp_client(url) as (read, write, _):
        await client(read, write)


if __name__ == "__main__":
    mode = sys.argv[1]
    if mode == "server-stdio":
        server("stdio")
    elif mode == "server-http":
        server("streamable-http", int(sys.argv[2]))
    elif mode == "client-stdio":
        asyncio.run(client_stdio(sys.argv[2:]))
    elif mode == "client-http":
        asyncio.run(client_http(sys.argv[2]))
    else:
        raise SystemExit("unknown mode " + mode)
