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

## What this does not do

This is pattern matching, not understanding. It will not find a name, an address or a diagnosis written in free text, and a pattern misses what it does not describe. It is best-effort: do not treat it as a guarantee that no personal data is recorded. For data you cannot let into a recording at all, keep it out of the prompt, or share only `--redact` reports ([Reports](report.md)).

Turning every kind on scans each payload several times, about 10 MB/s in our benchmark. Recording happens off the request path, but a very busy recorder may need a larger `--queue-size`.

IP addresses and e-mail addresses in Pansophical's own messages and URLs (for example an upstream host in an error) are not masked; only recorded content is.
