#!/usr/bin/env bash
# Creates the repository's issue labels. Run once by a maintainer:
#   scripts/setup-labels.sh            # uses nocfort-hq/pansophical
#   scripts/setup-labels.sh owner/repo
# Brand status colours (BRAND.md): green allowed, orange approval, blue sandboxed, red blocked.
set -euo pipefail
repo="${1:-nocfort-hq/pansophical}"

# Remove GitHub's default labels that we replace.
for l in bug documentation duplicate enhancement invalid question wontfix; do
  gh label delete "$l" --repo "$repo" --yes 2>/dev/null || true
done

create() { gh label create "$1" --repo "$repo" --color "$2" --description "$3" --force; }

create "type: bug"              "C0392B" "Something is broken"
create "type: feature"          "2B358A" "New capability"
create "type: docs"             "5B6BC0" "Documentation only"
create "type: security"         "8E0000" "Security hardening or fix"
create "type: chore"            "9E9E9E" "Build, CI, dependencies"

create "area: record"           "D4A017" "Process wrapper and session recording"
create "area: mcp"              "D4A017" "MCP proxy (stdio and HTTP)"
create "area: model-proxy"      "D4A017" "Model API proxy and parsers"
create "area: report"           "D4A017" "Offline HTML report"
create "area: replay"           "D4A017" "Rules replay and policy compiler"
create "area: verify"           "D4A017" "Chain and signature verification"
create "area: adr-format"       "D4A017" "NOCFort ADR record format"
create "area: ci"               "D4A017" "Workflows and release"

create "provider: openai"       "1E88E5" "OpenAI and OpenAI-compatible APIs"
create "provider: anthropic"    "1E88E5" "Anthropic Messages API"
create "provider: other"        "1E88E5" "Other providers"
create "coverage-gap"           "1E88E5" "Agent setup not recorded"

create "needs-triage"           "F39C12" "Not yet reviewed by a maintainer"
create "needs-design-note"      "F39C12" "Needs a docs/decisions note before code"
create "blocked"                "C0392B" "Waiting on something else"
create "wontfix: out-of-scope"  "616161" "Outside record, report, replay"

create "good first issue"       "2E7D32" "Good for newcomers"
create "help wanted"            "2E7D32" "Extra attention is needed"
