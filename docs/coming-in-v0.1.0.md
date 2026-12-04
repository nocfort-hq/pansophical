# Coming in v0.1.0

These are planned for the first release (decision note 0013) and are not built yet.

- **Installers:** the one-line script for macOS, Linux and Windows, Homebrew, Scoop and the container image described in [Install](install.md).
- **`pansophical init`:** makes the signing key (and the recording key with `--encrypt`) if missing, runs `doctor`, and prints the one command to use next. It never overwrites a key and asks no questions.
- **`pansophical status`:** lists what is recording on this machine now: agent, mode, process, listen address, start time, events, size, queue fill, dropped events, and plain or encrypted. `--json` for scripts, `--watch` to refresh every 2 seconds. It never stops or changes a recording. It reads a small counts-only `status.json` that each running recording updates about every 2 seconds.
- **`pansophical sessions --index`:** writes one offline `index.html` in the recordings folder, with a row per recording (date, agent, events, size, intact or broken, encrypted or not) linking to its report or summary. It follows the same safety rules as the report.

Not planned for Pansophical: a console or web server, a view across machines, pause, and export to other systems. Those belong to NOCFort Tyrant.
