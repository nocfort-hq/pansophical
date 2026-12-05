# Trying Pansophical: the outside trial

Thank you for trying Pansophical on your own agents. This page says what we ask, how to tell us what happened, and how to keep your data safe while you do.

## What we ask, over one week

1. Install it with the one-line command ([Install](install.md)), and note the time you start.
2. Run `pansophical init -- <your agent's start command>`. Note the time.
3. Record at least one real run: `pansophical record -- <your agent's start command>`. For a service, use the [sidecar](sidecar.md) set-up.
4. Open the report: `pansophical report --open <name>`.
5. File one [trial report](https://github.com/nocfort-hq/pansophical/issues/new?template=trial-report.yml). It takes about five minutes.
6. Join a 20-minute call at the end of the week, if you can.

If something your agent did is missing from the recording, also file a [coverage gap](https://github.com/nocfort-hq/pansophical/issues/new?template=coverage-gap.yml). `pansophical doctor -- <command>` usually says why.

## Keep your data with you

Recordings and full reports hold your prompts, replies and tool data. **Never attach a recording or a full report to an issue, an email or a chat.**

If you want to show us something, make a redacted copy:

```sh
pansophical report --redact --to shareable.html <name>
```

A redacted report replaces every prompt, reply and argument with its SHA-256 hash and length. It still shows model names, tool names, counts, timings and the verify result. Look through it before you send it.

Pansophical never sends anything anywhere: there is no telemetry and no update check. We only learn what you tell us.

## What happens with your report

We sort each thing you missed or found confusing into "fix in Pansophical", "belongs in NOCFort Tyrant" or "won't do", and reply on the issue. A bug that loses or corrupts a record, or stops the install, is fixed first and ships as a patch release.

## Questions

Ask in [GitHub Discussions](https://github.com/nocfort-hq/pansophical/discussions). Report security problems privately ([SECURITY.md](../SECURITY.md)).
