#!/usr/bin/env bash
# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# The 24-hour soak, run on the maintainer's Mac before each release (decision
# note 0017). One recording, a steady stream of model calls and tool calls
# against a scripted model, memory, open files and recording size sampled
# every 30 seconds. At the end the recording must hold every call and verify
# must say intact and sealed, and memory and open files must not have grown.
#
# Usage: scripts/soak.sh                       (24 hours)
#        PANSOPHICAL_SOAK=1h scripts/soak.sh   (a trial run)
#
# Needs about 8 GB free disk for 24 hours at the default rate (measured at
# about 22 KB a call, 4 calls a second). The Mac must stay on and plugged in;
# the script keeps it awake with caffeinate. Results go to
# ~/pansophical-soak/DATE/: soak.csv (one line per sample) and summary.txt.
# Paste summary.txt into the release notes.
set -euo pipefail
cd "$(dirname "$0")/.."

export PANSOPHICAL_SOAK="${PANSOPHICAL_SOAK:-24h}"
export PANSOPHICAL_SOAK_RATE="${PANSOPHICAL_SOAK_RATE:-2}"
export PANSOPHICAL_LOAD_OUT="${PANSOPHICAL_LOAD_OUT:-$HOME/pansophical-soak/$(date +%Y%m%d-%H%M)}"
timeout="${PANSOPHICAL_SOAK_TIMEOUT:-26h}"
mkdir -p "$PANSOPHICAL_LOAD_OUT"

echo "Pansophical soak: $(go version), $(uname -sm)"
echo "duration ${PANSOPHICAL_SOAK}, ${PANSOPHICAL_SOAK_RATE} turns a second, results in ${PANSOPHICAL_LOAD_OUT}"
free_kb="$(df -k "${TMPDIR:-/tmp}" | awk 'NR==2 {print $4}')"
echo "free disk: $((free_kb / 1024 / 1024)) GB (a 24 hour run needs about 8)"

run=(go test -count=1 -timeout "$timeout" -run '^TestSoak$' -v ./conformance/load/)
if command -v caffeinate >/dev/null 2>&1; then
	exec caffeinate -ims "${run[@]}"
fi
exec "${run[@]}"
