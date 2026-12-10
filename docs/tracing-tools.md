# Pansophical and tracing tools

Tools such as Arize Phoenix and Langfuse (and OpenTelemetry back ends in general) help the people **building** an agent make it better: they collect traces, show them in a web interface, run evaluations and manage prompts. Pansophical does a different job: it gives someone **outside** the team a record of what the agent did, which they can check without trusting the team's word.

| | Tracing and evaluation tools | Pansophical |
| --- | --- | --- |
| Main question | How is my agent performing, and how do I improve it? | What did this agent do, and can I prove it? |
| Who reads the result | The engineers building the agent | A security reviewer, customer, auditor or incident responder |
| Needs a code change | Usually yes: an SDK or instrumentation | No: it reads the calls on the wire (and the traces your framework already sends) |
| What runs | A server, usually with a database and a web interface | One program and local files |
| The record | Rows in a database the operator controls | Signed, hash-chained files; changing one byte makes `verify` fail |
| Lost data | Usually silent | Written down: every dropped copy is a marked gap, and a killed recording says it ended unexpectedly |
| Sensitive content | Held in the service | Encrypted on disk by default; a redacted copy can be shared |
| Evaluations, prompt management, dashboards | Yes | No, and never |

## They work well together

Use both if you want both answers. Pansophical also **reads** the OpenTelemetry GenAI traces that tracing libraries produce (OpenLLMetry, OpenInference, Spring AI and others) and records them into the same signed record, so you do not instrument twice. It does not send traces anywhere, so it does not replace the tool your engineers look at.

## What Pansophical will not become

It will not grow into a tracing platform. Evaluations, prompt versioning, datasets and dashboards are done well elsewhere, and adding them would turn a small, checkable tool into a large one. See [What stays free](what-stays-free.md) for the line between Pansophical and NOCFort's other products.

## Numbers and honesty

Token counts are as the provider reported them: a reply without usage shows "not reported", never 0 and never an estimate, and cached and reasoning tokens are shown apart instead of added into the input and output counts ([decision note 0020](decisions/0020-token-honesty.md)). If a tool's numbers and the report's differ, check which of those two choices it made.
