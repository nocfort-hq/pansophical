# 0020. Token counts as reported, and the OpenTelemetry conventions version

Status: Accepted
Date: 2026-12-06

## Context

The competitor review of 6 Dec 2026 found that wrong token numbers are among the top complaints about tracing tools: Langfuse counts cached tokens twice, OpenLIT shows estimates as real counts. The maintainer approved P3 (token honesty), D1 (cached and reasoning tokens as separate fields) and D2 (OpenTelemetry conventions version) before the v0.1.0 tag.

Looking at our own code for P3 found a real bug. The provider parsers already return -1 for a count the reply did not carry, but the recorder wrote that -1 into the record, the report headline said "-1 in / -1 out tokens", and the Models table added the -1 into the totals, so a model whose replies carried no usage (an OpenAI stream without `include_usage`, most OpenAI-compatible servers, a cut-off stream) showed a negative or too-low total.

Users: security reviewers and finance people who read the report's numbers; anyone comparing Pansophical's counts with their provider bill.

Non-goals: estimating tokens (we never count them ourselves), normalising providers' conventions into one scheme, cost in money.

## Decision

1. **A count the reply did not carry is left out of the record.** `input_tokens` and `output_tokens` in `pansophical.model_call` are present only when the provider sent them. A reported 0 stays 0. A recording from before this change has `-1`; the report reads any negative as not reported, so old recordings render correctly. This is a change to the body of a record type, not to the NOCFort ADR format, and a reader that expected the field always present must treat it as optional.
2. **Cached, cache-write and reasoning tokens are separate optional fields**: `cached_input_tokens` (OpenAI `prompt_tokens_details.cached_tokens` and `input_tokens_details.cached_tokens`; Anthropic `cache_read_input_tokens`), `cache_write_tokens` (Anthropic `cache_creation_input_tokens`), `reasoning_tokens` (OpenAI `completion_tokens_details.reasoning_tokens` and `output_tokens_details.reasoning_tokens`). They are never added to `input_tokens` or `output_tokens` and never summed with each other, because the providers disagree: OpenAI's input count includes the cached part, Anthropic's excludes cache reads and writes. We record what each one says and show the numbers beside each other.
3. **The report says "not reported".** A call's headline says "tokens not reported" (or "not reported" for the missing half). The Models table adds up only the calls that reported a count; a model with none shows "not reported", a model with some shows "N (K of M calls)". The cached, cache-write and reasoning columns appear only when some model reported them. A footnote says tokens are as reported and that Pansophical does not estimate.
4. **OpenTelemetry mapping** reads `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_creation.input_tokens` and `gen_ai.usage.reasoning.output_tokens` (and the OpenInference equivalents) into the same field names, again never summed.
5. **Conventions version (D2).** A span record carries `schema_url` (the scope's, else the resource's) when the sender set one. `pansophical doctor` prints the schema URLs of the spans it saw and, in a Notes section, lists `gen_ai.*` attribute names it does not know (a list of the names in the conventions as of this release, deprecated ones included). The note never changes the verdict. The attributes are still kept in the span's attribute summary.

## Consequences

- Dashboards or scripts that read `input_tokens` from records must handle a missing field.
- The report page changes for every recording: a footnote under the Models table, and in some cases extra columns. The golden pages were regenerated.
- The list of known `gen_ai.*` names goes out of date as the conventions move. A false note is harmless; the list is updated when the conventions change, and the weekly conformance matrix is the reminder to look.
- Tests: provider parsing of every usage shape (present, absent, null, details with zeros, streams with and without usage), the record (absent, zero and reported cases), the report (never "-1", never "0" for a missing count, partial counts, extra columns only when reported), the OTel mapper and `doctor`.
