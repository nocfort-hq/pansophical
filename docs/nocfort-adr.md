# The NOCFort ADR record format

Pansophical writes its recordings in NOCFort ADR (agent decision record), an open format with its own standalone verifier, `nocfort-adr`. Any tool can write it. The full specification is [nocfort-adr/SPEC.md](../nocfort-adr/SPEC.md), with a JSON Schema and published conformance test vectors.

## In one paragraph

Each record is one JSON line, hashed in canonical form (RFC 8785). It holds the SHA-256 of the record before it, a sequence number, and signatures from the writer's key. Keys are hybrid by default: an Ed25519 signature and a post-quantum ML-DSA-87 signature (FIPS 204), and both must verify, so a record stays trustworthy even if one algorithm is broken later. A chain starts with `adr.chain.start`, may continue across files with `adr.chain.part`, records lost copies as `adr.gap`, and ends with `adr.chain.end`.

## Fields you will see

| Field | Meaning |
| --- | --- |
| `v` | Format version, `nocfort-adr/0.1` |
| `type` | What happened, for example `pansophical.model_call`. Types starting with `adr.` are the chain's own |
| `chain_id`, `seq`, `prev_hash` | Which chain, the position in it, and the hash of the record before |
| `ts` | When it was written (UTC) |
| `producer` | The tool that wrote it, with its version |
| `actor` | Who acted: type, ID and `verified` (always `false` for Pansophical, because it only observes) |
| `on_behalf_of` | Who the app says the action was for, also with `verified` |
| `action` | What kind of action (`model_call`, `tool_call`, `tool_list`, `retrieval`, `process`), its name and target |
| `decision` | The outcome. Pansophical always writes `observed`; enforcing tools such as NOCFort Tyrant write `allow`, `deny`, `approval` or `sandbox`, with the policy version and approver |
| `context` | Optional references to what the agent read: source, chunk, vector and graph IDs, and hashes. Never the text itself |
| `blobs` | Request and reply bodies stored outside the record, by hash and size |
| `pii` | PII found, by type and count, never values |
| `correlation` | Trace, span and request IDs |
| `body` | The details for that type |
| `alg`, `kid`, `hash`, `sig` | The signature algorithm, key ID, the record's hash and its signatures |

## Verify with the standalone tool

```sh
nocfort-adr keygen --out team                       # team.key (keep private), team.pub
nocfort-adr verify --key team.pub session.jsonl
nocfort-adr verify --key team.pub part-1.jsonl part-2.jsonl
```

Exit codes are the same as `pansophical verify`: 0 intact, 1 tampered or malformed, 2 usage or file error, 3 intact with warnings.

## Writing records from Go

The Go library `github.com/nocfort-hq/pansophical/nocfort-adr/adr` writes and verifies chains with the standard library only. See the [NOCFort ADR README](../nocfort-adr/README.md) for an example. It enforces the format's rules: integers within ±(2^53 − 1), no reserved types, IDs and hashes only in `context`.

## Status

The format is `nocfort-adr/0.1`, a draft. It may change until it is frozen. No NOCFort account, key or network call is ever needed to write or check it.
