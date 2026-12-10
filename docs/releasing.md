# Releasing (maintainers)

Releases are built only by `.github/workflows/release.yml`, from a `v*` tag, in the protected `release` environment (decision note 0013). Nobody builds or uploads a release by hand.

## One-time set-up

- **`release` environment** (Settings → Environments): add a required reviewer, and limit deployments to tags matching `v*`.
- **`TAP_GITHUB_TOKEN`** in the `release` environment: a fine-grained personal access token with *Contents: read and write* on `nocfort-hq/homebrew-tap` and `nocfort-hq/scoop-bucket` only, and nothing else. Set it to expire in a year and note the date.
- **Tag ruleset** (Settings → Rules → Rulesets): target tags `v*`; restrict creations, updates and deletions to repository admins.
- **Packages:** after the first release, open the `pansophical` package on GitHub, make it public, and link it to this repository.
- **Discussions** on, for trial questions. Private vulnerability reporting is already on.

## Each release

1. On `main`, check CI, the latest `Release check` run and the latest `Conformance matrix` run (weekly, against the previous major and the newest SDKs) are green.
2. Run the release model check below on your own machine, `scripts/bench.sh` on a quiet machine (target 5 ms p99 added), and the 24-hour soak with `scripts/soak.sh` (about 8 GB of free disk; it keeps the machine awake and writes `soak.csv` and `summary.txt`). The soak must pass: every call recorded, `verify` intact, and memory and open files flat. Also check the latest weekly `Soak` run on `main` (load, 5-hour soak, 2-hour stream) is green.
3. Move the CHANGELOG `Unreleased` entries under a new `## [X.Y.Z] - YYYY-MM-DD` heading, in a pull request.
4. After it merges, tag the merge commit and push the tag:

   ```sh
   git switch main && git pull
   git tag -s vX.Y.Z -m "Pansophical vX.Y.Z"
   git push origin vX.Y.Z
   ```

5. Approve the `release` environment when the workflow asks. It builds the binaries, checksums, signatures, SBOMs, provenance and the image, commits the new cask and manifest to the tap and the bucket, and leaves a **draft** release.
6. Read the draft: six archives, `checksums.txt` with `checksums.txt.sigstore.json`, an SBOM per archive, `install.sh` and `install.ps1`. Check the signature as [Install](install.md#check-a-download-by-hand) says. Then publish it.
7. Install it on a clean machine with the one-liner and with Homebrew, and run `pansophical init`.
8. The website's Docs sync workflow rebuilds `nocfort.com/pansophical/docs/` from the new tag; run it by hand if it did not start.

Release candidates (`vX.Y.Z-rc.N`) are pre-releases: they skip the tap, the bucket and the image's `latest` tag.

## Release model check

No real-provider test runs in CI. Before each tag, the maintainer runs the shared test agents on a Mac with three real models: one hosted OpenAI model, one hosted Anthropic model and one Ollama model. The scripted replay runs once and must pass fully. For each model, run the support desk, CRM and clinic agents, plus the finance agent on the OpenAI model and the repo assistant on the Anthropic model: 11 runs.

For each run, `pansophical record` the agent, then check the recording against the agent's own `actions.log` (same tool calls, same order, one result each, `verify` intact). The model may choose differently each time, which is fine: the check is that the record equals what happened, not that the model obeyed. A FAIL blocks the release; keep the recording and open an issue. Paste the results table into the release notes with the exact model names. A model that made no tool calls in a run is written as "no calls", not as a pass.

The checklist and the comparison script live in the maintainer's private test lab, not in this repository, because the lab agents hold test data and run against the maintainer's accounts.

## Pulling a bad release

Never move or reuse a tag.

1. Edit the release on GitHub and mark it as a pre-release, so `releases/latest` falls back to the one before.
2. Revert the cask and manifest commits in `homebrew-tap` and `scoop-bucket`.
3. Point the image's `latest` tag back at the previous version: `crane tag ghcr.io/nocfort-hq/pansophical:<previous> latest` (or `docker buildx imagetools create`).
4. Fix the problem and release a new patch version. Say what happened in its CHANGELOG entry.
