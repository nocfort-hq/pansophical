# NOCFort ADR v0.2 (proposed additions)

Status: **proposed; verifiers from Pansophical v0.2.0 on read it**. The Go writer emits it only when asked (`WriterOptions.FormatVersion`); its default, and Pansophical's own recordings, stay 0.1. Verifiers before v0.2.0 reject `nocfort-adr/0.2`, so a writer chooses 0.2 only when its readers have a v0.2.0 or later verifier. This page lists what 0.2 would add to [SPEC.md](SPEC.md) (v0.1), so writers that record enforcement decisions, and other tools, can agree on field names before code is written. Everything in SPEC.md stays as written unless this page says otherwise. Design record: [decision note 0022](../docs/decisions/0022-adr-0.2-decision-result-links-reproducibility-erasure.md).

The key words MUST, MUST NOT, SHOULD and MAY are used as in RFC 2119.

## 1. Version rules

- A 0.2 chain has `v` = `"nocfort-adr/0.2"` on every record. A chain MUST NOT mix versions.
- A 0.2 verifier MUST accept 0.1 chains as before. A 0.1 verifier rejects 0.2 chains, as SPEC.md already requires of unknown versions.
- Writers MUST NOT write 0.2 until a released verifier accepts it.

## 2. New optional envelope fields

A record MAY carry these top-level members in addition to those in SPEC.md section 3.2. Objects reject members not listed.

| Field | Type | Members |
| --- | --- | --- |
| `links` | array | Relations to other records in the same chain. Items: `relation` (required: `result_of`, `follows`, `supersedes`), `id` (required, the `id` of the other record), `hash` (required, hash string of that record) |
| `delegation` | array | Who passed authority to whom, ordered from the original principal to the acting agent. Items: `id` (required, string), `type` (required: `user`, `agent`, `service`), `verified` (required, boolean: `false` means reported, not proven) |
| `repro` | object | How far this step can be replayed, see section 4 |

Writers SHOULD use `links` with `relation` `result_of` to tie a result record to the decision record that allowed it. The target MUST have a smaller `seq`. A verifier MUST warn when a link names an `id` it does not find in the chain, or whose `hash` differs from that record's `hash`, and MUST NOT fail the chain for it, because a link can point at a record in an earlier part that was not given.

## 3. Decision and result records

An enforcement writer records each action twice:

1. A **decision record**, written before the action runs, with the `decision` object (SPEC.md 3.2) and the arguments hashes.
2. A **result record**, written after, with `links` = `[{ "relation": "result_of", ... }]` pointing at the decision record, and `action.kind` unchanged. The `decision.outcome` of a result record is `observed` or `error`; its body carries the producer's own result summary (status, size, duration), never raw payloads.

A denied action has a decision record only. An approved action has the decision record, an approval record (a decision record with `decision.outcome` `approval` and the `approver`), then the result record. Producers choose their own `type` names (SPEC.md 3.1).

## 4. Reproducibility (`repro`)

Members, all optional, named after the closure fields in the IETF individual draft draft-sharif-agent-audit-trail (revision -11, 21 Nov 2026). The draft is not adopted by a working group and may change; this section is a mapping, not a dependency.

| Member | Type | Meaning |
| --- | --- | --- |
| `reproducibility_class` | string | `exact` (same inputs give the same decision: for example a deterministic policy engine), `reconstructable` (inputs and settings are recorded but a hosted model may not repeat itself), `none` |
| `engine_build_digest` | hash string | Digest of the exact program build that decided |
| `policy_digest` | hash string | Digest of the policy bundle or rule set in force |
| `tokenizer_digest` | hash string | Digest of the tokenizer, where a model is involved |
| `chat_template_digest` | hash string | Digest of the chat template, where a model is involved |
| `environment_attestation` | object | `type` (required string, producer-defined) and `digest` (required hash string) |
| `model` | object | `id` (required string), `params` (object of string and integer values), `request_hash`, `body_hash` (hash strings) |

A hosted-model call SHOULD use `reproducibility_class` `reconstructable` and never `exact`.

## 5. Erasure marker

A new reserved type, `adr.erasure`, records that data kept **outside** the chain was deleted. Records inside the chain never hold personal data, only identifiers, hashes and counts, so erasing does not change any record and the chain still verifies.

`adr.erasure` body:

| Member | Type | Meaning |
| --- | --- | --- |
| `erased` | array | Items: `hash` (required, hash string of the deleted bytes, as in `blobs` or `context`), `role` (string, as `blobs.role`) |
| `method` | string | Required: `deleted` or `key_destroyed` (the bytes still exist but the key that decrypts them was destroyed) |
| `reason` | string | Required, for example `retention` or `subject_request` |
| `request_ref` | string | Optional opaque reference to the request, never a name or email |

It is a normal record: it takes the next `seq` and is signed. It MAY appear anywhere after `adr.chain.start`. A verifier lists `adr.erasure` records, as it does `adr.gap`, and MUST NOT treat a missing blob whose hash is named by an `adr.erasure` record as damage.

## 6. What does not change

Hashing, signing, keys, chain rules, torn-write handling and the test-vector method are as in SPEC.md. A 0.2 release adds vectors for each addition here: a decision and result pair, a broken link, a repro object, and an erasure marker.
