# 0002. NOCFort ADR v0.1: record format, hash chain, signatures and verifier

Status: Accepted (Vignesh, 2026-12-03)
Date: 2026-12-01

## Context

Pansophical records what an agent did. NOCFort Guard and its agent-guard component will later record what they decided. All three must write the same tamper-evident format so that one offline verifier, `nocfort-adr verify`, checks records from any of them (PRD section 4, "How the pieces fit"; PRD section 9). The format is open source (Apache-2.0) and must never need a NOCFort account, key or network call.

The format comes first in the Pansophical schedule (weeks 1-2) because the recorder, the report, `verify` and later Guard all depend on it. PRD 4.2 requires the optional `context` field (what the agent read before it acted, hashes only) to exist before the format's first public release. The schema freezes at Guard weeks 13-15; until then it is `v0.1` and may change.

### Users

- **Writers:** Pansophical (first), agent-guard and Guard (later), outside vendors who want verifiable agent logs.
- **Verifiers:** auditors, CISOs and security reviewers handed a file by someone else. They trust nothing in the file except a public key they got separately.

## Decision

### 1. One record per line (JSONL), one chain per file set

A record is one JSON object on one line. A chain is the ordered list of records produced by one writer for one session; it may be split across several files (parts) for rotation. Spec: [`nocfort-adr/SPEC.md`](../../nocfort-adr/SPEC.md). JSON Schema: [`nocfort-adr/schema/record.schema.json`](../../nocfort-adr/schema/record.schema.json).

### 2. Hash, then sign the hash

- `hash` = `"sha256:" + hex(SHA-256(JCS(record without "hash" and "sig")))`, where JCS is RFC 8785 canonical JSON.
- `sig` = base64url (no padding) of an Ed25519 signature over the ASCII bytes `NOCFORT-ADR-SIG-v0\n` followed by the 32 raw hash bytes. The prefix separates our signatures from anything else the same key might sign.
- `alg` (`"Ed25519"`) and `kid` are inside the hashed content, so they cannot be swapped without breaking the hash. ML-DSA arrives later as a new `alg` value; nothing else changes.

### 3. Chain links

- Every record carries `chain_id` (UUIDv7, same for all records), `seq` (0, 1, 2 ... with no gaps across parts) and `prev_hash` (the previous record's `hash`).
- The first record (`seq` 0) is `adr.chain.start`, with `prev_hash` = `sha256:` + 64 zeros. It declares the signing public keys.
- A new part begins with `adr.chain.part`, whose `prev_hash` is the last `hash` of the previous part, and which declares the keys again so a part can be checked alone.
- A finished chain ends with `adr.chain.end` carrying the total record count. Without it, the verifier reports the chain as **unsealed** (still being written, crashed, or cut off at the end). This is the only way to detect truncation at the end of a file.
- `adr.gap` records say honestly where recording was incomplete (dropped copies, restarts, unwritable disk). The verifier lists them.

### 4. Strict, integer-only JSON

- No duplicate member names, valid UTF-8 only (lone surrogates rejected), one line per record, 1 MiB per line by default.
- Every JSON number must be an integer with absolute value at most 2^53 - 1. Fractions (latencies in ms are integers; prices are not recorded) are carried as strings. This removes the hardest part of RFC 8785 (floating-point formatting) for writers in other languages, which is where cross-language canonicalisation usually breaks.
- Unknown top-level fields are rejected. Producer-specific data goes in `body` (free-form object), so the envelope stays small and every verifier agrees on it.

### 5. Common optional objects

So that Pansophical, agent-guard and Guard records read the same in a report: `actor`, `on_behalf_of`, `tenant`, `action`, `decision`, `context`, `blobs`, `pii`, `correlation`. Identity objects carry `verified` (Pansophical always writes `false`: identity is self-reported by the app). `context` items accept only IDs, hashes, a trust label, PII label counts and a time; they have no field that could carry text, and unknown fields are rejected, so "hashes only, never text" is enforced by the format.

### 6. Keys

- Private key: PKCS#8 PEM, file mode 0600. Public key: PKIX PEM. Both are the standard formats, so OpenSSL and other languages read them.
- Default `kid`: `ed25519:` + first 16 bytes of SHA-256 of the raw public key, in hex.
- `nocfort-adr verify --key team.pub` trusts only the keys given. Without `--key` it falls back to the keys declared inside the file and says plainly that this proves integrity only, not who signed.

### 7. Go library and CLI

- Package `github.com/nocfort-hq/pansophical/nocfort-adr/adr`: `Writer` (append, start new part, seal), `Verify` / `VerifyFiles`, key generation and PEM load/save. Standard library only: `crypto/ed25519`, `crypto/sha256`, and `encoding/json/jsontext`, whose `Canonicalize` implements RFC 8785 and whose decoder rejects duplicate names and invalid UTF-8 by default. No new dependency.
- CLI `nocfort-adr keygen` and `nocfort-adr verify`. `export` (PRD 9) waits until Guard defines what it exports to.
- Exit codes for `verify`: 0 valid, trusted key, sealed; 1 tampered or malformed; 2 usage or file error; 3 intact but with warnings (unsealed, or signer taken from the file itself). CI jobs can treat 3 as they choose.
- Published test vectors in `nocfort-adr/testvectors/`: a valid sealed chain, a two-part chain, and one file per tampering case, with a manifest of expected results, so writers in other languages can prove conformance.

## Data classification

The format itself is C1 metadata plus whatever the writer puts in `body`, `action.args_redacted` and `blobs`.

| Field | Class | Rule |
| --- | --- | --- |
| Envelope (`v`, `id`, `chain_id`, `seq`, `ts`, `type`, `producer`, hashes, `alg`, `kid`, `sig`) | C1 | Always present |
| `actor`, `on_behalf_of`, `tenant` IDs | C2 | Writers SHOULD use opaque IDs, not names or emails |
| `action.args_redacted`, `body` | C2 | Writer redacts before writing; C3 never written (framework 3.1) |
| `context` | C1 | IDs and hashes only; enforced by the schema |
| `pii` | C1 | Types and counts, never values |
| Private key file | C3 secret | Never in a record, log or repo; 0600; test vectors use a published test-only seed |

Retention and region are the writer's choice; files stay where the writer puts them. The library makes no network calls.

## Threat model

Assets: the truth of the record; the private key; the verifier's verdict.

| Threat (STRIDE) | Attacker | Mitigation |
| --- | --- | --- |
| Tampering: edit a field | Anyone holding the file | Hash over canonical form; signature over hash |
| Tampering: delete, insert, reorder, duplicate records | Same | `seq` continuity plus `prev_hash` links |
| Tampering: cut records off the end | Same | Unsealed warning when `adr.chain.end` is missing; count in the end record |
| Tampering: drop a whole part | Same | Next part's `prev_hash` and `seq` do not match |
| Spoofing: re-sign an edited file with a new key | Same | Verifier trusts only `--key`; without it, prints that the signer is unauthenticated and exits 3 |
| Spoofing: swap `alg` to a weaker algorithm | Same | Only `Ed25519` accepted; `alg` is hashed |
| Repudiation | Writer | Signature binds records to the writer's key |
| Canonicalisation ambiguity (two byte strings, one hash) | Same | Duplicate names, invalid UTF-8 and non-integer numbers rejected; unknown fields rejected |
| Denial of service on the verifier (huge lines, deep nesting) | Malicious file | Line size cap; decoder depth limit; fuzzed parser; never panics |
| Information disclosure through `context` | Writer mistake | No text field exists in context items |
| Key theft | Local malware | Out of scope for the format; 0600 key file; key never logged; rotation via new `kid` |

Agent-facing risks (prompt injection, tool misuse) are not mitigated by the format; it only makes the record of them trustworthy.

## Failure modes

- Disk write fails: `Writer.Append` returns the error and does not advance the chain, so the next successful record still links correctly. Pansophical turns the outage into an `adr.gap` record (later PR).
- Process dies mid-line: the last line is incomplete; the verifier reports a parse error on that line. Pansophical's crash recovery (later PR) truncates the partial line and seals with `ended_unexpectedly`.
- Clock goes backwards: `ts` order is a warning, not a failure; `seq` is the order.

## Performance

Per record: one canonicalisation, one SHA-256, one Ed25519 signature (roughly 20-50 µs on a laptop). Well inside Pansophical's 5 ms per-call budget. Benchmarks are in the package.

## Test plan

- Unit: canonicalisation (RFC 8785 examples), number rules, every envelope field, key load/save, writer, verifier.
- Tamper vectors: edit, delete, insert, reorder, duplicate, truncate a line, cut the end, drop a part, wrong key, swapped `alg`, unknown field, float number, duplicate name. `verify` must flag each with the expected code.
- Golden test vectors regenerated by a test and compared byte for byte, so any format change is visible in review.
- Fuzz: record parsing and verification never panic; canonicalisation is idempotent.
- Coverage target 80%+ on the `adr` package (framework 5.1).

## Alternatives considered

- **Sign every record's canonical bytes directly** instead of the hash: same security, but makes "hash" and "what was signed" two different things to explain. Rejected.
- **Merkle tree with checkpoints** (as in transparency logs): better for very long hosted chains and partial proofs. Overkill for a local session; Guard can add anchored checkpoints later on top of this chain without changing records.
- **COSE / JWS envelopes:** standard, but more parsing and more choices for writers in four languages; JSON plus JCS is easier to read in a text editor, which auditors value. Revisit if a customer requires JWS.
- **Allow floats with full RFC 8785 number formatting:** possible with Go's `jsontext`, but every other-language writer would need an exact ECMAScript number serialiser. Rejected for v0.1.
- **A third-party RFC 8785 library:** not needed now that the Go standard library ships one.

## Rollout and rollback

Library and CLI only; nothing calls it yet. Rollback is reverting the PR. The format is marked draft (`nocfort-adr/0.1`) until the Guard weeks 13-15 freeze; breaking changes before then bump the `v` string, and the verifier rejects versions it does not know.
