#!/usr/bin/env bash
# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# Downloads what the Java conformance fixture needs into the local Maven
# repository before the tests run, so TestLangChain4j does not depend on
# Maven Central answering during the test. Maven Central sometimes answers
# CI runners with 429 Too Many Requests; this retries with a growing wait.
# Does nothing when Maven is not installed (the test then skips).
set -euo pipefail
cd "$(dirname "$0")/.."

if ! command -v mvn >/dev/null 2>&1; then
  echo "mvn not found; skipping"
  exit 0
fi

pom=conformance/fixtures/java/pom.xml
for attempt in 1 2 3 4 5; do
  if mvn -B -q -f "$pom" \
    -Daether.connector.http.retryHandler.count=5 \
    -Daether.connector.http.retryHandler.interval=10000 \
    dependency:go-offline compile; then
    exit 0
  fi
  if [ "$attempt" -lt 5 ]; then
    wait=$((attempt * 30))
    echo "Maven download failed (attempt $attempt); retrying in ${wait}s" >&2
    sleep "$wait"
  fi
done
echo "Maven download failed after 5 attempts" >&2
exit 1
