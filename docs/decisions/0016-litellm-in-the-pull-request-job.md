# 0016. LiteLLM in the pull request job

Status: Accepted
Date: 2026-12-06

## Context

Decision note 0015 kept the LiteLLM conformance tests out of the pull request job, because of its large dependency tree and about 10 seconds of test time. They ran only in the weekly `Conformance matrix` and the release check. That left a gap: a pull request could break LiteLLM recording, merge green, and be found up to a week later. The maintainer asked on 6 Dec 2026 for LiteLLM to run on every pull request, as part of P3 of the test-gap plan.

Users: contributors on every pull request; people evaluating Pansophical who read "LiteLLM: Tested" in `docs/compatibility.md`.

Non-goals: newest-release LiteLLM on pull requests (the weekly matrix keeps that, so a LiteLLM release never blocks an unrelated pull request); other optional stacks.

## Decision

The `conformance` job in `ci.yml` installs `requirements-extra.txt` (LiteLLM, pinned) next to `requirements.txt` and sets `CONFORMANCE_REQUIRE_EXTRAS=1`, on Linux, macOS and Windows. The `litellm` and `litellm-stream` tests then fail instead of skipping if LiteLLM is missing. `requirements-extra.txt` stays a separate file so contributors can skip it locally; without `CONFORMANCE_REQUIRE_EXTRAS` the tests still skip. Nothing changes in the product.

## Data, threat model and failure modes

- No new data: the fixtures send the same fake key and synthetic arguments as before; the key check from 0015 now runs on every pull request for LiteLLM too.
- Supply chain: LiteLLM and its dependencies are pinned by version in `requirements-extra.txt` and run only in CI with read-only `contents` permission and no secrets, the same as the other fixtures. They are never compiled into the Pansophical binary.
- Failure mode: a broken or yanked LiteLLM dependency can turn an unrelated pull request red. Mitigation: the version is pinned, so this happens only on a pin bump (Dependabot) or a yanked package; the fix is a pin change.

## Consequences

- LiteLLM breakage is caught before merge, on all three operating systems.
- Cost: measured locally (macOS, 6 Dec) the whole suite with LiteLLM took 31 s, the two LiteLLM tests about 9 s; install time is added on top and is not yet timed in CI.

## Alternatives considered

- Keep 0015's weekly-only placement: rejected by the maintainer (gap of up to a week).
- Run LiteLLM in a separate, non-required pull request job: rejected; a check nobody must pass is easy to ignore.
- Linux only: rejected; the rest of the conformance suite runs on three operating systems and LiteLLM's HTTP client differs per platform.

## Test plan

`CONFORMANCE_PYTHON=... CONFORMANCE_REQUIRE=1 CONFORMANCE_REQUIRE_EXTRAS=1 go test ./conformance/` passes locally with `litellm` and `litellm-stream` run, not skipped. In CI the job's log shows both as PASS on each OS. Rollback: remove the extra install and the variable from `ci.yml`.
