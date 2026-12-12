#!/usr/bin/env python3
# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
"""A detector for `pansophical record --redact-model`, backed by GLiNER-PII.

    pip install gliner
    python3 gliner-detector.py                       # http://127.0.0.1:8787
    pansophical record --redact-model http://127.0.0.1:8787 -- python agent.py

It speaks the detector protocol in docs/redaction.md and listens on this
machine only. The first start downloads the model (about 200 MB) from Hugging
Face; set GLINER_MODEL to a local folder to run offline.

Environment:
  GLINER_MODEL         model id or folder (default knowledgator/gliner-pii-base-v1.0)
  GLINER_MODEL_SHA256  hash to report in /info, so recordings say which model
                       masked them (compute it with `sha256sum` on the weights)
  GLINER_LABELS        comma separated labels to look for
  GLINER_THRESHOLD     0 to 1, default 0.5 (lower finds more, and over-masks more)
  PORT                 default 8787
"""
import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from gliner import GLiNER

MODEL = os.environ.get("GLINER_MODEL", "knowledgator/gliner-pii-base-v1.0")
LABELS = [l.strip() for l in os.environ.get(
    "GLINER_LABELS",
    "person,email,phone number,address,date of birth,credit card number,"
    "bank account number,passport number,social security number,medical condition",
).split(",") if l.strip()]
THRESHOLD = float(os.environ.get("GLINER_THRESHOLD", "0.5"))
INFO = {"name": MODEL, "version": "gliner", "sha256": os.environ.get("GLINER_MODEL_SHA256", "")}

model = GLiNER.from_pretrained(MODEL)


class Handler(BaseHTTPRequestHandler):
    def _send(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path == "/info":
            self._send(200, INFO)
        else:
            self._send(404, {"error": "not found"})

    def do_POST(self):
        if self.path != "/detect":
            return self._send(404, {"error": "not found"})
        try:
            n = int(self.headers.get("Content-Length", "0"))
            text = json.loads(self.rfile.read(n))["text"]
            found = model.predict_entities(text, LABELS, threshold=THRESHOLD)
        except Exception as e:  # report, never guess: Pansophical fails closed
            return self._send(500, {"error": str(e)})
        # GLiNER reports start and end in characters, which is what the protocol wants.
        self._send(200, {"entities": [
            {"start": f["start"], "end": f["end"], "label": f["label"], "score": f.get("score")}
            for f in found]})

    def log_message(self, *args):  # the text is personal data: log nothing
        pass


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(os.environ.get("PORT", "8787"))), Handler).serve_forever()
