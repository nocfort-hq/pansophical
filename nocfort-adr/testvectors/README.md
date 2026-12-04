# NOCFort ADR test vectors

Files that any NOCFort ADR writer or verifier, in any language, can use to prove it agrees with the reference Go implementation.

- `manifest.json` lists every case: the files (verify them in the order given, as one chain), the trusted keys, the expected verdict (`verified`, `warnings` or `invalid`) and the distinct problem and warning codes a conforming verifier reports.
- `test-key.pub` and `other-key.pub` (Ed25519) and `hybrid-key.pub` (Ed25519 + ML-DSA-87) are **public test keys**. Each private seed is SHA-256 of the key's `seed_text` in the manifest (the hybrid key's ML-DSA seed is SHA-256 of `seed_text` + `" ml-dsa"`), so the vectors can be reproduced byte for byte. The hybrid vectors use ML-DSA's deterministic variant for that reason. Never use these keys for real records.
- All content is synthetic.

To reproduce the valid chains, a writer uses the test key, the clock and random source described in `manifest.json`, and writes the same events. The Go generator is `TestVectors` in [`../adr/vectors_test.go`](../adr/vectors_test.go); regenerate with:

```bash
go test ./nocfort-adr/adr -run TestVectors -update
```

The test fails if a committed file differs from the generator, so any format change shows up in review.

These files must keep their exact bytes: `.gitattributes` turns off line-ending conversion for this folder.
