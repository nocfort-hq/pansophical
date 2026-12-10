# Reports

`pansophical report SESSION` turns a recording into one self-contained HTML file. It opens in any browser, offline, and makes no network requests.

```sh
pansophical report 20261204-101500-1a2b3c4d            # full report
pansophical report --redact 20261204-101500-1a2b3c4d   # safe to share
pansophical report --open --to run.html 20261204-101500-1a2b3c4d
```

## What's in it

- **Verify result at the top:** intact or not, sealed or not, gaps, who signed it.
- **Run header:** command, start and end, duration, exit code.
- **Models and tokens:** each model used, calls, input and output tokens, errors. Tokens are as the provider reported them: a reply with no usage shows "not reported", never 0 and never an estimate, and a model where only some replies reported says "N of M calls". Cached input, cache-write and reasoning tokens get columns of their own when a provider sends them, and are never added to the input and output counts.
- **Tools:** each tool asked for, how often, and its results.
- **MCP servers:** each server with its tools and description fingerprints, flagging any that changed.
- **Timeline:** every call in order. Each tool request links to its result and to the model call that came next.

## Three kinds

| Kind | How you get it | Holds |
| --- | --- | --- |
| Full | `pansophical report SESSION` | Everything, including prompts, replies, tool arguments and results |
| Redacted | `pansophical report --redact SESSION` | Structure, timings and counts; payloads replaced by their SHA-256 and length, so a reviewer can still match them against the original |
| Summary | Written on its own after an encrypted recording, as `summary.html` | Models, tools, counts, tokens, timings and failures only. No content, no content hashes, no reported identities |

## What redaction does and does not do

`--redact` is all or nothing. It replaces **every** prompt, reply, tool argument and tool result with its SHA-256 hash and length. You cannot keep some fields (say, order numbers) and hide others (say, email addresses); that needs field-level masking, which is part of NOCFort Tyrant, not Pansophical.

- A hash is for matching, not for secrecy. A short or predictable value (a yes or no, a four-digit code, a known name) can be guessed by hashing candidates and comparing. If a redacted report may reach someone who could guess your values, share the summary instead: it holds no content and no content hashes.
- Redaction applies to reports. The recording on disk holds the content, so keep it encrypted (the default) and share a report, not the recording.
- Credential headers (`Authorization`, `x-api-key`, `api-key` and similar) are dropped before anything is written, and the conformance suite checks that a key sent by an SDK never appears in the recording. This holds with or without `--redact`.

## Where reports go

- **Plain recording:** `report.html` is written into the session folder automatically when the recording ends.
- **Encrypted recording:** `summary.html` is written into the session folder automatically when this machine holds the recording key. The full report is made only on request, with the key, and goes to the current folder as `SESSION-report.html`, never into the session folder. It holds the recording unencrypted: protect it, and delete it when you're done.
- `--to FILE` writes somewhere else. `--no-report` on `record`, `proxy`, `mcp` and `seal` skips the automatic file.

## Safety

The page uses a strict Content-Security-Policy that allows only its own style and script, by hash. Every recorded value is escaped. Bidirectional and invisible Unicode characters are shown as ⟨U+XXXX⟩, so a crafted reply can't hide text. The page works without JavaScript. Open Sans is embedded (SIL OFL 1.1).

## Many recordings

`pansophical sessions` lists recordings, newest first, with start time, number of records, sealed or not, exit code and command. For encrypted recordings without the key, it shows the start time only.
