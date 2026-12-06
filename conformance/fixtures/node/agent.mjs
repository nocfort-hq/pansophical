// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0
//
// Conformance fixture agent on the official OpenAI Node SDK.
//   node agent.mjs openai-chat | openai-chat-stream | azure-chat | azure-chat-stream
// Every tool it runs is appended to $CONFORMANCE_TOOL_LOG (the answer key).
import { appendFileSync } from "node:fs";
import OpenAI, { AzureOpenAI } from "openai";

const LOG = process.env.CONFORMANCE_TOOL_LOG;
const mode = process.argv[2];
const stream = mode.endsWith("-stream");
const azure = mode.startsWith("azure");
// A recognisable fake key: the tests search the whole recording for it (it must never be there).
const SECRET = "sk-conformance-secret-7f3a9c1d5e2b";

function runTool(id, name, args) {
  let output, isError = false;
  if (name === "add") output = String(args.a + args.b);
  else if (name === "lookup") output = `sunny in ${args.city}`;
  else { output = `error: ${args.reason ?? "unknown tool"}`; isError = true; }
  appendFileSync(LOG, JSON.stringify({ id, name, arguments: args, output, is_error: isError }) + "\n");
  return output;
}

const schema = { add: { a: { type: "integer" }, b: { type: "integer" } }, lookup: { city: { type: "string" } },
  fail: { reason: { type: "string" } } };
const tools = Object.entries(schema).map(([name, properties]) =>
  ({ type: "function", function: { name, description: name, parameters: { type: "object", properties } } }));

// The Azure client ignores OPENAI_BASE_URL, so it is pointed at the proxy by hand, as a customer would.
const endpoint = process.env.OPENAI_BASE_URL.replace(/\/$/, "").replace(/\/v1$/, "");
if (azure) delete process.env.OPENAI_BASE_URL; // the Azure client refuses a base URL next to an endpoint
const client = azure
  ? new AzureOpenAI({ endpoint, apiKey: SECRET, apiVersion: "2024-10-21", deployment: "scripted" })
  : new OpenAI({ apiKey: SECRET });
const messages = [{ role: "user", content: "Use the tools." }];
for (let step = 0; step < 10; step++) {
  let calls = [], text = "";
  if (stream) {
    const byIndex = new Map();
    const s = await client.chat.completions.create({ model: "scripted", messages, tools, stream: true,
      stream_options: { include_usage: true } });
    for await (const chunk of s) {
      for (const ch of chunk.choices) {
        text += ch.delta.content ?? "";
        for (const tc of ch.delta.tool_calls ?? []) {
          const c = byIndex.get(tc.index) ?? { id: "", name: "", arguments: "" };
          c.id = tc.id ?? c.id; c.name = tc.function?.name ?? c.name; c.arguments += tc.function?.arguments ?? "";
          byIndex.set(tc.index, c);
        }
      }
    }
    calls = [...byIndex.keys()].sort((a, b) => a - b).map((i) => byIndex.get(i));
  } else {
    const m = (await client.chat.completions.create({ model: "scripted", messages, tools })).choices[0].message;
    text = m.content ?? "";
    calls = (m.tool_calls ?? []).map((t) => ({ id: t.id, name: t.function.name, arguments: t.function.arguments }));
  }
  if (calls.length === 0) { console.log(text); process.exit(0); }
  messages.push({ role: "assistant", content: null, tool_calls: calls.map((c) =>
    ({ id: c.id, type: "function", function: { name: c.name, arguments: c.arguments } })) });
  for (const c of calls) messages.push({ role: "tool", tool_call_id: c.id, content: runTool(c.id, c.name, JSON.parse(c.arguments)) });
}
console.error("step limit");
process.exit(1);
