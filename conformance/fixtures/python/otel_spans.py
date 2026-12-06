# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
"""Conformance fixture for OpenTelemetry intake, on the official OpenTelemetry SDK.

Sends one agent span with a GenAI chat span and two execute_tool spans under it
to whatever OTEL_EXPORTER_OTLP_ENDPOINT says (pansophical record sets it), over
OTLP/HTTP (protobuf) by default or over OTLP/gRPC with the argument "grpc". The
span list it sent goes to $CONFORMANCE_TOOL_LOG as the answer key.
"""
import json
import os
import sys

from opentelemetry import trace
if len(sys.argv) > 1 and sys.argv[1] == "grpc":
    from opentelemetry.exporter.otlp.proto.grpc.trace_exporter import OTLPSpanExporter
else:
    from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor

provider = TracerProvider(resource=Resource.create({"service.name": "conformance"}))
provider.add_span_processor(SimpleSpanProcessor(OTLPSpanExporter()))
tracer = provider.get_tracer("conformance")
sent = []


def span(name, attrs):
    sent.append({"name": name, "operation": attrs["gen_ai.operation.name"],
                 "tool": attrs.get("gen_ai.tool.name"), "arguments": attrs.get("gen_ai.tool.call.arguments")})
    return tracer.start_as_current_span(name, attributes=attrs)


with span("invoke_agent conformance", {"gen_ai.operation.name": "invoke_agent", "gen_ai.agent.name": "conformance"}):
    with span("chat scripted", {"gen_ai.operation.name": "chat", "gen_ai.system": "openai",
                                "gen_ai.request.model": "scripted", "gen_ai.usage.input_tokens": 100,
                                "gen_ai.usage.output_tokens": 20}):
        pass
    for tool, args in (("add", '{"a":2,"b":3}'), ("lookup", '{"city":"Zürich"}')):
        with span("execute_tool " + tool, {"gen_ai.operation.name": "execute_tool", "gen_ai.tool.name": tool,
                                           "gen_ai.tool.call.arguments": args}):
            pass

provider.shutdown()
with open(os.environ["CONFORMANCE_TOOL_LOG"], "a", encoding="utf-8") as f:
    for s in sent:
        f.write(json.dumps(s, ensure_ascii=False) + "\n")
