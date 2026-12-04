# Verify a recording

`pansophical verify SESSION` proves a recording wasn't changed after it was written.

```sh
pansophical verify 20261204-101500-1a2b3c4d
pansophical verify --key team.pub --json /recordings/20261204-101500-1a2b3c4d
```

## What it checks

1. **Signatures:** every record carries an Ed25519 and an ML-DSA-87 signature, and both must verify against the public key you trust (`--key`, else `~/.pansophical/keys/default.pub`).
2. **Chain:** each record holds the SHA-256 of the one before, across every part. An edited, removed, inserted or reordered record breaks the chain at that point.
3. **Ending:** the recording ends with a closing record. A recording that is still being written, crashed, or was cut off is reported.
4. **Bodies:** every stored request and reply still matches the hash its record holds.
5. **Encryption:** for encrypted recordings, every frame decrypts and is in its place. A frame that is altered, removed, repeated or moved fails (`bad_frame`). Decryption happens in memory; nothing plain is written to disk.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Intact, sealed, signed by a key you trust |
| 1 | Changed or damaged: the problems are listed |
| 2 | Usage or file error, or the recording key it needs is missing (it names the key) |
| 3 | Intact, with warnings: not sealed, a gap, a torn last record after a crash, or no trusted key |

## Checking without Pansophical

Recordings use the open [NOCFort ADR](nocfort-adr.md) format, so an auditor can check them with the standalone verifier and nothing else. For an encrypted recording, make a plain copy first:

```sh
pansophical decrypt --to ./for-audit 20261204-101500-1a2b3c4d
nocfort-adr verify --key default.pub ./for-audit/part-*.jsonl
```

Give the auditor your public signing key by a route other than the recording itself. Without a trusted key, a verifier can only say the file is consistent, not who signed it, and always warns.
