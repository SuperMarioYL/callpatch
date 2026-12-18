**English** | [简体中文](README.md)

<picture>
  <source media="(max-width: 640px) and (prefers-color-scheme: dark)" srcset="assets/presentation/hero-mobile-dark.svg">
  <source media="(max-width: 640px)" srcset="assets/presentation/hero-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="assets/presentation/hero-dark.svg">
  <img src="assets/presentation/hero-light.svg" width="1000" alt="Reassemble tool-call arguments from saved SSE traces, repair JSON with model-specific rules, and inspect the repair trace.">
</picture>

**Reassemble tool-call arguments from saved SSE traces, repair JSON with model-specific rules, and inspect the repair trace.**

`v0.5.0` · `Go 1.24+` · [MIT](LICENSE)

[Website](https://callpatch.lei6393.com) · [Demo record](docs/demo-results.json)

## Why use it

Streamed tool arguments may contain fences or sentinels, or lack closing characters. CallPatch reads a saved SSE stream, reassembles calls by index, and applies bounded deterministic repairs. The result is inspectable JSON; callers still judge whether the repaired meaning is correct.

## Architecture

<picture>
  <source media="(max-width: 640px) and (prefers-color-scheme: dark)" srcset="assets/presentation/architecture-mobile-dark.svg">
  <source media="(max-width: 640px)" srcset="assets/presentation/architecture-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="assets/presentation/architecture-dark.svg">
  <img src="assets/presentation/architecture-light.svg" width="1000" alt="internal/proxy/sse.go reassembles deltas, internal/spec selects a RepairSpec, and internal/repair handles fences, quotes, sentinels and braces. The repair subcommand writes repaired envelopes to stdout; the serve subcommand applies the same repair inside a local reverse proxy.">
</picture>

internal/proxy/sse.go reassembles deltas, internal/spec selects a RepairSpec, and internal/repair handles fences, quotes, sentinels and braces. The `repair` subcommand writes repaired envelopes to stdout; the `serve` subcommand applies the same repair inside a local reverse proxy.

The rule registry is in [internal/spec](internal/spec/), with the pipeline in [pipeline.go](internal/repair/pipeline.go). Already valid JSON takes the unchanged-return path.

## Install

Requires Go 1.24+. The demo uses go run; initial building may fetch dependencies. The repair itself reads local files only. The release workflow cross-builds linux/darwin/windows amd64+arm64 binaries with SHA-256 checksums for each `v*` tag.

```bash
git clone https://github.com/SuperMarioYL/callpatch.git
cd callpatch
go build -o callpatch ./cmd/callpatch
```

## Quickstart

The run repairs the supplied Qwen3 and DeepSeek SSE examples. It demonstrates argument JSON generation for these inputs, not exact recovery of original intent or live proxy operation.

```bash
go run ./cmd/callpatch repair --trace testdata/qwen3-broken.sse
go run ./cmd/callpatch repair --trace --model deepseek-v4 testdata/deepseek-broken.sse
```

Inputs are in [testdata](testdata/), with commands in [examples/presentation_demo.sh](examples/presentation_demo.sh).

## Usage

`repair [--trace] [--model NAME] FILE.sse` is the offline command. --trace is a boolean switch and the file is positional; --model overrides the stream model. function.arguments remains a JSON-containing string and needs parsing by consumers. Arguments that are still invalid JSON after repair are emitted with `"_repaired": false`, a `repair failed:` stderr line, and a non-zero exit — the tool never claims a repair it cannot verify.

Deterministic repair covers: stripping a leading/trailing code fence and sentinel runs, dangling escapes and escape parity, closing unbalanced brackets, escaping raw newlines/tabs inside string values, and truncation that lands at a comma, colon or partial key — that last shape drops only the incomplete trailing member and keeps every complete field, never inventing a value. Arguments that are already valid JSON pass through unchanged, even when a string value contains sentinel text; that is not counted as a repair.

`serve --upstream URL [--listen :8080] [--model NAME]` is the live proxy command added in v0.2:

```bash
llama-server -m Qwen3-... --port 8081
callpatch serve --upstream http://127.0.0.1:8081 --listen :8080
# point the agent's OPENAI_BASE_URL at http://127.0.0.1:8080
```

The proxy works only on streamed /v1/chat/completions responses: the SSE body is buffered and reassembled, run through the same repair pipeline, re-synthesized as a clean OpenAI chunk stream when a repair fired, and replayed byte-identically when nothing needed repair. `repaired: ...` traces go to stderr. Non-chat requests (e.g. /v1/models) are forwarded verbatim. If the upstream compresses its response, the proxy obtains the uncompressed stream before repairing, so `Accept-Encoding` can never make repair silently do nothing. Buffering means the first byte waits for the upstream stream to end — truncation is only decidable at end-of-stream, which is the semantic trade-off of repair.

An upstream read failure mid-stream (for example a connection cut short) is traced as `proxy error:` and returned as HTTP 502 rather than delivered as a complete 200. If the stream contains an unparseable SSE frame, more than one choice, or any call whose repair fails, the proxy vetoes synthesis and replays the original upstream bytes verbatim, explaining why on stderr — it does not drop or re-attribute a tool call, and does not log `repaired ... ok` for a repair it did not deliver. `--upstream` must be an http/https URL with a host; hostless forms such as `http://` fail at startup.

## Recorded demo

<picture>
  <source media="(max-width: 640px) and (prefers-color-scheme: dark)" srcset="assets/presentation/process-mobile-dark.svg">
  <source media="(max-width: 640px)" srcset="assets/presentation/process-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="assets/presentation/process-dark.svg">
  <img src="assets/presentation/process-light.svg" width="1000" alt="The run repairs the supplied Qwen3 and DeepSeek SSE examples. It demonstrates argument JSON generation for these inputs, not exact recovery of original intent or live proxy operation.">
</picture>

### Qwen3 fenced trace

Recover parseable arguments from the saved Qwen3 input.

```text
$ go run ./cmd/callpatch repair --trace testdata/qwen3-broken.sse
{
  "_repaired": true,
  "function": {
    "arguments": "{\"city\":\"北京\",\"unit\":\"celsius\"}",
    "name": "get_weather"
  },
  "id": "call_01",
  "index": 0,
  "type": "function"
}
```

### DeepSeek sentinel trace

Apply the explicitly selected DeepSeek rules to the second input.

```text
$ go run ./cmd/callpatch repair --trace --model deepseek-v4 testdata/deepseek-broken.sse
{
  "_repaired": true,
  "function": {
    "arguments": "{\"query\":\"vllm 工具调用\",\"top_k\":3}",
    "name": "search_web"
  },
  "id": "call_04",
  "index": 0,
  "type": "function"
}
```

## Capabilities and integration

<picture>
  <source media="(max-width: 640px) and (prefers-color-scheme: dark)" srcset="assets/presentation/integrations-mobile-dark.svg">
  <source media="(max-width: 640px)" srcset="assets/presentation/integrations-mobile-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="assets/presentation/integrations-dark.svg">
  <img src="assets/presentation/integrations-light.svg" width="1000" alt="CallPatch consumes recorded failure traces and produces argument envelopes for inspection. It does not execute tools, complete an agent task or guarantee arbitrary backend compatibility.">
</picture>

CallPatch consumes recorded failure traces and produces argument envelopes for inspection. It does not execute tools, complete an agent task or guarantee arbitrary backend compatibility.



## Configuration

Rules follow the stream model by default: the model name is matched exactly first, then case-insensitively as a substring (real server ids like `deepseek-ai/DeepSeek-V4` or `Qwen/Qwen3-32B` resolve their spec). Empty or unknown names fall back to qwen3, with a stderr notice for unknown models. There is no authentication, TLS or runtime configuration file. --trace lists declared model strategies and input/output byte counts, not proof that every strategy changed bytes.

## Roadmap and scope

Offline repair, the live serve proxy, Qwen3/DeepSeek rules and fixtures are implemented. More model rules (GLM/Intern, ...) remain future work.

- Reconstructed arguments need caller review; valid JSON does not imply a correct operation.
- The serve repair path is verified under httptest integration tests; an end-to-end demo against a real llama.cpp session has not been recorded. Validate with your own traces before pointing an agent at it.
- Unknown models fall back to Qwen3 rules; inspect stderr.

[Terminal recording](assets/demo.gif) · [Recording script](docs/demo.tape)

## License

[MIT](LICENSE)
