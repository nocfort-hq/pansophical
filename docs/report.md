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
- **Models and tokens:** each model used, calls, input and output tokens, errors.
- **Tools:** each tool asked for, how often, and its results.
- **MCP servers:** each server with its tools and description fingerprints, flagging any that changed.
- **Timeline:** every call in order. Each tool request links to its result and to the model call that came next.

## Three kinds

| Kind | How you get it | Holds |
| --- | --- | --- |
| Full | `pansophical report SESSION` | Everything, including prompts, replies, tool arguments and results |
| Redacted | `pansophical report --redact SESSION` | Structure, timings and counts; payloads replaced by their SHA-256 and length, so a reviewer can still match them against the original |
| Summary | Written on its own after an encrypted recording, as `summary.html` | Models, tools, counts, tokens, timings and failures only. No content, no content hashes, no reported identities |

## Where reports go

- **Plain recording:** `report.html` is written into the session folder automatically when the recording ends.
- **Encrypted recording:** `summary.html` is written into the session folder automatically when this machine holds the recording key. The full report is made only on request, with the key, and goes to the current folder as `SESSION-report.html`, never into the session folder. It holds the recording unencrypted: protect it, and delete it when you're done.
- `--to FILE` writes somewhere else. `--no-report` on `record`, `proxy`, `mcp` and `seal` skips the automatic file.

## Safety

The page uses a strict Content-Security-Policy that allows only its own style and script, by hash. Every recorded value is escaped. Bidirectional and invisible Unicode characters are shown as ⟨U+XXXX⟩, so a crafted reply can't hide text. The page works without JavaScript. Open Sans is embedded (SIL OFL 1.1).

## Many recordings

`pansophical sessions` lists recordings, newest first, with start time, number of records, sealed or not, exit code and command. For encrypted recordings without the key, it shows the start time only.
