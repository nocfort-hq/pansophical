# 0008. Post-quantum signatures (hybrid Ed25519 + ML-DSA) and encryption at rest

Status: Accepted
Date: 2026-12-04
Amended: 2026-12-04, with the code: the part header no longer repeats the key ID (it is in `session.key.enc`), `info` binds a random session nonce instead of the folder name, frames use the HPKE exporter key with explicit numbering, and the private key file format is RFC 9180's. Security properties are unchanged.

## Context

Recordings are evidence that people keep for years: audits, incident reviews, disputes with a customer. Two things can go wrong once large quantum computers exist:

1. **Forged evidence.** Ed25519 (0002) can be broken by a large quantum computer. Someone could then write a fake record, or a whole fake chain, that verifies with the real key. A recording kept for seven years has to stay trustworthy for seven years.
2. **Harvest now, decrypt later.** Today recordings are plain JSON Lines and gzip blobs, protected only by file permissions (0003). A copy that leaks (a backup, a shared drive, a ticket attachment, a stolen laptop) can be read at once. Encryption with only classical keys would protect today's leak against today's attacker. It would not protect against someone who keeps the copy until a quantum computer can break the key exchange.

On 2 December 2026 the NSA told owners of national security systems to move to CNSA 2.0 now and to build in crypto agility (the ability to change algorithms without changing the format). Pansophical is not a national security system, but regulated buyers (banks, insurers, government suppliers) copy these rules into their security questionnaires. Vignesh decided on 4 December 2026 that both hybrid signatures and encryption at rest go into v0.1.

Go 1.27 has everything in its standard library: `crypto/mldsa` (FIPS 204), `crypto/mlkem` (FIPS 203) and `crypto/hpke` (RFC 9180, including the hybrid ML-KEM KEMs). No new dependency is needed.

Users: everyone who records with `record`, `proxy` or `mcp`, and anyone who verifies a recording. Non-goals: post-quantum TLS on the agent's own connections (Go already uses X25519MLKEM768 by default for the upstream connection, and the agent-to-proxy hop is loopback), and protecting a recording from someone who also holds the decryption key.

## Decision

### Algorithms

| Purpose | Algorithm | Why |
| --- | --- | --- |
| Record signatures | **Ed25519 + ML-DSA-87**, both on every record | Hybrid: a forgery needs both broken. ML-DSA-87 is the CNSA 2.0 level |
| Encryption key exchange | **HPKE with ML-KEM-1024 + ECDH P-384** (`MLKEM1024P384`) | Hybrid, and both halves are CNSA algorithms (2.0 and 1.0) |
| Key derivation | HKDF-SHA384 | CNSA |
| Encryption | AES-256-GCM | CNSA |

The smaller sets (ML-DSA-65, ML-KEM-768 + X25519) are faster and smaller and are the common default elsewhere. We take the CNSA 2.0 levels because a buyer's questionnaire will ask for them by name, and the cost (below) is small for a recorder. This is the open question for review.

Every algorithm is named in the data (`alg` in each record, a suite ID in each encrypted file), so a later version can add or replace algorithms and old recordings still say what they used.

### Hybrid signatures in NOCFort ADR

Changes to SPEC.md, still version `nocfort-adr/0.1` (the format is a draft and not released; nothing outside this repository writes it):

- New `alg` value **`Ed25519+ML-DSA-87`**. `sig` is base64url (no padding) of the 64-byte Ed25519 signature followed by the 4,627-byte ML-DSA-87 signature. Both are made over the same signing input as today (section 4: `NOCFORT-ADR-SIG-v0\n` + the 32-byte digest). ML-DSA uses its pure mode with the context string `nocfort-adr`.
- A record verifies only if **both** signatures verify.
- In `adr.chain.start` and `adr.chain.part`, a hybrid key is `{kid, alg: "Ed25519+ML-DSA-87", public_key}` where `public_key` is base64url of the 32-byte Ed25519 key followed by the 2,592-byte ML-DSA-87 key.
- Hybrid key ID: `hybrid:` + lowercase hex of the first 16 bytes of SHA-256 over the two raw public keys concatenated.
- **A key fixes its algorithm.** A verifier accepts a record only when its `alg` equals the `alg` of the trusted key named by `kid`. So someone who can forge Ed25519 cannot strip the ML-DSA half and relabel the record `Ed25519`: the trusted key is hybrid, and a hybrid key never accepts an Ed25519-only record.
- Key files: the private key file holds two standard PKCS#8 `PRIVATE KEY` PEM blocks (Ed25519, then ML-DSA-87); the public key file holds two PKIX `PUBLIC KEY` blocks in the same order. Go's `crypto/x509` already reads and writes both kinds. A file with one Ed25519 block is still a valid Ed25519-only key.
- `nocfort-adr keygen` makes hybrid keys by default (`--alg ed25519` keeps the old kind). `nocfort-adr verify` accepts both kinds. Ed25519-only chains stay valid, so files written before this change still verify.
- New test vectors: a valid hybrid chain, and tampering cases for a bad Ed25519 half, a bad ML-DSA half, a stripped ML-DSA half relabelled `Ed25519`, and a hybrid record checked against an Ed25519-only trusted key.

Pansophical signs hybrid by default. If `~/.pansophical/keys/default.key` holds only an Ed25519 key, `record` adds an ML-DSA-87 key to both files once (written to new files and renamed in, owner-only permissions) and prints one line saying the key ID changed. A key given with `--key` is used as it is, so a team that has distributed an Ed25519 public key is not broken; `record` warns that the recording is not post-quantum signed.

### Encryption at rest

**What is encrypted:** every part file and every blob. Records hold hashes, IDs, model names, token counts, PII counts and redacted arguments; blobs hold the scrubbed request and response bodies. Both are encrypted. The session folder name (time and a random suffix) and file sizes stay visible.

**Keys:** a recording key pair, separate from the signing key.

- `record`, `proxy` and `mcp` need only the **public** key to write. The machine that records cannot read what it recorded unless the private key is also there.
- The private key decrypts, for `verify`, `report`, `sessions` and the new `pansophical decrypt`.
- `pansophical keygen --recording` writes `recording.key` (the private key as RFC 9180 `SerializePrivateKey` bytes for `MLKEM1024P384`, in one PEM block of type `PANSOPHICAL RECORDING PRIVATE KEY`, mode 0600) and `recording.pub` (type `PANSOPHICAL RECORDING PUBLIC KEY`). There is no standard PEM type for a hybrid KEM key yet; ours is versioned and documented.
- Recording key ID: `mlkem1024p384:` + hex of the first 16 bytes of SHA-256 over the public key.

**On by default.** On first use, Pansophical creates a recording key pair in `~/.pansophical/keys/`, next to the signing key, and encrypts from then on. With both keys on one laptop this mostly protects copies that leave the machine (backups, shared folders, uploads), which is how most leaks happen. Real separation is one step away and documented: keep only `recording.pub` on the recording machine (`--encrypt-to recording.pub` or `PANSOPHICAL_ENCRYPT_TO`) and the private key somewhere else. For sidecars, the docs mount only the public key, which matches the PRD rule that decryption happens on the customer's own infrastructure. `--no-encrypt` turns it off, and the `process_start` record says whether the recording is encrypted.

**Part files** (`part-0001.jsonl.enc`), written record by record so that a crash or full disk still loses at most the last record (0003):

```
"PANSOPHICAL-ENC-1\n"                       magic and format version
suite (2 bytes) | enc length (2) | enc
frame*:  length (4 bytes, big endian) | AES-256-GCM ciphertext of one record line
```

- One HPKE `Sender` per file. Its exporter gives the file's 32-byte frame key (`Export("pansophical part frames", 32)`). Frame n is sealed with AES-256-GCM under that key with the 12-byte nonce n, so a frame removed, repeated or moved fails to decrypt. (This is HPKE's own sequence numbering, made explicit so a reader can report which frame failed.)
- The HPKE `info` is the magic, the session nonce and the file name, so a part cannot be passed off as another session's or another part's. The session nonce is 16 random bytes stored in the clear in `session.key.enc`, which also names the recording key ID once for the whole session.
- After a failed write the part is retired: reusing its frame number with different content would reuse an AES-GCM nonce. The next record starts a new part, which has its own key.
- Cutting the file short at a frame boundary is not detected by the encryption, but it is by the chain (the chain is then unsealed, which `verify` reports). A torn last frame is reported like a torn last line.
- Encapsulation costs about 0.5 ms and 1,665 bytes per part, once.

**Blobs** (`blobs/<name>.gz.enc`): gzip, then one HPKE single-shot seal with `info` = magic + session nonce + the blob's SHA-256. The file name must not be the plaintext SHA-256 any more: anyone could then confirm a guess ("was this exact prompt sent?") by hashing it. Instead each session makes a random 32-byte naming key, stores it HPKE-encrypted in `session.key.enc` in the session folder, and names a blob by HMAC-SHA256(naming key, plaintext SHA-256). Storing the same bytes twice in a session still writes them once. The record's `blobs[].hash` stays the plaintext SHA-256, so `verify` checks a blob after decrypting it, as today.

**Reading:** `verify`, `report` and `sessions` take `--decrypt-key` (or `PANSOPHICAL_DECRYPT_KEY`; default: the key in `~/.pansophical/keys/` if present). They decrypt in memory and never write plaintext to disk. Without the key, `sessions` lists the session as encrypted, with times and sizes only. `pansophical decrypt <session> --to <folder>` writes a plain copy for tools that need one, with a warning.

`nocfort-adr verify` is unchanged: it reads plain NOCFort ADR files. Encryption is how Pansophical stores files, not part of the record format, so other tools can encrypt their own way.

### Who verifies without the decryption key

Nobody, in v0.1: checking the chain needs the records, and the records are inside the encryption. An auditor gets either the decryption key or a decrypted copy from `pansophical decrypt`. Signing the encrypted frames as well, so integrity can be checked without reading, is possible later (see alternatives).

## Data classification

No new data. Parts and blobs hold the same C1/C2 data as before; this note lowers their exposure. New secrets: the recording private key (C3, like the signing key: owner-only permissions, never in a record, never logged) and the per-session naming key (stored only encrypted).

## Threat model

| Threat | Mitigation |
| --- | --- |
| Quantum attacker forges records signed today | Hybrid signatures; a forgery needs Ed25519 and ML-DSA-87 broken |
| Downgrade: strip the ML-DSA half and relabel as `Ed25519` | `alg` is inside the hash; the trusted key fixes the algorithm |
| A recording copy leaks and is kept until quantum computers exist | Hybrid ML-KEM-1024 + P-384 encryption of parts and blobs |
| Guessing blob contents from file names | Blob names are an HMAC under a per-session secret |
| Frames removed, reordered or swapped between files or sessions | Frame numbering; `info` binds the session nonce and file name; the chain catches truncation |
| Recording private key on the same machine | Documented: keep only the public key where recording happens; sidecars mount the public key only |
| Lost recording private key | Recordings cannot be read, by design. `keygen` and the docs say to back the key up; `record` prints where it is on first creation |
| A bug in a new implementation | Standard-library primitives only (`crypto/mldsa`, `crypto/hpke`); test vectors; fuzzing of the frame reader |

## Failure modes

- Disk full during a frame write: as today, the record is lost and becomes a gap; the next frame must not be written into a torn one, so after a failed write the part is closed and a new part (new HPKE sender) starts.
- Wrong or missing decryption key: `verify` and `report` exit 2 with "encrypted with key <id>; pass --decrypt-key", not a list of broken records.
- Corrupted frame: that frame and everything after it in the part cannot be decrypted (HPKE numbering); `verify` reports where, and the next part decrypts normally.
- Crash: the tail behaves like an unencrypted part (at most one torn frame, chain unsealed).

## Performance

Measured on a 4-core cloud machine (Go 1.27.4):

| Step | Cost |
| --- | --- |
| Ed25519 sign | 26 µs |
| ML-DSA-87 sign | about 0.5 ms |
| ML-DSA-87 verify | about 0.23 ms |
| HPKE encapsulation (per part) | about 0.5 ms, 1,665 bytes |
| AES-256-GCM seal of a 2 KiB record | 1.4 µs |

Signing happens in the recorder, after the reply has reached the agent, so forwarding latency is unchanged. One recorder can sign about 2,000 records a second, far above model-call rates. Size is the real cost: a hybrid `sig` adds about 6.2 KB of base64 per record, so a typical 1-2 KB record becomes 7-8 KB. A session of 1,000 model calls grows by about 6 MB. Verification of 1,000 records takes about a quarter of a second more.

## Test plan

- NOCFort ADR: hybrid sign and verify; each tampering vector above; Ed25519-only chains and the existing test vectors still verify; fuzz the hybrid key and signature decoding.
- Keys: hybrid key files round-trip; an Ed25519-only default key is upgraded once, and a `--key` file is not changed.
- Encrypted parts: write, crash at every byte offset of the last frame, read back; removed, repeated and swapped frames and parts fail; fuzz the frame reader.
- Blobs: names are not the plaintext hash; deduplication within a session; a blob swapped in from another session fails.
- End to end: the existing `record`, `proxy` and `mcp` tests run with encryption on (the default); `verify` is clean with the key and exits 2 without it; `--no-encrypt` writes plain files as before; `pansophical decrypt` output verifies with `nocfort-adr verify`.
- Windows, macOS and Linux in CI.

## Alternatives considered

- **ML-DSA only on checkpoints** (every part start and the chain end) instead of every record. The hash chain links all records, so this is enough for complete chains and would save most of the size. It leaves the tail of a crashed, unsealed chain protected by Ed25519 only, and makes the rule harder to explain. Kept as the first thing to try if recording sizes become a problem.
- **ML-DSA alone, no Ed25519.** Smaller, but ML-DSA is new and a flaw in it or in its implementation would leave nothing. Hybrid is the common choice while post-quantum algorithms mature.
- **SLH-DSA (FIPS 205) instead of ML-DSA.** Very conservative, but signatures of 8-50 KB per record and no Go standard-library package yet.
- **Encryption off by default.** Simpler, but most people never turn such options on, and recordings hold prompts and replies.
- **age or another file-encryption tool.** It would add a dependency to every reader, its post-quantum recipient type is not at the CNSA levels, and it encrypts whole files rather than one record at a time. HPKE is an RFC and is in the standard library.
- **Encrypt only the blobs.** Records also carry identities, tool names and redacted arguments.
- **Sign the encrypted frames too** so an auditor can check integrity without the decryption key. Useful, but it doubles the signature cost; later, if auditors ask for it.

## Rollout and rollback

Lands in v0.1 before the first release, so no released recording uses the old forms. Two PRs: (1) hybrid signatures in NOCFort ADR and Pansophical, (2) encryption at rest. Each is revertible on its own; recordings written with a reverted feature remain readable by any build that has it, and `pansophical decrypt` gives a plain copy that every build can verify. Docs: a "Keys" page covering the signing key, the recording key, backups and the sidecar setup.
