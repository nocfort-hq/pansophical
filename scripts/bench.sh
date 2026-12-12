#!/usr/bin/env bash
# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# The overhead benchmark on a quiet machine (decision note 0010, section 7):
# 1,000 non-streamed and 1,000 streamed calls, directly and through
# `record`'s model proxy, on a normal disk and on a slow disk with the
# recorder's queue full. It fails above the plan's target of 5 ms p99 added
# latency or 256 MiB peak memory, and when the normal disk loses any copy (its
# queue is sized to hold every copy of the run, so a loss means a real fault). Put the printed numbers in the release
# notes.
#
# Usage: scripts/bench.sh            (close other apps first)
#        PANSOPHICAL_BENCH_N=5000 PANSOPHICAL_BENCH_P99_MS=5 scripts/bench.sh
set -euo pipefail
cd "$(dirname "$0")/.."

export PANSOPHICAL_BENCH=1
export PANSOPHICAL_BENCH_N="${PANSOPHICAL_BENCH_N:-1000}"
export PANSOPHICAL_BENCH_P99_MS="${PANSOPHICAL_BENCH_P99_MS:-5}"
export PANSOPHICAL_BENCH_MEM_MB="${PANSOPHICAL_BENCH_MEM_MB:-256}"

echo "Pansophical overhead benchmark: $(go version), $(uname -sm)"
echo "budget: ${PANSOPHICAL_BENCH_P99_MS} ms p99 added, ${PANSOPHICAL_BENCH_MEM_MB} MiB peak memory, ${PANSOPHICAL_BENCH_N} calls of each kind"
go test -count=1 -run '^TestOverheadBudget$' -v ./cmd/pansophical |
	grep -E 'overhead_test.go|^(--- |ok|FAIL|PASS)'
