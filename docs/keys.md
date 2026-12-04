# Keys

Pansophical uses two key pairs. Both are made on first use in `~/.pansophical/keys/` (or `$PANSOPHICAL_HOME/keys/`), and both private keys are written with owner-only permissions. Design: [decision note 0008](decisions/0008-post-quantum-signatures-and-encryption-at-rest.md).

| Key pair | Files | What it does | Algorithms |
| --- | --- | --- | --- |
| Signing key | `default.key`, `default.pub` | Signs every record, so changes to a recording are detected | Ed25519 + ML-DSA-87 (both signatures must verify) |
| Recording key | `recording.key`, `recording.pub` | Encrypts recordings on disk; only the private key can read them | HPKE: ML-KEM-1024 + ECDH P-384, HKDF-SHA384, AES-256-GCM |

The two are separate on purpose. The public half of the signing key goes to whoever checks recordings. The private half of the recording key goes to whoever may read them.

## Back up `recording.key`

Recordings are encrypted by default. If `recording.key` is lost, the recordings encrypted to it cannot be read by anyone, Pansophical included. Keep a copy somewhere safe, such as a password manager or a secrets vault. The first `record` that creates the key prints its ID and this reminder.

## Recording on one machine, reading on another

With both keys on one laptop, encryption protects the copies that leave it: backups, shared folders, uploads, a lost disk. For real separation, keep only the public half where recording happens:

```sh
# On the machine that will read recordings
pansophical keygen --recording --dir ./team-keys
# copy team-keys/recording.pub to the recording machine; keep recording.key here

# On the recording machine
pansophical record --encrypt-to recording.pub -- python agent.py
# or: export PANSOPHICAL_ENCRYPT_TO=/path/to/recording.pub
```

If `~/.pansophical/keys/` holds `recording.pub` but no `recording.key`, Pansophical uses that public key and creates nothing. So you can also copy just the public key into place.

## Reading encrypted recordings

`verify` and `sessions` decrypt in memory and never write plaintext to disk. They use `--decrypt-key FILE`, else `$PANSOPHICAL_DECRYPT_KEY`, else `~/.pansophical/keys/recording.key` if it exists.

```sh
pansophical verify --decrypt-key team-keys/recording.key 20261204-101500-1a2b3c4d
pansophical sessions --decrypt-key team-keys/recording.key
```

Without the right key, `verify` exits with code 2 and names the key the recording needs. `sessions` lists the recording as encrypted, with its start time only.

An auditor who should check a recording without holding your recording key can get a plain copy:

```sh
pansophical decrypt --to ./for-audit 20261204-101500-1a2b3c4d
nocfort-adr verify --key default.pub ./for-audit/part-*.jsonl
```

The copy holds the recording unencrypted. Protect it, and delete it when the audit is done.

## Rotating the recording key

One recording key reads every recording made with it, however many there are. To change keys, for example once a year or when someone with access leaves:

```sh
pansophical keygen --recording --rotate
# kept the old recording key as ~/.pansophical/keys/recording-<id>.key (and .pub)
```

New recordings use the new key. Every recording names its key in `process_start`, so `verify`, `report`, `sessions`, `seal` and `decrypt` pick the matching key from the keys folder (`recording.key` and any `recording-*.key`) without being told. For keys kept elsewhere, repeat `--decrypt-key`, or list them in `PANSOPHICAL_DECRYPT_KEY` separated like `PATH` (`:` on Linux and macOS, `;` on Windows). Keep the old key as long as you keep recordings made with it (decision note 0012).

If recording machines hold only the public key, copy the new `recording.pub` to them after rotating.

## Turning encryption off

`--no-encrypt` on `record`, `proxy` or `mcp` writes plain files, as before 0008. The first record of every recording (`process_start`) says which recording key it is encrypted to, or `"encryption":"off"`.

## What is still visible

The session folder's name (start time and a random suffix), the number of parts and blobs, and their sizes. Blob file names are keyed hashes, so they do not reveal what a blob holds.

When the machine that recorded holds `recording.key`, the session folder also gets `summary.html` (decision note 0009). It shows the outline of the run: which models and tools were used, when, how often, token counts, timings and whether calls failed. It holds no prompts, outputs, tool arguments or results, error messages, reported identities, and no content hashes. Turn it off with `--no-report`. A machine with only the public key writes no summary.

The full report of an encrypted recording is made only on request, with the key: `pansophical report SESSION` writes `SESSION-report.html` to the current folder, never into the session folder. It holds the recording unencrypted, so protect it and delete it when you are done. `--redact` makes a copy that is safe to share.

## Signing keys

`pansophical record` creates a hybrid signing key on first use. An older Ed25519-only `default.key` gets an ML-DSA-87 half added once, keeping its Ed25519 half; its key ID changes, and the new ID is printed. A key given with `--key` is used as it is, with a warning if it is Ed25519-only. Make keys for a team or a server with `nocfort-adr keygen` (hybrid by default).

## Sidecars

Mount the signing private key and the recording **public** key only. Then the container can write recordings it cannot read. See [sidecar.md](sidecar.md).

If a sidecar is killed (for example by an out-of-memory kill), its recording ends without a closing record. A plain recording is closed automatically the next time Pansophical starts in the same folder. An encrypted one can only be closed where `recording.key` is, because the closing record must link to the last record, which only the key can read. The sidecar prints the command to run instead: `pansophical seal --decrypt-key recording.key SESSION` on the machine that holds the key (decision note 0010).
