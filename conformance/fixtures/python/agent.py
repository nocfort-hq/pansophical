# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
"""Conformance fixture agent: a minimal tool loop on an official provider SDK.

    python agent.py MODE      MODE: openai-chat, openai-chat-stream, openai-responses,
                              openai-responses-stream, anthropic, anthropic-stream

It talks to whatever OPENAI_BASE_URL / ANTHROPIC_BASE_URL say (pansophical record
points them at its proxy, which forwards to the scripted model). Every tool it
runs is appended to $CONFORMANCE_TOOL_LOG as one JSON line: the answer key.
"""
import json
import os
import sys

LOG = os.environ["CONFORMANCE_TOOL_LOG"]
PROMPT = "Use the tools."


def run_tool(call_id, name, args):
    """Runs a deterministic local tool and logs it. Returns (output, is_error)."""
    if name == "add":
        out, err = str(args["a"] + args["b"]), False
    elif name == "lookup":
        out, err = "sunny in " + args["city"], False
    else:
        out, err = "error: " + str(args.get("reason", "unknown tool")), True
    with open(LOG, "a", encoding="utf-8") as f:
        f.write(json.dumps({"id": call_id, "name": name, "arguments": args, "output": out, "is_error": err}) + "\n")
    return out, err


SCHEMA = {
    "add": {"a": {"type": "integer"}, "b": {"type": "integer"}},
    "lookup": {"city": {"type": "string"}},
    "fail": {"reason": {"type": "string"}},
}


def openai_chat(stream):
    from openai import OpenAI

    client = OpenAI(api_key="conformance")
    tools = [{"type": "function", "function": {"name": n, "description": n,
              "parameters": {"type": "object", "properties": p}}} for n, p in SCHEMA.items()]
    msgs = [{"role": "user", "content": PROMPT}]
    for _ in range(10):
        if stream:
            calls, text = {}, ""
            for chunk in client.chat.completions.create(model="scripted", messages=msgs, tools=tools, stream=True,
                                                        stream_options={"include_usage": True}):
                for ch in chunk.choices:
                    text += ch.delta.content or ""
                    for tc in ch.delta.tool_calls or []:
                        c = calls.setdefault(tc.index, {"id": "", "name": "", "arguments": ""})
                        c["id"] = tc.id or c["id"]
                        c["name"] = (tc.function and tc.function.name) or c["name"]
                        c["arguments"] += (tc.function and tc.function.arguments) or ""
            calls = [calls[i] for i in sorted(calls)]
        else:
            m = client.chat.completions.create(model="scripted", messages=msgs, tools=tools).choices[0].message
            text = m.content or ""
            calls = [{"id": t.id, "name": t.function.name, "arguments": t.function.arguments} for t in m.tool_calls or []]
        if not calls:
            return text
        msgs.append({"role": "assistant", "content": None, "tool_calls": [
            {"id": c["id"], "type": "function", "function": {"name": c["name"], "arguments": c["arguments"]}}
            for c in calls]})
        for c in calls:
            out, _ = run_tool(c["id"], c["name"], json.loads(c["arguments"]))
            msgs.append({"role": "tool", "tool_call_id": c["id"], "content": out})
    raise SystemExit("step limit")


def openai_responses(stream):
    from openai import OpenAI

    client = OpenAI(api_key="conformance")
    tools = [{"type": "function", "name": n, "description": n,
              "parameters": {"type": "object", "properties": p}} for n, p in SCHEMA.items()]
    items = [{"role": "user", "content": PROMPT}]
    for _ in range(10):
        kw = dict(model="scripted", input=items, tools=tools, store=False)
        if stream:
            with client.responses.stream(**kw) as s:
                for _event in s:
                    pass
                resp = s.get_final_response()
        else:
            resp = client.responses.create(**kw)
        calls = [o for o in resp.output if o.type == "function_call"]
        if not calls:
            return resp.output_text
        for o in resp.output:
            items.append(o.model_dump(exclude_none=True))
        for c in calls:
            out, _ = run_tool(c.call_id, c.name, json.loads(c.arguments))
            items.append({"type": "function_call_output", "call_id": c.call_id, "output": out})
    raise SystemExit("step limit")


def anthropic_messages(stream):
    import anthropic

    client = anthropic.Anthropic(api_key="conformance")
    tools = [{"name": n, "description": n, "input_schema": {"type": "object", "properties": p}}
             for n, p in SCHEMA.items()]
    msgs = [{"role": "user", "content": PROMPT}]
    for _ in range(10):
        kw = dict(model="scripted", max_tokens=1024, messages=msgs, tools=tools)
        if stream:
            with client.messages.stream(**kw) as s:
                for _text in s.text_stream:
                    pass
                msg = s.get_final_message()
        else:
            msg = client.messages.create(**kw)
        uses = [b for b in msg.content if b.type == "tool_use"]
        if not uses:
            return "".join(b.text for b in msg.content if b.type == "text")
        msgs.append({"role": "assistant", "content": [b.model_dump(exclude_none=True) for b in msg.content]})
        results = []
        for u in uses:
            out, err = run_tool(u.id, u.name, u.input)
            results.append({"type": "tool_result", "tool_use_id": u.id, "content": out, "is_error": err})
        msgs.append({"role": "user", "content": results})
    raise SystemExit("step limit")


MODES = {
    "openai-chat": lambda: openai_chat(False),
    "openai-chat-stream": lambda: openai_chat(True),
    "openai-responses": lambda: openai_responses(False),
    "openai-responses-stream": lambda: openai_responses(True),
    "anthropic": lambda: anthropic_messages(False),
    "anthropic-stream": lambda: anthropic_messages(True),
}

if __name__ == "__main__":
    print(MODES[sys.argv[1]]())
