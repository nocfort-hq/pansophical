# 0015. Provider and SDK matrix, release model check, and what we publish as supported

Status: Accepted; LiteLLM's place in the pull request job superseded by [0016](0016-litellm-in-the-pull-request-job.md)
Date: 2026-12-06

## Context

Decision 0014 made "the recording equals what the agent did" a test that runs on every pull request, but on one pinned version of each SDK and on OpenAI, Anthropic, Node, Java, MCP and OpenTelemetry only. Three questions stayed open for an enterprise reader: does it work with my stack (Azure OpenAI, LiteLLM), does a new SDK release break it, and does it work with a real model rather than a scripted one. The docs also said the proxy cannot record Azure OpenAI, which nobody had tried.

Users: the maintainer before each release, contributors on every pull request, and the people evaluating Pansophical in the outside trial (0013), who ask "is my stack on the list?".

Non-goals: Bedrock, Vertex AI and Gemini native parsing (moved to NOCFort Tyrant, 4 Dec); real providers in CI (declined 5 Dec: cost, secret keys, answers that differ every run); load, soak and platform runs (P3); field-level PII masking (moved to Tyrant, so `--redact` stays all or nothing and is documented as such).

## Decision

### 1. More clients in the same suite

- **Azure OpenAI.** `AzureOpenAI` in the Python and Node SDKs, Chat Completions, streamed and not. Azure clients ignore `OPENAI_BASE_URL`, so the fixture reads the proxy's address from it and passes it as `azure_endpoint`, as a customer would. The upstream address has no `/v1`, like an Azure resource. The test checks the path (`/openai/deployments/NAME/chat/completions`), the `api-version` query and the `api-key` header arrive at the provider unchanged. Result: it works, so `doctor` now says how, and the docs list it as "tested against a stand-in, not the live Azure service".
- **LiteLLM** as a client library (`api_base`), streamed and not. It is a large dependency, so it is installed by the weekly job and the release check (`requirements-extra.txt`), not on every pull request; `CONFORMANCE_REQUIRE_EXTRAS=1` makes it mandatory there.
- **Credentials.** Every fixture sends one recognisable fake key. After each run the test checks that the key reached the provider (in `Authorization`, `x-api-key` or `api-key`, whichever the SDK uses) and that it is in no file of the recording. A small test proves the search finds a planted key. This replaces the claim "keys are never written" with a check. It also showed that the current Anthropic SDK sends the key as a bearer token, not `x-api-key`, so the check accepts both.

### 2. Weekly SDK matrix

`.github/workflows/conformance-matrix.yml` runs the whole suite every Monday and on demand, three times: with the pinned versions, with the previous major of the OpenAI and Anthropic SDKs (computed from the pin: `openai<N`), and with the newest release of each, including LiteLLM and the Node SDK. Everything else stays pinned, so a failure names the SDK that changed. The installed versions go into the job summary. A red run is a task for the maintainer: either Pansophical must learn what the new SDK sends, or the SDK has a bug to report. The pull request job stays on pinned versions, so a new SDK release can never block an unrelated pull request. Java is run on its pinned LangChain4j only.

### 3. Release model check (local, by hand)

Before each tag the maintainer runs the shared test agents with three real models (one hosted OpenAI, one hosted Anthropic, one Ollama): the support desk, CRM and clinic on all three, the finance agent on OpenAI and the repo assistant on Anthropic, plus the scripted replay. A script (`check_recording.py`, in the private lab) compares each recording with the agent's own `actions.log`: same tool calls, same order, one result each, `verify` intact. The model may choose differently each run, which is fine. Results go into the release notes with exact model names; a FAIL blocks the release. The lab stays private because it holds test data and runs on the maintainer's accounts (5 Dec decision: no real-provider job in CI). `docs/releasing.md` describes the procedure.

### 4. "Supported and tested" table

`docs/compatibility.md` lists each client, the versions tried, what to set, and a status: Tested, Supported (not in the suite), or Not supported. It also says plainly what "tested" does not mean. Unsupported entries (Bedrock, Vertex AI, Gemini) stay listed as unsupported.

### 5. Redaction limit

`docs/report.md` says `--redact` is all or nothing, that a hash of a short or predictable value can be guessed, and that field-level masking is a Tyrant feature.

## Consequences

- The question "does it work with my stack" has a published, dated answer, and a weekly job keeps it true.
- Cost: one more weekly workflow with three legs (LiteLLM's install is the slowest part; not yet timed in CI); the pull request job grows by four short runs.
- Risk: the Azure result is against a stand-in. A real Azure resource may add behaviour (content filters, other API versions, the Responses API) we have not seen. The docs say so. The first real Azure customer is the proof.
- The release model check relies on the maintainer; skipping it is possible. The release checklist in `releasing.md` names it, and a release without results in its notes is visibly incomplete.

## Alternatives considered

- **Real-provider job in CI:** rejected on 5 Dec (cost, keys, flaky).
- **LiteLLM in the pull request job:** rejected: 10 seconds a run and a large dependency tree that could fail an unrelated pull request.
- **Matrix of every SDK minor version:** rejected: the previous major plus the newest catches the changes that matter at a fraction of the cost.
- **Leave Azure listed as unsupported:** rejected: it works, and saying otherwise sends users to a weaker route (traces).

## Test plan

New tests are the ones described above; every one has a check of the check (`TestKeySearchFindsAKey`, the existing comparer tests, and a doctor test for the Azure advice). Rollback: delete the workflow and the Azure and LiteLLM rows; nothing in the product depends on them except the doctor advice for Azure.
