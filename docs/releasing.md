# Releasing (maintainers)

Releases are built only by `.github/workflows/release.yml`, from a `v*` tag, in the protected `release` environment (decision note 0013). Nobody builds or uploads a release by hand.

## One-time set-up

- **`release` environment** (Settings → Environments): add a required reviewer, and limit deployments to tags matching `v*`.
- **`TAP_GITHUB_TOKEN`** in the `release` environment: a fine-grained personal access token with *Contents: read and write* on `nocfort-hq/homebrew-tap` and `nocfort-hq/scoop-bucket` only, and nothing else. Set it to expire in a year and note the date.
- **Tag ruleset** (Settings → Rules → Rulesets): target tags `v*`; restrict creations, updates and deletions to repository admins.
- **Packages:** after the first release, open the `pansophical` package on GitHub, make it public, and link it to this repository.
- **Discussions** on, for trial questions. Private vulnerability reporting is already on.

## Each release

1. On `main`, check CI and the latest `Release check` run are green.
2. Run the real-provider tests on your own machine with the shared test agents, and `scripts/bench.sh` on a quiet machine (target 5 ms p99 added).
3. Move the CHANGELOG `Unreleased` entries under a new `## [X.Y.Z] - YYYY-MM-DD` heading, in a pull request.
4. After it merges, tag the merge commit and push the tag:

   ```sh
   git switch main && git pull
   git tag -s vX.Y.Z -m "Pansophical vX.Y.Z"
   git push origin vX.Y.Z
   ```

5. Approve the `release` environment when the workflow asks. It builds the binaries, checksums, signatures, SBOMs, provenance and the image, commits the new cask and manifest to the tap and the bucket, and leaves a **draft** release.
6. Read the draft: six archives, `checksums.txt` with `.sig` and `.pem`, an SBOM per archive, `install.sh` and `install.ps1`. Check the signature as [Install](install.md#check-a-download-by-hand) says. Then publish it.
7. Install it on a clean machine with the one-liner and with Homebrew, and run `pansophical init`.
8. The website's Docs sync workflow rebuilds `nocfort.com/pansophical/docs/` from the new tag; run it by hand if it did not start.

Release candidates (`vX.Y.Z-rc.N`) are pre-releases: they skip the tap, the bucket and the image's `latest` tag.

## Pulling a bad release

Never move or reuse a tag.

1. Edit the release on GitHub and mark it as a pre-release, so `releases/latest` falls back to the one before.
2. Revert the cask and manifest commits in `homebrew-tap` and `scoop-bucket`.
3. Point the image's `latest` tag back at the previous version: `crane tag ghcr.io/nocfort-hq/pansophical:<previous> latest` (or `docker buildx imagetools create`).
4. Fix the problem and release a new patch version. Say what happened in its CHANGELOG entry.
