# What stays free

Pansophical is open source under the [Apache License 2.0](../LICENSE). These promises hold for every release, and a change to any of them would be announced in a decision note first and could only apply to code written after the announcement.

- **No usage limits.** No cap on calls, sessions, recordings, agents, machines or users, and no feature that stops working after a trial.
- **No account.** Nothing needs a NOCFort account, licence key or login, now or later.
- **No phone-home.** No telemetry, no update check, no network traffic other than your agent's own calls (the install scripts download only the release you ask for).
- **Nothing is moved out.** What is in a Pansophical release stays in Pansophical under Apache-2.0. It will not later be removed from the open-source tool and offered only inside a paid product.
- **The record format stays open.** The [NOCFort ADR format](nocfort-adr.md) and its verifier are open source, so anyone can check a recording without NOCFort's software.
- **It works on its own.** Pansophical never requires any other NOCFort product to run.

## What the paid products add

NOCFort Tyrant (not released yet) is a separate product for companies that need more than a recorder: enforcing rules and approvals before an action happens, a hosted view across agents, machines and customers, and the capture methods that need a server. Tyrant writes the same record format, so a recording made by Pansophical can be read next to Tyrant's.

Pansophical itself stays a command-line tool that records, reports and verifies. It does not have, and will not get, a console, a dashboard, a pause button, evaluations or prompt management. See [Pansophical and tracing tools](tracing-tools.md).

## The maintenance promise

New issues get a first reply within a week. Bugs that lose or corrupt a recording come first. If we cannot do something, we say why and close it, rather than leave it open. Details are in [CONTRIBUTING](../CONTRIBUTING.md).
