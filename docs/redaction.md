# Redaction

Pansophical always removes credentials before anything is written: authentication headers, API keys, bearer tokens, JWTs, cloud and GitHub and Slack tokens and private key blocks become `[REDACTED:<kind>]` ([Record](record.md)). Prompts and replies are otherwise kept in full, encrypted on disk, because seeing them is the point.

If prompts and replies can hold personal data, you can mask more. Everything below is **off by default**, applies to what the agent and the model said (request and response bodies, MCP messages, OpenTelemetry spans), and happens **before** a record is hashed, signed or encrypted, so masked text never reaches the recording and `verify` still passes.

## Built-in kinds

```sh
pansophical record --redact-pii email,card -- python agent.py
pansophical record --redact-pii all -- python agent.py
```

| Kind | Masks | Shown as |
|---|---|---|
| `email` | e-mail addresses | `[REDACTED:email]` |
| `card` | 13 to 19 digit card numbers that pass the Luhn check | `[REDACTED:credit_card]` |
| `iban` | IBANs whose check digits are right | `[REDACTED:iban]` |
| `ssn` | US social security numbers (not the ranges never issued) | `[REDACTED:ssn]` |
| `phone` | international (`+1 415 555 2671`) and US (`(415) 555-2671`, `415-555-2671`) numbers | `[REDACTED:phone]` |
| `ip` | IPv4 addresses | `[REDACTED:ip_address]` |

`--redact-pii` is accepted by `record`, `proxy` and `mcp`. `$PANSOPHICAL_REDACT_PII` sets it without a flag. Cards, IBANs and SSNs are checked, so an order number or a date is left alone.

## Your own patterns and fields

Put them in a YAML file and name it with `--redact-config FILE` (or `$PANSOPHICAL_REDACT_CONFIG`):

```yaml
pii: [email, card]            # same as --redact-pii
patterns:                     # your own regular expressions (Go RE2 syntax)
  - name: employee_id         # shows as [REDACTED:employee_id]
    regex: 'EMP-\d{6}'
  - name: mrn
    regex: '\bMRN:? ?\d{7}\b'
fields: [patient_name, dob]   # JSON keys whose value is always masked
```

- `name` is lower-case letters, digits and `_`. A pattern that matches the empty text is refused, because it would mask everything.
- `fields` masks the value of a JSON key wherever it appears, whatever its case, including JSON inside a JSON string (a model's tool-call `arguments`). It masks strings, numbers, booleans and null; for an object or array value, name the keys inside it. The value is shown as `"[REDACTED:field]"`.
- A misspelled key, a bad regular expression or an unknown kind stops the command with an error, so a typo never turns redaction off quietly.

On start, Pansophical prints `redacting also: ...` with what is on.

## Model-based detection (a detector service)

Patterns cannot find a name or an address written in free text. For that, Pansophical can ask a **detector**: a small HTTP service on your machine that runs a model and says which parts of a text are personal data. Pansophical does not ship a model, so the binary stays small and static, and nothing is downloaded unless you start a detector yourself.

```sh
pip install gliner
python3 docs/examples/gliner-detector.py        # GLiNER-PII, Apache-2.0, about 200 MB, listens on 127.0.0.1:8787
pansophical record --redact-model http://127.0.0.1:8787 -- python agent.py
```

`docs/examples/gliner-detector.py` runs [GLiNER-PII](https://huggingface.co/knowledgator/gliner-pii-base-v1.0). It is an example: any service that speaks this protocol works.

| Flag | Meaning |
|---|---|
| `--redact-model URL` | The detector (also `$PANSOPHICAL_REDACT_MODEL`, or `model: {url: ...}` in the config file) |
| `--redact-model-labels a,b` | Mask only these labels (default: every label the detector returns) |
| `--redact-model-sha256 HASH` | Refuse to start unless the detector reports this model hash |
| `--redact-model-remote` | Allow a detector that is not on this machine |

**The protocol.**

```text
GET  {url}/info    -> {"name": "...", "version": "...", "sha256": "..."}
POST {url}/detect  {"text": "..."} -> {"entities": [{"start": 3, "end": 15, "label": "person"}]}
```

`start` and `end` count characters (code points), `end` excluded. A label becomes `[REDACTED:<label>]`. The model sees the raw recorded payload, JSON and all, in pieces of up to 8000 bytes. A name that straddles a cut can be missed.

**What Pansophical guarantees around it.**
- **The text stays on this machine.** The detector must be on a loopback address unless you pass `--redact-model-remote`, because the text sent to it is the data being protected.
- **It fails closed.** If the detector is unreachable at start, the command stops. If it fails during a run, the affected content is replaced by `[REDACTED:detector_error]` and a warning is printed, never recorded unmasked.
- **The recording says which model masked it.** The start record carries `redaction`, for example `model knowledgator/gliner-pii-base-v1.0 gliner sha256:...`. With `--redact-model-sha256` Pansophical refuses a detector whose model differs. Without a hash it warns that the model cannot be checked.
- **Verification is unaffected.** Masking happens before records are hashed and signed. Masking by a model is not reproducible, so it is not part of what `verify` checks; the recorded text is what was signed.

**Limits.** A model misses some personal data and flags some that is not; GLiNER-PII's own benchmark reports about 81% F1 on synthetic data, and that is not a guarantee on yours. It adds latency to every recorded payload, off the agent's request path. Treat it as one more layer, not a guarantee.

## What this does not do

Patterns and fields are matching, not understanding. They will not find a name, an address or a diagnosis written in free text; a detector model can, but not reliably. It is best-effort: do not treat it as a guarantee that no personal data is recorded. For data you cannot let into a recording at all, keep it out of the prompt, or share only `--redact` reports ([Reports](report.md)).

Turning every kind on scans each payload several times, about 10 MB/s in our benchmark. Recording happens off the request path, but a very busy recorder may need a larger `--queue-size`.

IP addresses and e-mail addresses in Pansophical's own messages and URLs (for example an upstream host in an error) are not masked; only recorded content is.
