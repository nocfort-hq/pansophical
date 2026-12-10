# Contributing to Pansophical

Thanks for helping. Pansophical is small on purpose: it **records**, **reports** and **verifies**. Please read the non-goals in the [README](README.md) before proposing a feature.

## Ground rules

- **DCO sign-off on every commit.** Use `git commit -s`. By signing off you certify the [Developer Certificate of Origin](https://developercertificate.org/). The DCO check blocks pull requests with unsigned commits.
- **Conventional Commits** for pull request titles: `feat:`, `fix:`, `docs:`, `test:`, `chore:`, `refactor:`. We squash-merge, so the title becomes the commit.
- **Design note first** for anything beyond a bug fix: add `docs/decisions/NNNN-short-title.md` (see [docs/decisions](docs/decisions/README.md)) in the PR or before it.
- **Small pull requests**, ideally under 400 changed lines.
- **No secrets or real personal data** anywhere, including tests and fixtures. Use synthetic data with fixed seeds.
- **Standalone always.** Nothing may require a NOCFort account, key, network call or paid feature.

## Development setup

Tool versions used by the maintainers (November 2026):

| Tool | Version |
| --- | --- |
| Go | 1.27.4 (pinned by `toolchain` in `go.mod`; Go downloads it automatically) |
| golangci-lint | 2.15.0 |
| gitleaks | 8.30.1 |
| pre-commit | 4.7.0 |
| govulncheck, actionlint | pinned as Go tools in `go.mod`: `go tool govulncheck`, `go tool actionlint` |

```bash
git clone git@github.com:nocfort-hq/pansophical.git
cd pansophical
pre-commit install --hook-type pre-commit --hook-type commit-msg
```

## Checks to run before you push

```bash
go build ./...
go test -race ./...
golangci-lint run
go tool govulncheck ./...
go tool actionlint          # if you changed workflows
gitleaks git --redact       # secret scan
```

CI runs the same checks on Linux, macOS and Windows. All must pass before merge.

## Tests

- Every package has tests; Go tests are table-driven.
- Test names state the behaviour, for example `denies_refund_over_limit_when_encoded_in_base64`.
- Every bug fix includes a test that fails before the fix.
- Tests are deterministic: fixed seeds, injected clocks, no sleeps, no live third-party calls in CI.
- The conformance suite (`go test ./conformance/`, decision note 0014) runs fixture agents on the official SDKs under `pansophical record` and compares each recording with the tool log the fixture wrote. Without Python, Node or Java set up it skips; to run it fully: `python3 -m venv .venv && .venv/bin/pip install -r conformance/fixtures/python/requirements.txt`, `npm ci --ignore-scripts` in `conformance/fixtures/node`, then `CONFORMANCE_PYTHON=.venv/bin/python CONFORMANCE_REQUIRE=1 go test ./conformance/`. The pull request job on Linux also installs `requirements-extra.txt` (LiteLLM) and sets `CONFORMANCE_REQUIRE_EXTRAS=1`; do the same locally to run those tests (decision note 0016). A change to what is recorded should come with a fixture or an assertion there. The weekly `Conformance matrix` workflow (decision note 0015) runs the same suite on the previous major and the newest SDKs and the newest LiteLLM; you can run it from the Actions tab. Load and soak tests live in `conformance/load/` (decision note 0017): `go test ./conformance/load/` runs a short version (8 sessions); the weekly `Soak` workflow runs the big ones, and `scripts/soak.sh` runs the 24-hour soak. The chaos tests (`cmd/pansophical/chaos_*_test.go`, `internal/recorder/clock_test.go`, decision note 0018) run with the normal tests; the out-of-memory kill is the `Chaos` workflow and needs Docker.

## How we handle issues (maintenance promise)

- **A first reply within a week** to every new issue, from a maintainer: a question, a label, or a reason why it is out of scope. Issues start with the `needs-triage` label; it comes off at the first reply.
- **Bugs that lose or corrupt a recording come first**, then bugs in `verify`, then everything else.
- **Integration requests** ("please support framework X") usually need no work: Pansophical records at the wire, so a framework that calls OpenAI, Anthropic, an OpenAI-compatible API or Ollama through a client that reads the base URL variables, or that sends OpenTelemetry GenAI traces, is recorded as it is. Run `pansophical doctor -- <your command>` to find out. Only a framework that does neither needs a change, and for that please open a coverage-gap issue.
- **Closed means answered.** We close what is out of scope (see the non-goals in the README) with the reason, and we do not leave requests open to look busy.

## Reporting security issues

Never in a public issue. See [SECURITY.md](SECURITY.md).
