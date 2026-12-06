# Troubleshooting

## My agent's calls aren't in the recording

Run `pansophical doctor -- <your start command>`. It tells you whether calls went around Pansophical and which one setting to change. Common causes:

- The client has its own base URL setting and ignores `OPENAI_BASE_URL` (LangChain4j, Spring AI, LiteLLM, n8n). Point that setting at the proxy.
- The address is written in the code. Change it to read the environment variable.
- The provider is Azure OpenAI. Its client ignores `OPENAI_BASE_URL`: set `OPENAI_BASE_URL=https://YOUR-RESOURCE.openai.azure.com` before `record` and use the proxy's address as `azure_endpoint` ([Supported and tested](compatibility.md)).
- The provider is Gemini, Vertex AI or Bedrock. The proxy can't record these; turn on your framework's OpenTelemetry GenAI instrumentation and they are recorded from traces.

## "could not be recorded" at the end of a run

Copies were dropped because the disk couldn't keep up, or a write failed. The recording has a signed `adr.gap` saying how many. Use a faster or emptier disk, or give the queue more room with `--queue-size` and `--queue-memory`. If your rules say no call may go out unrecorded, use `--require-record`.

## `verify` exits with 3

The recording is intact but has a warning. Read the warning:

- **not sealed:** it is still being written, or its writer died. If nothing is writing to it, run `pansophical seal SESSION`, or start `record`, `proxy` or `mcp` in the same folder and it is sealed on its own.
- **gap:** some copies were lost; see above.
- **torn_line / torn_frame:** the last record was cut off by a crash or a full disk. Everything before it is intact.
- **no trusted key:** pass the signer's public key with `--key`.

## `verify` exits with 2 and names a key

The recording is encrypted to a recording key this machine doesn't have. Pass it with `--decrypt-key`, or put it in `~/.pansophical/keys/`. After a key rotation, older recordings need their old key (`recording-<id>.key`).

## A sidecar says to run `pansophical seal`

A sidecar that holds only the recording public key can't close an encrypted recording whose writer was killed, because the closing record must link to the last record, which only the private key can read. Copy the session folder (or mount the volume) where the key is and run the command it printed:

```sh
pansophical seal --decrypt-key recording.key SESSION
```

## A warning that `--out` won't outlive the container

On Linux, `proxy` and `mcp --http` warn when recordings would go to the container's own disk or to memory. Mount a volume and point `--out` at it. Add `--require-durable-out` to make the warning a refusal.

## The session lock doesn't work on my network drive

Some network file systems don't support the lock. Recording still works, but crashed recordings there can't be sealed on their own; run `pansophical seal --force SESSION` once nothing is writing to it. `doctor` checks this.

## I lost `recording.key`

Recordings encrypted to it can't be read by anyone, Pansophical included. For future recordings, move the old `recording.pub` out of the keys folder, run `pansophical keygen --recording`, and keep a backup of the new key. Neither the contents nor the signatures can be recovered, because the whole record is encrypted.
