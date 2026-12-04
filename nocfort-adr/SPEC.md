# NOCFort ADR v0.1 (draft)

**NOCFort ADR** (agent decision record) is an open format for tamper-evident, signed records of what an AI agent did and what was decided about it. Anyone can check a file offline with `nocfort-adr verify` and a public key. Records can be signed with Ed25519 alone, or with Ed25519 and the post-quantum ML-DSA-87 together (hybrid), so recordings kept for years stay trustworthy if large quantum computers arrive. The format needs no NOCFort account, key or network call.

Status: **draft**. The version string is `nocfort-adr/0.1`. It may change until the format is frozen; a breaking change gets a new version string and verifiers reject versions they do not know.

The key words MUST, MUST NOT, SHOULD and MAY are used as in RFC 2119.

## 1. Files and lines

- A file is UTF-8 text with one record per line (JSON Lines). Lines end with `\n` (the last line MAY omit it, see section 6 item 8 for a last line that is not a whole record); a `\r` before the `\n` is not allowed. Empty lines are not allowed.
- Each record is one JSON object (RFC 8259) that also follows these rules:
  - No duplicate member names at any depth.
  - Valid UTF-8 only; escaped lone surrogates (for example `"\ud800"`) are invalid.
  - Every number MUST be an integer with absolute value at most 2^53 - 1 (9007199254740991), written without a fraction or exponent. Non-integer values are carried as strings.
  - A line MUST NOT exceed 1 MiB unless the verifier is told otherwise.
- Writers SHOULD write each record in its RFC 8785 canonical form.

## 2. Chains and parts

A **chain** is the ordered sequence of records one writer produced for one session. It MAY be split into several files called **parts**, in order.

- All records in a chain have the same `chain_id`.
- `seq` starts at 0 and increases by exactly 1 per record, continuing across parts.
- `prev_hash` is the `hash` of the record with `seq - 1`. For `seq` 0 it is the zero hash: `sha256:` followed by 64 `0` characters.
- The record with `seq` 0 MUST have type `adr.chain.start`. Each later part MUST begin with an `adr.chain.part` record. These two types MUST NOT appear anywhere else.
- A complete chain ends with exactly one `adr.chain.end` record, which is the last record of the last part. A chain without it is **unsealed**.

## 3. The record

### 3.1 Envelope (required)

| Field | Type | Rule |
| --- | --- | --- |
| `v` | string | `"nocfort-adr/0.1"` |
| `id` | string | Unique record ID. Writers SHOULD use a lowercase UUIDv7 |
| `chain_id` | string | 1-64 characters from `[A-Za-z0-9._:-]`. Writers SHOULD use a lowercase UUIDv7 |
| `seq` | integer | 0 or more, see section 2 |
| `ts` | string | RFC 3339 time in UTC with `Z`, up to 9 fraction digits, for example `2026-12-01T10:00:00.123Z` |
| `type` | string | 1-128 characters from `[a-z0-9._-]`, dot-namespaced. `adr.*` is reserved for this spec; producers use their own prefix (for example `pansophical.model_call`, `guard.decision`) |
| `producer` | object | `name` (string, required, 1-64 chars) and `version` (string, required, 1-64 chars) |
| `prev_hash` | string | `sha256:` + 64 lowercase hex characters |
| `alg` | string | `"Ed25519"` or `"Ed25519+ML-DSA-87"` (hybrid), see section 4 |
| `kid` | string | Key ID, 1-128 characters from `[A-Za-z0-9._:-]` |
| `hash` | string | See section 4 |
| `sig` | string | See section 4 |

### 3.2 Common optional fields

All objects below reject members not listed. Writers SHOULD use opaque IDs, not names or emails, in identity objects.

| Field | Type | Members |
| --- | --- | --- |
| `actor` | object | `type` (required: `agent`, `user`, `service`, `process`, `model`), `id` (required, string), `verified` (required, boolean: `false` means the ID was reported by the app and not proven) |
| `on_behalf_of` | object | `id` (required), `verified` (required) |
| `tenant` | object | `id` (required), `end_customer` (string) |
| `action` | object | `kind` (required: `model_call`, `tool_call`, `tool_list`, `retrieval`, `process`, `other`), `name` (string), `target` (string: host, MCP server or tool provider), `args_raw_hash`, `args_decoded_hash` (hash strings), `args_redacted` (object) |
| `decision` | object | `outcome` (required: `observed`, `allow`, `deny`, `approval`, `sandbox`, `error`), `reason` (string), `policy_version` (string), `policy_layer` (string), `approver` (object: `id`, `verified`) |
| `context` | array | What the agent read before it acted. Items: `source_type` (required: `document`, `chunk`, `vector`, `graph_node`, `graph_edge`, `memory`, `web`, `tool_result`, `other`), `source_id` (required), `item_id` (string: chunk, vector, node or edge ID), `content_hash` (hash string), `trust` (`trusted`, `untrusted`, `unknown`), `pii` (array, see below), `retrieved_at` (time string). **There is no text field: context carries IDs and hashes only** |
| `blobs` | array | Payloads stored outside the record. Items: `role` (required: `request`, `response`, `stdout`, `stderr`, `other`), `hash` (required, hash string of the stored bytes), `size` (required, integer bytes), `media_type` (string) |
| `pii` | array | PII found, by type and count, never values. Items: `type` (required, string such as `email`, `phone`, `pan`), `count` (required, integer ≥ 1) |
| `correlation` | object | `trace_id`, `span_id`, `parent_id`, `request_id` (strings) |
| `body` | object | Producer-defined content. Any members, subject to the rules in section 1 |

A record MUST NOT contain top-level members other than those in 3.1 and 3.2.

A "hash string" is `sha256:` + 64 lowercase hex characters.

### 3.3 Reserved record types

| Type | Body |
| --- | --- |
| `adr.chain.start` | `keys` (required): array of `{ "kid", "alg", "public_key" }`, where `public_key` is base64url without padding of the raw key: for `Ed25519` the 32-byte Ed25519 key; for `Ed25519+ML-DSA-87` the 32-byte Ed25519 key followed by the 2,592-byte ML-DSA-87 key (FIPS 204 encoding). Lists the keys that sign this chain |
| `adr.chain.part` | `part` (required, integer ≥ 1, the part number) and `keys` as above |
| `adr.chain.end` | `records` (required, integer: total records in the chain including this one, so `seq + 1`), `reason` (required: `completed`, `ended_unexpectedly`, or a producer string) |
| `adr.gap` | `start`, `end` (required, time strings), `dropped` (required, integer ≥ 0), `reason` (required, string). Says that recording was incomplete for that period |

## 4. Hash and signature

1. Take the record object and remove the members `hash` and `sig`.
2. Serialise the rest with the JSON Canonicalization Scheme (RFC 8785).
3. `hash` = `"sha256:"` + lowercase hex of SHA-256 over those bytes.
4. The signing input is the 19 ASCII bytes `NOCFORT-ADR-SIG-v0` followed by a line feed (`\n`), then the 32 raw bytes of the SHA-256 digest.
5. `sig` = base64url without padding (RFC 4648 section 5) of the signature over the signing input:
   - `Ed25519`: the 64-byte Ed25519 signature (RFC 8032).
   - `Ed25519+ML-DSA-87`: the 64-byte Ed25519 signature followed by the 4,627-byte ML-DSA-87 signature (FIPS 204, pure ML-DSA, not HashML-DSA) over the same signing input, with the context string `nocfort-adr` (11 ASCII bytes). Writers SHOULD use the hedged (randomised) variant; verifiers accept either variant. A hybrid signature is valid only if **both** parts verify.

Because `alg`, `kid`, `seq` and `prev_hash` are inside the hashed content, changing any of them breaks the hash.

## 5. Keys

- Private keys: PKCS#8, PEM type `PRIVATE KEY`. A hybrid key file holds two blocks: the Ed25519 key, then the ML-DSA-87 key. Store with owner-only permissions. Never put a private key in a record.
- Public keys: PKIX, PEM type `PUBLIC KEY`; a hybrid key file holds two blocks in the same order.
- Default key ID: for Ed25519, `ed25519:` + lowercase hex of the first 16 bytes of SHA-256 over the raw 32-byte public key. For hybrid, `hybrid:` + lowercase hex of the first 16 bytes of SHA-256 over the raw hybrid public key (the 32-byte Ed25519 key followed by the ML-DSA-87 key).
- **A key fixes its algorithm.** An Ed25519 key verifies only `Ed25519` records, and a hybrid key only `Ed25519+ML-DSA-87` records. A hybrid key never accepts an Ed25519-only signature, even from its own Ed25519 half, so someone who can forge Ed25519 cannot strip the ML-DSA part and relabel the record.

## 6. Verification

A verifier MUST check, for every record in order:

1. The line follows section 1 and the record follows section 3 (types, required fields, no unknown members).
2. `hash` equals the recomputed hash.
3. `alg` is supported, `kid` names a trusted key, `alg` equals that key's algorithm (section 5), and `sig` is a valid signature by that key over the signing input built from the record's `hash` value (section 4). Together with check 2 this binds the signature to the content.
4. `chain_id` matches the chain, `seq` is the previous `seq` + 1, and `prev_hash` equals the previous `hash`.
5. Reserved types appear only where section 2 allows, and nothing follows `adr.chain.end`.

A verifier MUST NOT stop at the first problem when it can usefully continue: after a broken record it SHOULD continue from the next record so that one edit is reported once, not as a cascade.

And for the chain:

6. The first record is `adr.chain.start` (`seq` 0) with the zero `prev_hash`, or `adr.chain.part`, in which case the verifier MUST warn that earlier parts were not checked. When several files are given they are read in order as one stream.
7. If `adr.chain.end` is present it is the last record and its `records` equals its `seq + 1`. If it is absent the verifier MUST warn that the chain is unsealed.
8. If a file ends with bytes after its last `\n` that are not a complete JSON value, they are a **torn write** (a writer stopped partway, for example in a crash or on a full disk). They are not a record and are not checked as one; the verifier MUST warn `torn_line` with their size. Records that follow in the next file still have to link to the last complete record, so a torn write can hide at most the one unfinished record, which a writer then reports (Pansophical writes a `pansophical.recovered` record when it seals such a chain). A line that ends with `\n` and is not a valid record is always a problem.

**Trusted keys** are the keys the person running the verifier supplies. If none are supplied, a verifier MAY use the keys declared in `adr.chain.start` / `adr.chain.part`, but MUST warn that this proves the file is internally consistent, not who signed it.

A verifier SHOULD warn (not fail) when `ts` goes backwards, and SHOULD list `adr.gap` records.

## 7. Test vectors

`testvectors/` holds a valid chain, a two-part chain and one file per tampering case, signed with a published **test-only** key. `testvectors/manifest.json` lists each file, the key and the expected result. Writers in any language can use them to prove they produce and verify the same bytes.
