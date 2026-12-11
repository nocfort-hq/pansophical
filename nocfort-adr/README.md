# NOCFort ADR

**Tamper-evident, signed records of what an AI agent did. Verify offline with a public key.**

NOCFort ADR (agent decision record) is an open format plus a Go library and a command-line verifier. Pansophical writes it; any tool can. Each record is one JSON line, chained to the one before by SHA-256 and signed, so an edited, removed, inserted or reordered record is caught by `nocfort-adr verify`. Keys are hybrid by default: every record carries an Ed25519 signature and a post-quantum ML-DSA-87 signature (FIPS 204), and both must verify, so a recording stays trustworthy even if one of the two algorithms is broken later ([decision note 0008](../docs/decisions/0008-post-quantum-signatures-and-encryption-at-rest.md)). Ed25519-only keys (`keygen --alg ed25519`) still work.

> **Status: draft (`nocfort-adr/0.1`).** The format may change until it is frozen. No NOCFort account, key or network call is ever needed.

| | |
| --- | --- |
| Specification | [SPEC.md](SPEC.md); 0.2 additions (verifier reads them; the writer emits them when `FormatVersion` asks for 0.2): [SPEC-0.2-draft.md](SPEC-0.2-draft.md) |
| JSON Schema (non-normative helper) | [schema/record.schema.json](schema/record.schema.json) |
| Conformance test vectors | [testvectors/](testvectors/README.md) |
| Design note | [docs/decisions/0002](../docs/decisions/0002-nocfort-adr-record-format.md) |
| Go library | `github.com/nocfort-hq/pansophical/nocfort-adr/adr` |

## Quick start

```bash
go install github.com/nocfort-hq/pansophical/nocfort-adr/cmd/nocfort-adr@latest

nocfort-adr keygen --out team           # writes team.key (keep private) and team.pub (hybrid Ed25519 + ML-DSA-87)
nocfort-adr verify --key team.pub session.jsonl
nocfort-adr verify --key team.pub part-1.jsonl part-2.jsonl   # rotated parts, in order
```

`verify` exit codes:

| Code | Meaning |
| --- | --- |
| 0 | Intact, sealed, signed by a key you gave with `--key` |
| 1 | Tampered or malformed: see the problems listed |
| 2 | Usage or file error |
| 3 | Intact, with warnings: not sealed (still being written, crashed, or cut off at the end), a recording gap, or no `--key` given |

Without `--key`, signatures are checked against the keys declared inside the file. That proves the file is internally consistent, not who signed it, so the result is always a warning. Always pass the signer's public key that you got by some other route.

## Writing records from Go

```go
priv, _ := adr.ReadPrivateKeyFile("team.key")
signer, _ := adr.NewSigner(priv) // Ed25519 or hybrid, from the key file

opts := adr.WriterOptions{Producer: adr.Producer{Name: "my-agent", Version: "1.2.0"}}
w, err := adr.NewWriter(f, signer, opts) // writes adr.chain.start
// handle err

_, err = w.Append(adr.Event{
	Type:     "myagent.tool_call",
	Actor:    &adr.Actor{Type: "agent", ID: "refund-agent", Verified: false},
	Action:   &adr.Action{Kind: "tool_call", Name: "issue_refund"},
	Decision: &adr.Decision{Outcome: "observed"},
	Body:     map[string]any{"latency_ms": 85},
})

next, err := adr.ContinueWriter(f2, signer, w.State(), opts) // start a new part (rotation)
_, err = next.Seal(adr.EndCompleted)                         // end the chain
```

The writer emits format 0.1 by default. To write 0.2, with `links`, `delegation`, `repro` and `adr.erasure` records, set `FormatVersion: adr.VersionV02` in `WriterOptions`. Only verifiers from Pansophical v0.2.0 on read 0.2 chains. A continued part keeps its chain's version.

Rules the writer enforces, so it never writes a record the verifier would reject:

- Numbers must be integers within ±(2^53 - 1). Write fractions as strings (`"temperature": "0.7"`).
- Types starting with `adr.` are reserved for the chain records the writer adds itself.
- `context` items hold IDs and hashes only; there is no field for retrieved text.
- Redact before you write. Never put credentials or restricted data (government IDs, card numbers, health data) in a record.

## Licence

Apache-2.0, like the rest of this repository.
