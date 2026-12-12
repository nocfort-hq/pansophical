# 0023. Multi-tenant SaaS conformance fixture

Status: Accepted
Date: 2026-12-12

## Context

The conformance suite (0014) checks that a recording equals what one agent did, one conversation at a time. The products most likely to put an agent in front of their customers are business software products that serve many tenants from one process: a support or operations product whose agent reads and writes inside each customer's account. Their questions are different from a single script's: can I tell which of my customers each tool call was for, can I see when a call reached another customer's data, which calls were made for nobody, who approved a held action, and does sensitive data stay out of the record.

Users: maintainers and contributors on every pull request; teams evaluating Pansophical who build that kind of product and want a baseline that looks like their own system.

Non-goals: no new recording feature, no tenant filter in reports, no checking of identity (Pansophical records what the app reports and marks it unverified, 0006). Tool calls over MCP, provider failures and consumer-facing chat flows are later fixtures.

## Decision

Add `conformance/fixtures/python/saas_agent.py`: a small multi-tenant app on the official `openai` SDK. It runs 18 conversations at once for two made-up tenants. Each conversation names its user in request headers (`X-Actor` as `tenant:user`, `X-Tenant`) and in the `user` field; a nightly job names nobody. The app refuses records owned by another tenant, holds refunds over a tenant limit until that tenant's approver says yes and then sends `X-Approved-By` on the next model call, and stores a support ticket with a test card number. Like the other fixtures it logs every tool it runs (the answer key), and here the log also says who asked, whose record was touched and what the app decided. The app's own data goes to a seed file beside the log.

Add `scripted.Keyed` to the scripted model: one script per conversation, chosen by a request header (`X-Conversation`), with call ids unique per conversation as a real provider's are. An unknown conversation gets a 404 so a lost header fails loudly. Existing scripts and ids are unchanged.

`TestMultiTenantSaaS` records the fixture with `--identity-header X-Actor --identity-header X-Tenant --redact-pii card` and checks:

| Check | What must hold |
| --- | --- |
| Attribution | Every conversation's tool calls, in order, with arguments and one result each; model calls recorded = model calls served |
| Identity | Each tool call is recorded on behalf of the user the app named, and on behalf of nobody for the job |
| Cross-tenant | From the recording and the app's ownership table alone, exactly the one call the app refused as cross-tenant is found |
| Unattributed | Exactly the job's call has no `on_behalf_of` |
| Approval | The model call that carried the held refund's result records the approver header; no other conversation's call does |
| Secrets | A provider key the model pasted into an argument is recorded as `[REDACTED:openai_key]`; the fake key is in no file |
| Personal data | With `--redact-pii card`, the card number the ticket tool returned is in no file and the masked form is |
| Integrity | The recording verifies intact and sealed |

`TestMultiTenantSaaSWithoutRedaction` runs the same fixture with no redaction and finds the card number in the plain report, which shows the search can find it and records the default: full request bodies are kept, scrubbed for secrets only. `TestCrossTenantCheckCatches` and `TestKeyedModelRoutesByConversation` prove the checks and the router can fail.

## Data

Synthetic only: made-up tenants, users and orders, a well-known test card number, and the suite's fake API key. Nothing leaves the runner.

## Threat model

- An app reports a false identity: recorded as reported and unverified, as in 0006. The fixture checks faithful recording, not truth.
- A conversation's header is lost: the scripted model answers 404 and the fixture fails, so calls cannot be silently attributed to the wrong conversation.
- Tests that pass because the search is blind: the no-redaction run must find the card number, and the check helpers have their own failing cases.

## Failure modes

A missing Python or `openai` package fails the test in CI (`CONFORMANCE_REQUIRE`) and skips it locally, as for the other fixtures. Conversations run in threads; any conversation error fails the fixture with its name.

## Test plan

The tests above, on every pull request in the existing conformance job. A deliberate break (one conversation sending no identity headers) was checked to fail with the call ids named.

## Consequences

The suite now has a baseline that looks like a multi-tenant product, which the outside trial (0013) can point to. More fixtures of the same shape (MCP tools, provider failures, consumer chat) can reuse `scripted.Keyed` and the answer-key format.

## Alternatives considered

- A tenant-aware mode in the scripted model that reads `user`: rejected, the header keeps the model unaware of identity, which is what is under test.
- Checking cross-tenant access inside Pansophical: rejected, it records and does not judge; the check lives in the test, using the app's own ownership table.
