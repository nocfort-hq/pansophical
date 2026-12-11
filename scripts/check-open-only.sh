#!/usr/bin/env bash
# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# Keeps this repository open source only. Fails when:
#   1. a tracked file carries a proprietary licence marker;
#   2. go.mod or a Go file depends on another module under github.com/nocfort-hq/,
#      since every other NOCFort module is private or may become so;
#   3. a Go file lacks the Apache-2.0 licence header.
# Pansophical must build and run with nothing but public dependencies.
set -euo pipefail
cd "$(dirname "$0")/.."

fail=0
self='github.com/nocfort-hq/pansophical'
# Assembled from parts so this script does not match itself.
marker="LicenseRef-NOCFort-""Proprietary"

hits="$(git ls-files -z | xargs -0 -r grep -nIF -- "$marker" || true)"
if [ -n "$hits" ]; then
  echo "$hits"
  echo "FAIL: proprietary licence marker in an open-source file" >&2
  fail=1
fi

hits="$(grep -nE 'github\.com/nocfort-hq/' go.mod go.sum | grep -vE "${self}([[:space:]]|$)" || true)"
if [ -n "$hits" ]; then
  echo "$hits"
  echo "FAIL: go.mod or go.sum depends on another nocfort-hq module" >&2
  fail=1
fi

hits="$(git ls-files -z -- '*.go' | xargs -0 -r grep -nE '^[[:space:]]*(import[[:space:]]+)?([A-Za-z_.]+[[:space:]]+)?"github\.com/nocfort-hq/' | grep -vE "\"${self}(/|\")" || true)"
if [ -n "$hits" ]; then
  echo "$hits"
  echo "FAIL: a Go file imports another nocfort-hq module" >&2
  fail=1
fi

while IFS= read -r -d '' f; do
  if ! head -n 5 "$f" | grep -qF 'SPDX-License-Identifier: Apache-2.0'; then
    echo "FAIL: missing Apache-2.0 licence header: $f" >&2
    fail=1
  fi
done < <(git ls-files -z -- '*.go')

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "open-source only: ok"
