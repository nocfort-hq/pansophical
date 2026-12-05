# 0013. Open-source release, one-line installer and the outside trial

Status: Accepted (Vignesh, 5 Dec 2026)
Date: 2026-12-04

## Context

Everything planned for Pansophical is built and merged. That covers v0.1 (notes 0001–0011) and the four gaps from note 0012. The rest of note 0012 moved to NOCFort Tyrant. Nobody outside can use it yet. The repository is public but has no tag and no release, and the README says "Not released yet".

What already exists:

- `.goreleaser.yaml` builds static binaries for six OS/chip pairs (`pansophical` and `nocfort-adr`). It adds checksums, a CycloneDX SBOM per archive and a cosign keyless signature on the checksum file.
- `release.yml` runs on a `v*` tag in the `release` environment. It adds build provenance and creates a **draft** GitHub Release.
- CI covers lint, tests on three OSes, fuzzing, CodeQL, gitleaks, govulncheck, licences, report-in-browser, disk-full, overhead, DCO and Scorecard.
- Planned but never built: the Homebrew tap, the Scoop bucket and the ghcr.io image. They need two extra repositories and a token.

The build plan's v0.1 release gates are:

| Gate | State |
| --- | --- |
| All PR suites green on macOS, Linux and Windows | Met |
| Transparency suite: zero byte differences, overhead within target | Met (note 0010, `overhead` job) |
| Every NOCFort ADR tamper vector caught by `pansophical verify` | Met |
| Zero credentials in recorded fixtures | Met (gitleaks on every PR) |
| Report makes zero network requests and passes injection tests | Met (`report-browser` job) |
| Nightly real-provider run green 7 days in a row | **Dropped for v0.1.0** (D3): Vignesh runs the real-provider tests on his own machine with the shared test agents before each release. The CI nightly stays a local 10-minute stream with no real provider |
| Signed release with checksums, SBOM and provenance; install tested on clean machines | **This note** |
| 5 alpha users ran it; no open bug that loses or corrupts a record | **After launch** (section 5): Vignesh chose to launch first |

Vignesh asked (4 Dec 2026) for an easy way to onboard. Pansophical is one file with no runtime to install. So the work is getting the file onto the machine safely and getting someone to their first recording fast. A click-through installer would add nothing.

## Decision

### 1. Release sequence: v0.1.0 public, then the outside trial

Vignesh chose (5 Dec 2026) to launch rather than run a private release candidate first:

1. Merge this note's pull request. Vignesh runs the real-provider tests on his Mac with the shared test agents.
2. Tag `v0.1.0`. GoReleaser builds a **draft** release; Vignesh reviews it and publishes it. Homebrew, Scoop and the image's `latest` tag update from it.
3. The landing page `nocfort.com/pansophical` and the docs at `nocfort.com/pansophical/docs/` go public (indexed) once the release is published.
4. The outside trial (section 5) runs on v0.1.0. Fixes ship as `v0.1.1` and so on. A release candidate (`-rc.N`) is still possible for risky changes: GoReleaser marks it a pre-release and it never reaches the tap, the bucket or `latest`.

The first public version is **v0.1.0** (decision D1). The gaps from note 0012 go into it, because nothing was released before them. The CHANGELOG `Unreleased` section becomes `0.1.0`.

### 2. Ways to install

| Method | Command | New work |
| --- | --- | --- |
| Install script (macOS, Linux) | `curl -fsSL https://github.com/nocfort-hq/pansophical/releases/latest/download/install.sh \| sh` | `install.sh` |
| Install script (Windows) | `irm https://github.com/nocfort-hq/pansophical/releases/latest/download/install.ps1 \| iex` | `install.ps1` |
| Homebrew (macOS, Linux) | `brew install nocfort-hq/tap/pansophical` | tap repo + GoReleaser `homebrew_casks` |
| Scoop (Windows) | `scoop bucket add nocfort https://github.com/nocfort-hq/scoop-bucket` then `scoop install pansophical` | bucket repo + GoReleaser `scoops` |
| Container (sidecar, CI) | `docker run ghcr.io/nocfort-hq/pansophical:0.1.0` | `Dockerfile` + GoReleaser `dockers_v2` |
| Go | `go install github.com/nocfort-hq/pansophical/cmd/pansophical@v0.1.0` | none (works today) |
| Manual | Download from GitHub Releases, check with `cosign verify-blob` | `docs/install.md` |

Each method installs both binaries (`pansophical` and `nocfort-adr`).

**The install scripts** are each kept under about 150 lines so anyone can read them before running them. They:

- Find the OS and chip, download the matching archive and `checksums.txt` from the release, and check the SHA-256. They stop on any mismatch.
- If `cosign` is installed, check the signature on `checksums.txt` against the release workflow's identity (`https://github.com/nocfort-hq/pansophical/.github/workflows/release.yml@refs/tags/<tag>`). If it is not installed, say so and print the command to check by hand. Requiring cosign would block most first-time users.
- Install to `~/.local/bin` (Windows: `%LOCALAPPDATA%\Programs\pansophical`). They never run `sudo`. `PANSOPHICAL_INSTALL_DIR` overrides the folder, and they say so if the folder is not on `PATH`.
- Accept `PANSOPHICAL_VERSION`, to pin a version, and `PANSOPHICAL_BASE_URL`, for tests and mirrors.
- End by printing `pansophical version` and the next step: `pansophical init`.
- Send nothing anywhere except the downloads from GitHub. No telemetry, as with the tool itself.

**The container** is built `FROM gcr.io/distroless/static:nonroot`, pinned by digest, for amd64 and arm64. It is signed with cosign keyless. Its tags are the version and `latest`; rc tags never move `latest`. It is the image that `docs/sidecar.md` already describes.

### 3. First run: `pansophical init`

`init` is one new command that puts together steps that already exist. It adds no new behaviour:

1. Makes the signing key and the recording key if they are missing, as the first `record` would (note 0008). It never overwrites or rotates a key, and prints a reminder to back up `recording.key` when it makes one. `--no-encrypt` skips the recording key, for machines that record with `--no-encrypt` or `--encrypt-to`.
2. Checks the recordings folder (`--out`, else `PANSOPHICAL_OUT`, else the default): it must be writable (else exit 2), and it warns when the session lock does not work there or the folder will not outlive the container.
3. Without a command, prints the next commands (`doctor`, `record`, `status`, and `proxy` plus `env` for a sidecar) and the quickstart link. With `-- CMD`, runs `doctor` on CMD and exits with doctor's code, so its verdict names the one change to make.

It makes no network calls beyond what `doctor` already does, and it asks no questions, so it works the same in a terminal or a script (decision D2).

### 4. Release pipeline changes

- `.goreleaser.yaml`:
  - add `homebrew_casks`, `scoops`, `dockers_v2` and `docker_signs`;
  - attach `install.sh` and `install.ps1` to each release, and list them in the signed `checksums.txt`;
  - keep `release.draft: true`, so a person publishes every release.
- `release.yml`:
  - add `packages: write` (for ghcr.io);
  - add a `TAP_GITHUB_TOKEN` secret, held in the `release` environment and allowed to write only to the tap and bucket repositories.
- A new `release-check.yml` workflow, which runs on pull requests that touch release files, nightly and on demand:
  - `goreleaser check` and a `--snapshot` build, with a check that the cask and the Scoop manifest were generated, and a one-platform build of the image that runs `version` as the non-root user;
  - `shellcheck install.sh` and PSScriptAnalyzer on `install.ps1`;
  - an install test on clean macOS, Linux and Windows runners. It serves the snapshot `dist/` locally, runs the install script with `PANSOPHICAL_BASE_URL` pointed at it, then runs `pansophical init`, a short `record`, `sessions --index` and `verify`. It also checks that a changed archive makes the script stop and installs nothing.
- GitHub settings (Vignesh's steps, listed in the PR):
  - a required reviewer on the `release` environment;
  - a tag ruleset so only admins can create `v*` tags;
  - Discussions turned on for trial questions.
  - Private vulnerability reporting is already on.

### 5. The outside trial

The build plan sets the scope:

- **Who:** 5 people outside NOCFort running their own agents. At least 2 should come from AI-as-feature SaaS teams, because they are also early design-partner conversations for Tyrant. Vignesh picks them.
- **What they do, over one week:** install with the one-liner, run `pansophical init`, record at least one real agent run, and open the report. Then they file one trial report.
- **How we hear back:**
  - a new issue template, `trial-report.yml`. It asks for minutes from install to first recording, OS and agent stack, what was missed (pointing to the existing `coverage-gap` template) and what was confusing;
  - a 20-minute call at the end.
  - There is no telemetry, because Pansophical never makes a network call of its own.
- **Their data stays with them.** `docs/trial.md` tells people never to attach a recording or a full report. If they want to show one, they share `pansophical report --redacted`, which carries no prompts or outputs.
- **Done when:**
  - all 5 have recorded a run;
  - at least 4 got a first recording within 10 minutes of starting the install;
  - there is no open bug that loses or corrupts a record or blocks install;
  - every miss is sorted into "fix in Pansophical", "Tyrant" or "won't do".

### 6. Documentation for strangers

- README: real install commands, a 5-minute quickstart (install, `init`, `record`, `report`, `verify`), and what Pansophical does and does not see (the coverage table).
- `docs/install.md`: every method, checking a download by hand with `cosign verify-blob` and `gh attestation verify`, upgrading and uninstalling.
- `docs/trial.md`: the trial guide in section 5.
- `docs/releasing.md`: the maintainer checklist from tag to publish, and how to pull a bad release.
- **Hosting (Vignesh, 5 Dec 2026):** the docs are a static site at `nocfort.com/pansophical/docs/`, built from this repository's `docs/` folder at the latest release tag by a workflow in the website repository, with search that runs in the page and no trackers. The landing page is `nocfort.com/pansophical`. Both are public and indexed. A PDF of the same docs is built from the same files.

### 7. Local status and a recordings index (added 4 Dec 2026, Vignesh's choice)

Vignesh asked about a console, coordinating many agents, and a status view with pause and export. He chose two small local pieces for v0.1.0. The console, the fleet view across machines and export to other systems stay in NOCFort Tyrant. Pause is left out: a recorder that can be paused makes records an auditor can't trust. Stopping seals the recording, and starting again begins a new one, so any gap is visible.

**`pansophical status`** shows what is recording on this machine now:

- **How the data gets there:** each running `record`, `proxy` and `mcp` rewrites a small `status.json` in its session folder about every 2 seconds. It holds no content, only counts. Each write goes to a temp file that is then renamed, so a reader never sees half a file.
- **Which recordings count as running:** `status` reads every session folder under the output folder (`--out` / `PANSOPHICAL_OUT`, else the default). It lists a session as running only while its `session.lock` is held. A session whose lock is free but which is not sealed shows as "stopped, not sealed", with the `seal` command to run.
- **What it shows for each recording:**
  - agent name (from the identity settings, else the command);
  - mode (record, proxy or mcp);
  - process ID and listen address;
  - start time;
  - events recorded;
  - bytes on disk;
  - queue fill, as used out of the limit;
  - dropped events;
  - plain or encrypted.
- **Options:** `--json` for scripts; `--watch` redraws every 2 seconds until Ctrl-C.
- **What it never does:** make network calls, or change or stop a recording. To stop one, the user stops its process as they do today.

**`pansophical sessions --index`** writes one offline `index.html` in the output folder:

- One row per recording: date, agent, events, size, sealed or broken (the same check as `verify`), and encrypted or not.
- Each row links to that recording's `report.html` or `summary.html` (note 0009). Encrypted recordings link only to the summary. The full report still needs the key and an explicit `report`.
- It has the same safety rules as the report: no network requests, no script from outside, everything escaped. The same browser test checks it.
- `record`, `proxy`, `mcp` and `seal` refresh the index when they finish a recording, but only if the index already exists; otherwise, nothing changes. `--no-report` skips the refresh along with the report.

**Many agents.** Each agent still gets its own `record` or sidecar. Several agents can also share one proxy through the named routes from note 0012. `status` on that machine then lists them all. Rolling out to many machines uses tools teams already have: the installer, Kubernetes sidecars, and the Kyverno policy in `docs/sidecar.md`. The status page in this section stays per machine on purpose; a view across machines is Tyrant's.

**Effort:** about 3 days.

## Consequences

- People can install with one command on every OS and reach a first recording in minutes, without trusting anything they cannot check.
- Two new public repositories (`homebrew-tap` and `scoop-bucket`) and one new secret. That secret is the only credential that can write outside this repository, so it is limited to those two repositories and held in an environment that needs approval.
- `latest` and the tap always point at the newest stable release. A bad release is fixed by releasing again, never by re-tagging (see rollback).
- Strangers can find a bug before the trial does. The release-check job, the chaos tests and Vignesh's local real-provider run are the guard; fixes ship as patch releases.

## Users, scope and non-goals

- **Users:** developers and platform engineers trying Pansophical on their own agents, and the five trial users.
- **In scope:** the v0.1.0 release, install methods, `init`, `status`, `sessions --index`, the release pipeline and its tests, the trial and its docs.
- **Not in scope:**
  - a graphical installer;
  - a console or web server, a view across machines, pause, and export to other systems (these belong to NOCFort Tyrant);
  - auto-update (package managers handle upgrades);
  - telemetry or usage counting of any kind;
  - Linux distribution packages (`.deb`, `.rpm`, apk), until users ask;
  - the public announcement and the blog post (the nocfort.com landing page and docs site are built in the website repository);
  - anything moved to Tyrant.

## Data flow and trust boundaries

User machine → HTTPS → GitHub Releases, ghcr.io, the tap and the bucket. Nothing comes back from the user's machine. The boundary that matters is the build: only the tagged commit, built by the pinned workflow in the protected environment, can produce signed artifacts. Users can check that with cosign and the provenance attestation.

## Data classification

- Release artifacts, scripts and docs: C0 (public).
- Trial reports: C1. They hold OS, stack and timings. The template asks for no prompts, outputs or keys.
- Recordings stay on the trial user's machine; they hold their own C2/C3 data. Only redacted reports are shared, if anything.

## Threat model

| Threat | Control |
| --- | --- |
| Someone changes a binary between build and user | SHA-256 checked by every installer; cosign signature and SLSA provenance tied to the workflow identity |
| Release pipeline compromised | Actions pinned by SHA; `release` environment with a required reviewer; tag ruleset; draft releases a person publishes |
| Tap or bucket token stolen | Fine-grained token, write to two repositories only, environment secret; the worst case is a bad formula, which the checksum still catches |
| Look-alike package name | Tap and bucket are under `nocfort-hq`; install docs give the exact commands |
| Install script altered or served over a hijacked connection | HTTPS only; the script is a release asset covered by `checksums.txt`; the script stays short enough to read before running |
| Trial user leaks their own data in a report | Template and guide say redacted reports only; no recordings attached |

## Failure modes

- **GitHub unreachable:** the install fails with a clear message. Nothing is left half-installed, because the script installs only after the check passes.
- **Tap or bucket update fails:** the release still exists. The formula is updated by hand from the release checksums.
- **cosign missing:** the script installs after the checksum check, warns, and prints how to check the signature by hand.
- **Install folder not on PATH:** the script says so and prints the line to add.

## Performance budget

None for runtime. Pansophical itself is unchanged. The install should finish in under 30 seconds on a normal connection; the archive is about 9 MB.

## Test plan

- The `release-check` job (section 4) on every pull request that touches release files, and nightly.
- Unit tests for `init`: a new key is made; an existing key is never overwritten; the next-step text follows the doctor verdict.
- `status` tests: a held lock is listed as running with counts from `status.json`; a free lock on an unsealed session shows the `seal` hint; a half-written `status.json` is never read; `--json` output is stable.
- `sessions --index` tests: one row per recording, a broken chain marked broken, encrypted recordings link only to their summary, and the `report-browser` job checks the index makes zero network requests and survives injected names.
- The `install` job of `release-check` on clean macOS, Linux and Windows runners on every release pull request. After publishing v0.1.0, Vignesh installs it on his Mac by the one-liner and Homebrew.
- The trial itself is the final acceptance test.

## Rollback

- **A bad release:**
  - Mark it as a pre-release so `latest` falls back.
  - Revert the tap and bucket by pull request in those repositories.
  - Move the container's `latest` tag back.
  - Then release a fixed version.
- Tags are never moved or reused.
- `init`, `status`, `sessions --index` and the install scripts are new. Removing them changes nothing else; `status.json` is ignored by every other command.

## Decisions (Vignesh, 4 and 5 Dec 2026)

- **D1. First version number:** `v0.1.0`.
- **D2. First-run command:** `pansophical init`, built.
- **D3. Nightly real-provider gate:** not in CI. Vignesh runs the real-provider tests on his own machine with the shared test agents.
- **D4. Repositories and token:** Vignesh created `nocfort-hq/homebrew-tap` and `nocfort-hq/scoop-bucket`; he creates the fine-grained `TAP_GITHUB_TOKEN`.
- **Launch:** release v0.1.0 publicly now and run the outside trial after it. The docs are a static site at `nocfort.com/pansophical/docs/`, and the pages are public.

## Alternatives considered

- **A click-through installer (`.pkg`, `.msi`):** Mac and Windows signing certificates cost money and time. It would add nothing for a single static file. Rejected for now.
- **Only `curl | sh`:** the fastest to build, but many security teams ban piping to a shell. Package managers and the manual check are kept alongside it.
- **Requiring cosign in the install script:** stronger, but most first-time users don't have it. The checksum check is required; the signature check runs when cosign is present.
- **Collecting install or usage counts:** this breaks the promise of no network calls. GitHub's own download counts are enough.
- **A private release candidate and trial before v0.1.0:** safer, since a bug that loses records would hit five known users first, but it adds a week. Vignesh chose to launch first (5 Dec 2026).
