# 0009. The HTML report: `pansophical report` and a reusable renderer

Status: Accepted (Vignesh, 2026-12-04)
Date: 2026-12-04
Amended: 2026-12-04, with Vignesh's choices: encrypted recordings get an automatic summary report (no content), and Open Sans is embedded. Amended again while building: the off switch is named `--no-report` (it covers plain recordings too), a machine with only the recording public key writes no summary, `report` exit codes follow `verify`, and `--open` keeps one approved gosec exception.

## Context

Weeks 7-8 of the v0.1 plan. Pansophical's promise is "record, report, verify". Recording (0003 to 0007) and verifying (0002, 0008) are built, but today the only way to see what an agent did is to read JSON Lines. The report is what a person actually looks at, and it is the "alpha" that PRD D20 hands to design partners at about week 8 ("run this on your agent and we'll show you what it really did").

The plan and the PRD set these requirements:

- One self-contained HTML file. No CDN, no network request, works offline in any browser. Open Sans and the brand status colours (BRAND.md).
- It shows: a timeline of the run; every model call (provider, model, tokens, latency, tools offered, tools the model asked for); every tool call with its arguments and result; the MCP servers and tools present, with a fingerprint of each tool description; OpenTelemetry spans (agents, tools, retrieval) and which events came only from the app's own traces; who each call was for, as reported by the app; and every gap in the recording.
- `pansophical report <session>` builds it. `--redact` makes a copy that is safe to share: payloads masked, hashes kept.
- Every payload is escaped, because tool results and model output are untrusted. A strict Content Security Policy, and no inline script built from data (framework 2.2).
- A 10,000-event session opens in under 2 seconds. Playwright checks it with the network blocked.
- NOCFort Tyrant reuses the renderer for its hosted per-customer reports (PRD 4.5, D8), so it is a clean package that takes NOCFort ADR records as input, not something tied to Pansophical's folders.

Users (PRD section 9): platform and security teams evaluating an agent (primary), engineers at AI-as-feature SaaS companies handing a report to a customer's security reviewer (primary), agent developers debugging a run (secondary), auditors (secondary, they use `verify`).

Non-goals: a server, a dashboard, a live view, search across sessions, charts of cost (tokens only, no prices, per the plan), editing anything, PDF output (the browser's Print to PDF is enough for v0.1), and judging the agent (no "risky" scores; the report shows what happened).

## Decision

### Commands

```
pansophical report [--out DIR] [--to FILE] [--redact] [--decrypt-key FILE] [--open] SESSION
```

- SESSION is a folder name in `--out` (default `~/.pansophical/sessions`, as for `verify`) or a path.
- It reads the recording with `session.Open` (0008), runs the same verification as `pansophical verify`, and renders the report from the records, the blobs and the verify result. It never changes the recording.
- `--to FILE` names the output. The default depends on encryption (next section).
- `--open` opens the file with the system browser (`open`, `xdg-open`, or `rundll32 url.dll,FileProtocolHandler` on Windows), passing the path as one argument with no shell. Off by default, so scripts and CI never launch a browser. It needs one gosec G204 exception, approved by Vignesh on 4 Dec 2026.
- Exit codes follow `verify`: 0 report written and the recording verifies, 1 report written but verification found problems (the report shows them at the top), 2 usage or a key problem, 3 the recording cannot be read at all.

`record`, `proxy` and `mcp` write a report automatically when the session ends: the full report for plain recordings, a summary for encrypted ones (next section).

### Reports and encryption at rest

A full report is the recording in readable form, so writing one next to an encrypted recording would undo 0008. The rule: **Pansophical never writes a full plaintext report by itself for an encrypted recording.** It writes a summary instead (Vignesh, 4 Dec 2026).

| Recording | When the run ends | `pansophical report SESSION` |
| --- | --- | --- |
| Plain (`--no-encrypt`) | Writes the full `report.html` in the session folder, as the plan describes, and prints its path | Rewrites `report.html` in the session folder |
| Encrypted (the default) | Writes a **summary report**, `summary.html`, in the session folder and prints its path, plus one line with the command for the full report | Needs the recording key (`--decrypt-key`, `$PANSOPHICAL_DECRYPT_KEY` or the local `recording.key`, as for `verify`). Writes the full report as `<name>-report.html` in the current folder, never inside the session folder, and prints that the file is unencrypted, as `decrypt` does |

**The summary report** uses the same page and the same renderer with a third mode, `Summary`, stricter than `--redact`:

- Shown: the verify result, session times, exit code, key IDs, counts, models, providers and hosts, token counts, latency, status codes, tool and MCP server names, finish reasons, errors as their type and status (not their message text), and gaps.
- Left out entirely: prompts, outputs, bodies, tool arguments and results, span attributes holding text, reported identities, error messages, header values, and **all content hashes**. A redacted report shows a SHA-256 for each masked value; the summary does not, because a short value such as "yes" or an account number could be guessed from its hash, and this file sits unencrypted next to the recording.
- Tool description fingerprints are kept: they are hashes of MCP server descriptions, which are public to anyone who runs that server, not of the user's data.
- Its banner says it is a summary, that the content stays encrypted, and gives the command for the full report.

What a leaked session folder now reveals beyond 0008's list (folder name, file count and sizes): the outline of the run, meaning which models and tools were used, when, how often, and whether calls failed. Not what was said or done with the data. docs/keys.md's "What is still visible" section is updated to say so, and `--no-report` on `record`, `proxy` and `mcp` turns the automatic report off for users who want nothing readable on disk.

### What the report shows

One page, top to bottom:

1. **Header.** Session name, command (already scrubbed by `record`), start and end time, duration, exit code, Pansophical version, signing key ID, recording key ID or "not encrypted", and whether this copy is full or redacted. A full report carries a banner: "Contains the agent's prompts, outputs and tool data. Share the redacted copy (`--redact`) instead."
2. **Verification.** The `verify` result in plain words: "Intact: N records in M parts, signatures valid, nothing missing", or the problems found, each with its part and record number. Gaps are listed here too, with times and counts.
3. **Summary.** Counts of model calls, tool calls, MCP calls and spans; tokens in and out per model; calls per provider and host; errors; the tools offered and used; who the calls were for (reported by the app, never verified).
4. **MCP servers and tools.** Each server with its tool list, the SHA-256 fingerprint of each tool's description, and a flag when a description changed during the run.
5. **Timeline.** Every event in order, one row each: time from start, type, source (proxy = seen on the wire; trace only = reported by the app; MCP proxy), a one-line summary (model and tokens, tool name, span name), status, latency. Model calls and tool calls are linked by their IDs, so the tool a model asked for, its result and the next model call read as one thread. A network call that no trace explains says so.
6. **Details on demand.** Each row opens (HTML `<details>`, no script needed) to show the record's fields, request and response bodies from the blobs, tool arguments and results, and the record's hash and signature key ID.

Status colours come from BRAND.md: green for success, orange for warnings such as truncated bodies or reported identities, blue for informational events, red for errors, gaps and verification problems. Light and dark themes follow the system setting.

### Redacted copies

`--redact` keeps the structure and masks the content:

- Kept: event types, times, providers, models, hosts, token counts, latency, status codes, tool and MCP server names, tool description fingerprints, record hashes, the verify result, gaps.
- Masked: prompts, outputs, request and response bodies, tool arguments and results, span attributes that hold text, and reported identities. Each masked value is shown as its SHA-256 and length, so the holder of the original recording can show that a value matches.
- Header URLs and paths keep the host and drop query strings.
- The report states it is redacted and lists what was masked.

A reviewer cannot re-verify signatures from a redacted report, because the signed records contain the masked text. What they can do is ask for the recording and run `pansophical verify` or `nocfort-adr verify`; the report shows the chain's last record hash, so they can check it is the same run.

### Rendering

- **Package `report`** at the top level of the module (not `internal/`), so Tyrant can import it. It has no dependency on `cmd`, sessions on disk or encryption. Its input:

  ```go
  type Input struct {
      Records []adr.Record           // in chain order, all parts
      Verify  *adr.Report            // nil if not verified
      Blob    func(hash string) ([]byte, error) // nil when bodies are not available
      Meta    Meta                   // session name, key IDs, encryption, producer
  }
  func Render(w io.Writer, in Input, opts Options) error
  type Options struct { Mode Mode; MaxBody int; Now func() time.Time } // Mode: Full, Redacted or Summary
  ```

  Pansophical-specific meaning (event types `pansophical.*`) lives in one file of the package, so a Tyrant event set can be added beside it.
- **Server-side HTML** with `html/template`, which escapes by context. Every value goes through the template; nothing is built by string concatenation. Bodies are shown as text in `<pre>`, never as HTML, and JSON bodies are pretty-printed after parsing.
- **Script.** One small vanilla JavaScript file for filtering by type, text search and "expand all". The page works without it. Data is not passed to the script as code: the script reads the rendered DOM only.
- **Content Security Policy** in a `<meta>` tag: `default-src 'none'; style-src 'sha256-…'; script-src 'sha256-…'; font-src data:; img-src data:; base-uri 'none'; form-action 'none'`. The hashes are computed at build time from the embedded CSS and JS. No inline event handlers, no `javascript:` URLs. A payload that contains `<script>` stays text.
- **Assets** embedded with `go:embed`: the template, CSS, JS, the logo SVG, and Open Sans Regular and SemiBold as Latin-subset WOFF2 (about 40 KB each). Open Sans is under the SIL Open Font License 1.1, which allows bundling. Its licence text goes into `third_party/` and the release notices. The licence check in CI (`go-licenses`) covers Go modules only, so the font is listed by hand in `NOTICE`.
- **Size limits.** Each body is shown up to 256 KB (`MaxBody`); longer ones show the start and say how much was cut. A report is capped at 64 MB; past that, bodies are left out after the cap and the report says so. Recording-side caps (0003) already bound what is in the blobs.
- **Deterministic output.** Same input and same `Now` give byte-identical HTML, so snapshot tests are stable and a report can be compared.

### Performance

The 10,000-event budget (open in under 2 seconds) is met with plain HTML: closed `<details>` elements are cheap for the browser, and bodies inside closed rows are not laid out. A benchmark renders a synthetic 10,000-event session; the Playwright test measures the time to `load` with the network blocked. Rendering in Go stays under 1 second and under 200 MB for that session.

## Data classification

- The full report holds C2 data (prompts, outputs, tool data, possibly personal data in them) and C1 metadata. It holds no credentials: they are never recorded (0003), and the scrubber runs again on header values shown in the report.
- The redacted report holds C1 only: names, counts, times and hashes.
- Neither holds key material. Key IDs are public.
- The summary report holds C1 only, and less than the redacted report: no content hashes.
- Retention: reports are files the user owns. `sessions prune` deletes `report.html` and `summary.html` with the session. Reports written outside the session folder are the user's to delete; the command says so.

## Threat model

| Asset or entry point | Threat | Mitigation |
| --- | --- | --- |
| Tool results, model output, MCP descriptions in the recording (attacker: prompt injection, malicious MCP server) | Script injection into the report (XSS), or markup that hides or fakes rows | `html/template` escaping, bodies only in `<pre>` as text, strict CSP with hashed script and style, no data in script, injection test cases (`<script>`, `</pre>`, attribute breakouts, `javascript:` URLs, Unicode bidi controls and zero-width characters, which are shown visibly) |
| A report opened from email or a shared drive | It phones home or loads remote content | `default-src 'none'`, no external URLs anywhere; Playwright fails the test on any network request |
| A tampered recording | The report shows tampered data as genuine | The report runs `verify` first and puts problems at the top in red; rows from a part that failed verification are marked |
| A forged report (someone edits the HTML) | A reviewer trusts an edited file | The report says it is a view, not evidence: evidence is the recording, checked with `verify`. The chain's last record hash is shown for comparison |
| Encrypted recordings | A report leaves readable data behind | Only the summary is automatic: no content and no content hashes; the full report needs the key and an explicit command, is written outside the session folder, with a notice; `--no-report` writes nothing |
| Sharing | Someone sends the full report | Banner on full reports, `--redact` for sharing, redaction tests prove masked values are absent |
| The renderer itself (huge or malformed recording) | Out of memory or a hang | Size caps per body and per report, streaming read of records, fuzz test of `Render` with random records |

OWASP LLM mapping: LLM05 (improper output handling) is the main risk and is covered by the first row.

## Failure modes

- **A blob is missing or unreadable:** the row shows "body not available" and the verify section already lists the missing blob. The report is still written.
- **Verification fails:** the report is written with the problems at the top; exit code 1.
- **Wrong or missing recording key:** no report; the same message as `verify` (names the key needed); exit code 2.
- **A crashed, unsealed session:** the report shows the records up to the end and says the session ended without a closing record, until hardening (weeks 9-10) seals such sessions.
- **Only the recording public key on this machine** (`--encrypt-to`, sidecars): no summary, since the machine cannot read the recording; a notice names the key and where to run `pansophical report`.
- **Exit codes** follow `verify`: 0 intact and clean, 1 failed verification (the report is still written), 2 usage or key problems, 3 intact with warnings.
- **The automatic report fails after a run:** the run's exit code is unchanged (the agent's), a warning is printed with the command to retry. A report is never a reason `record` fails.
- **Disk full when writing:** the partial file is removed, the error names the path.

## API and compatibility

New command `report`. New flags only. The `report` package's API is v0 and may change until Tyrant uses it; it is documented as such. No change to the NOCFort ADR format or to recordings.

## Test plan

- **Unit (Go):** rendering each event type; linking of tool requests, results and the next model call; gaps; verify problems at the top; redaction keeps and masks the right fields; deterministic output (render twice, compare bytes); size caps.
- **Injection:** a recording whose tool results, model output, tool names, MCP descriptions and headers hold HTML, script, attribute breakouts and bidi characters; the report must contain none of them unescaped.
- **Redaction:** every fake secret and every payload string from the test recording is absent from the redacted HTML; hashes and counts are present.
- **Snapshot:** a small fixed session rendered and compared with a golden file.
- **Playwright** (Chromium, network blocked): the page loads with zero requests, no console errors, no CSP violations; expanding a row shows the body; filters work; it works with JavaScript disabled; a 10,000-event session loads in under 2 seconds.
- **Encryption:** after an encrypted `record`, the session folder holds `summary.html` and no `report.html`; every prompt, output, argument, result, fake secret and content hash from the test recording is absent from `summary.html`; `--no-report` writes nothing; `report` without the key exits 2; with the key it writes outside the session folder.
- **Command tests:** exit codes, `--to`, `--redact`, the automatic report for plain sessions, and that a report failure leaves the agent's exit code unchanged.
- **Fuzz:** `FuzzRender` with random records and bodies, added to the Fuzz workflow.
- **Benchmark:** rendering 10,000 events.

## Alternatives considered

- **A single-page app with all data as JSON in the page, rendered by JavaScript.** Faster to filter, but data inside the script context is the riskiest place for untrusted text, and the page would show nothing with scripts off. Rejected for v0.1; server-side HTML is safe by default and fast enough.
- **A local web server (`pansophical report --serve`).** Breaks the no-server rule and the "file you can email" use. Rejected.
- **Encrypting the report (open it with a password in the browser).** Browsers have no ML-KEM, and a password would be weaker than the recording key. Rejected; the explicit command plus `--redact` covers it.
- **Writing the full report automatically for encrypted recordings too.** Simplest first run, but it leaves the content in plaintext next to every encrypted recording. Rejected.
- **No automatic report for encrypted recordings.** Keeps 0008's visible set unchanged, but loses the instant report after a run, which design-partner demos rely on. Rejected in favour of the summary (Vignesh, 4 Dec 2026).
- **System fonts instead of embedding Open Sans.** Smaller file, but BRAND.md says Open Sans everywhere. About 80 KB is acceptable.
- **Putting the renderer in `internal/report`.** Tyrant could not import it. Rejected.

## Rollout and rollback

One PR for the `report` package and command (with the injection, redaction and Playwright tests), then a small PR for the automatic report after a plain run, if the first one goes over the 400-line guideline. No feature flag: the report is a new command and reads recordings only. Rollback is a revert; recordings are unaffected.

## Decisions taken in review (Vignesh, 4 Dec 2026)

1. Encrypted recordings get an automatic summary report, and the full report stays behind the key and an explicit command.
2. The full report for an encrypted recording goes to the current folder by default (PR #11 approved as proposed).
3. Open Sans is embedded.
