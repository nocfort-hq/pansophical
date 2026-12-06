# 0019. Security self-review and open-source scanners

Status: Accepted
Date: 2026-12-06

## Context

P5 of the test-gap plan (6 Dec 2026): before any outside trial or release, review Pansophical's own security with open-source tools and a written self-review, and fix what that finds. No paid review for now (maintainer, 6 Dec 2026). An outside review through an open-source security programme (OSTIF, Alpha-Omega) is the step after this one, and only once this review is clean and the maintainer agrees to apply.

Users: a security team at a customer or an agent company that must decide whether it may run a tool that sees every model call and tool call; the maintainer, who must be able to show what was checked.

Non-goals: a penetration test of anyone's deployment; a formal ASVS certification; reviewing the code of Tyrant.

## Decision

1. **Review against OWASP ASVS 4.0.3 level 2**, chapter by chapter, as a table below. Pansophical is a local command-line tool and a loopback proxy, with no accounts, sessions or database, so chapters about those are marked not applicable with the reason.
2. **Add two scanners** to CI in `.github/workflows/security.yml`: OSV-Scanner (every dependency file, including the Python and Java conformance fixtures that `govulncheck` cannot see) and Semgrep community rules for Go, GitHub Actions and Dockerfiles. Both run on pull requests that touch code, workflows or fixtures, on pushes to main and weekly. They sit beside `govulncheck`, `gosec` (in golangci-lint), CodeQL, gitleaks, go-licenses and OpenSSF Scorecard, which already ran.
3. **Write tests for the hostile cases the review turned up** (`cmd/pansophical/security_test.go`) and fix what they found.

### Finding and fix

**The proxy forwarded dot segments.** A client could send `GET /v1/../admin`; the proxy passed the path on unchanged, so an upstream that tidies paths served `/admin` outside the configured prefix (for an MCP upstream with a path, such as `https://host/tenant-a/mcp`, another path on the same host). The host never changed, only a local client could do it, and the proxy adds no credentials of its own, so the impact is low. It is still outside what the operator configured. The proxy now answers 400 to any path with a `.` or `..` segment, however written (`%2e%2e`, `..%2f`). `TestProxyStaysInsideUpstream` fails without the fix.

### Checked, no change needed

- **A part that is a link to another file.** `verify` and `report` did not read through it (the test puts a marker in the target and looks for it in all output).
- **A part that is one 256 MiB line.** `verify` finishes and allocates under 512 MiB.
- **Absolute-form request targets** (`GET http://evil.example/x`) and `//host/path`: the request goes to the configured upstream host only.

### ASVS level 2 self-review

| Chapter | Result |
| --- | --- |
| V1 Architecture | Threat model in notes 0003 and 0010: the recorder never blocks the agent, never alters a request, never holds provider keys. |
| V2 Authentication, V3 Sessions, V4 Access control | Not applicable: no accounts or sessions. The MCP HTTP mode puts a random secret in the URL path; the proxy listens on loopback by default and warns loudly on any other address. |
| V5 Validation | Request paths (above); provider bodies are parsed leniently and never trusted to decide anything; fuzz targets for parse, canonical form, map, render, verify, decrypt and recorder run in CI. |
| V6 Cryptography | Hybrid Ed25519 plus ML-DSA-87 signatures; ML-KEM-1024 with P-384 for recording encryption; keys written with mode 0600, atomically (note 0018); no home-made primitives. |
| V7 Logging | Headers named in `internal/scrub` (authorization, API-key headers) never reach a recording or the terminal; a CI check proves keys never reach disk. |
| V8 Data protection | Recordings are encrypted by default; `--redact` is all-or-nothing and its limits are in the docs (field-level masking belongs to Tyrant). |
| V9 Communications | Provider calls use Go's TLS defaults (hybrid post-quantum key exchange where the provider offers it); no `InsecureSkipVerify` anywhere in the code. |
| V10 Malicious code | Actions pinned by commit hash; `permissions: {}` at workflow level; releases signed and checksummed; OSV-Scanner, `govulncheck` and licence checks in CI. |
| V12 Files | Recording folders are opened through `os.Root`; part names are generated, never taken from input; the link test above. |
| V13 API | The proxy is a transparent relay; only the path rule above was needed. |
| V14 Configuration | The image is distroless, non-root, with no shell; the installer checks SHA-256 and, where cosign exists, the signature. |

### Accepted risks, written down

- **DNS rebinding against the loopback proxy.** A web page could make a browser send requests to `127.0.0.1:7080`. The proxy holds no credentials, so the page would need the agent's provider key, which a browser cannot add. The worst case is extra entries in the recording. We do not check the `Host` header because it would break agents that reach the proxy by container or service name.
- **Hard kill loses queued copies silently** (note 0018, documented).

## Consequences

- Two scanner jobs can go red when a new advisory appears with no code change. The weekly run exists to find that early; the fix is to bump the dependency or, for a finding that does not apply, to record why in a `nosemgrep` comment or an OSV ignore with a reason.
- The scanners could not be run in the development environment (it has no route to their rule and advisory servers), so the first findings, if any, show up in this pull request's CI and are fixed there.
- Next, once this is merged and clean: prepare the outside-review application (scope, threat model, this table). Applying is the maintainer's call.
