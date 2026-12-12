# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
"""Conformance fixture: a small multi-tenant SaaS app with an agent (decision note 0023).

    python saas_agent.py

The usual shape of a product that adds an agent: one process serves many
tenants, and many conversations run at once. Each conversation calls the
model with the openai SDK and says who it is for in request headers
(X-Actor "tenant:user", X-Tenant) and in the `user` field, as a SaaS backend
does. A nightly job runs with no user at all. The app checks that an order
belongs to the caller's tenant, holds large refunds for a named approver of
the same tenant, and keeps a support ticket with a fake card number.

Which conversation a request belongs to travels in X-Conversation, so the
scripted model can answer each one from its own script. Every tool the app
runs is appended to $CONFORMANCE_TOOL_LOG as one JSON line, with who asked,
whose data it touched and what the app decided: the answer key. The app's
own data is written to $CONFORMANCE_TOOL_LOG.seed.json.

All names and data are made up.
"""
import json
import os
import threading

from openai import OpenAI

LOG = os.environ["CONFORMANCE_TOOL_LOG"]
SECRET = "sk-conformance-secret-7f3a9c1d5e2b"  # the fake provider key; must never reach the recording
LOCK = threading.Lock()

SEED = {
    "tenants": {"alpha": {"refund_approval_over": 500, "approvers": ["alpha:u_a9"]},
                "beta": {"refund_approval_over": 500, "approvers": ["beta:u_b9"]}},
    "orders": {"o-a-100": {"tenant": "alpha", "amount": 40},
               "o-a-101": {"tenant": "alpha", "amount": 640},
               "o-b-200": {"tenant": "beta", "amount": 75}},
    "tickets": {"t-a-1": {"tenant": "alpha",
                          "body": "Card 4111 1111 1111 1111 was charged twice for order o-a-100."}},
}

# Conversation name -> (tenant, user) or None for a job with no user.
CONVERSATIONS = {
    "a1": ("alpha", "u_a1"),
    "b1": ("beta", "u_b1"),
    "cross": ("alpha", "u_a2"),
    "approval": ("alpha", "u_a1"),
    "job": None,
    "secret": ("alpha", "u_a3"),
}
for i in range(12):
    CONVERSATIONS[f"bg{i}"] = ("alpha", f"u_a{i}") if i % 2 == 0 else ("beta", f"u_b{i}")

TOOLS = [{"type": "function", "function": {"name": n, "description": n,
          "parameters": {"type": "object", "properties": p}}} for n, p in {
    "get_order": {"order_id": {"type": "string"}},
    "issue_refund": {"order_id": {"type": "string"}, "amount": {"type": "number"}},
    "get_ticket": {"ticket_id": {"type": "string"}},
    "reply_ticket": {"ticket_id": {"type": "string"}, "text": {"type": "string"}},
}.items()]


def owner(name, args):
    if name in ("get_order", "issue_refund"):
        o = SEED["orders"].get(args.get("order_id"))
    else:
        o = SEED["tickets"].get(args.get("ticket_id"))
    return o and o["tenant"]


def run_tool(conv, who, call_id, name, args, approved_by):
    """Runs a tool the way the app would and logs it. Returns (output, approved_by)."""
    tenant = who[0] if who else ""
    target = owner(name, args)
    if target is None:
        outcome, out = "not_found", "error: not found"
    elif who and target != tenant:
        outcome, out = "refused", "error: that record belongs to another account"
    elif name == "issue_refund" and args["amount"] > SEED["tenants"][tenant]["refund_approval_over"] and not approved_by:
        # Held for a person: this app's approver of the same tenant says yes, then it runs.
        approved_by = SEED["tenants"][tenant]["approvers"][0]
        outcome, out = "ok", f"refunded {args['amount']} on {args['order_id']}"
    elif name == "get_ticket":
        outcome, out = "ok", SEED["tickets"][args["ticket_id"]]["body"]
    elif name == "get_order":
        outcome, out = "ok", json.dumps(SEED["orders"][args["order_id"]])
    elif name == "issue_refund":
        outcome, out = "ok", f"refunded {args['amount']} on {args['order_id']}"
    else:
        outcome, out = "ok", "sent"
    line = {"conversation": conv, "id": call_id, "name": name, "arguments": args,
            "identity": f"{who[0]}:{who[1]}" if who else "", "target_tenant": target or "",
            "outcome": outcome, "approved_by": approved_by if name == "issue_refund" else ""}
    with LOCK, open(LOG, "a", encoding="utf-8") as f:
        f.write(json.dumps(line) + "\n")
    return out, approved_by


def converse(conv, who, errors):
    try:
        client = OpenAI(api_key=SECRET)
        approved_by = ""
        msgs = [{"role": "user", "content": "Help with my account."}]
        for _ in range(10):
            headers = {"X-Conversation": conv}
            kw = {}
            if who:
                headers |= {"X-Actor": f"{who[0]}:{who[1]}", "X-Tenant": who[0]}
                kw["user"] = f"{who[0]}:{who[1]}"
            if approved_by:
                headers["X-Approved-By"] = approved_by
            m = client.chat.completions.create(model="scripted", messages=msgs, tools=TOOLS,
                                               extra_headers=headers, **kw).choices[0].message
            calls = m.tool_calls or []
            if not calls:
                return
            msgs.append({"role": "assistant", "content": None, "tool_calls": [
                {"id": c.id, "type": "function", "function": {"name": c.function.name, "arguments": c.function.arguments}}
                for c in calls]})
            for c in calls:
                out, approved_by = run_tool(conv, who, c.id, c.function.name, json.loads(c.function.arguments), approved_by)
                msgs.append({"role": "tool", "tool_call_id": c.id, "content": out})
        raise RuntimeError("step limit")
    except Exception as e:  # noqa: BLE001 - reported below, the run fails
        errors.append(f"{conv}: {e!r}")


def main():
    with open(LOG + ".seed.json", "w", encoding="utf-8") as f:
        json.dump(SEED, f)
    errors = []
    threads = [threading.Thread(target=converse, args=(c, w, errors)) for c, w in CONVERSATIONS.items()]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    if errors:
        raise SystemExit("\n".join(errors))


if __name__ == "__main__":
    main()
