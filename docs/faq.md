# FAQ

**Does Pansophical slow my agent down?**
Added latency is measured on every pull request; CI fails above 20 ms at the 99th percentile, and the target on a quiet machine is 5 ms. Writing to disk never holds up a call.

**Can it block a dangerous action?**
No. Pansophical only observes. Blocking, approvals and per-customer rules are what NOCFort Tyrant does; both write the same NOCFort ADR records.

**Does it send my data anywhere?**
No. No telemetry, no update check, no account. The only network traffic is your agent's own calls, forwarded to where they were going.

**Does it see my API keys?**
They pass through the proxy to the provider. They are removed before anything is written, along with other known secret patterns.

**Why are recordings encrypted by default?**
Prompts and replies often hold customer data. Encryption protects copies that leave the machine: backups, shared folders, a lost disk. For real separation, record with only the public key ([Keys and encryption](keys.md)). To mask personal data in what is recorded, see [Redaction](redaction.md).

**Can I pause a recording?**
No, on purpose. A record that can be paused can't be trusted by an auditor. Stop the process to end a recording cleanly, and start again for a new one, so any gap is visible.

**Is there a dashboard or console?**
No. Pansophical is a command-line tool with offline reports. A hosted view across agents, machines and customers is part of NOCFort Tyrant.

**Does it work with LangChain, CrewAI, the OpenAI Agents SDK, Spring AI...?**
Anything that calls OpenAI, Anthropic, an OpenAI-compatible API or Ollama through a client that reads the base URL variables is recorded by the proxy. Frameworks that send OpenTelemetry GenAI traces are recorded from those, including their agents, tools and retrieval steps. `pansophical doctor` tells you which applies.

**Does it work on Windows?**
Yes: macOS, Linux and Windows, on Intel and Arm.

**What about Azure OpenAI, Gemini, Vertex AI and Bedrock?**
Azure OpenAI is recorded by the proxy once you point the client's `azure_endpoint` at it; `pansophical doctor` shows how, and [Supported and tested](compatibility.md) lists what was tried. Gemini, Vertex AI and Bedrock are recorded only from your app's OpenTelemetry traces: the proxy doesn't parse them.

**Which SDKs and versions were tested?**
[Supported and tested](compatibility.md) lists every client, the versions and what was checked.

**Who can check a recording?**
Anyone with your public signing key, using `pansophical verify` or the standalone `nocfort-adr verify`. They need the recording key only to read contents.

**What licence?**
Apache-2.0, for good. It will always work on its own, without any NOCFort account or product.

**How do I report a security problem?**
Privately, through GitHub's private vulnerability reporting on the repository. See [SECURITY.md](../SECURITY.md).
