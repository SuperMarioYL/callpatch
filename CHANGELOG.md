# Changelog

All notable changes to CallPatch are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow
[SemVer](https://semver.org/).

## [0.5.0] - 2026-12-19

### Changed

- Version bumped to 0.5.0 in lockstep across the CLI, `VERSION`, README badges
  and website metadata.

### Fixed

- **Valid JSON containing sentinel text passes through untouched.** DeepSeek-V4
  detection fired on any `<｜` byte sequence even when the arguments buffer was
  already valid JSON, so a string value such as
  `{"content":"<｜begin▁of▁sentence｜>"}` had the sentinel deleted and was
  reported as repaired. Detection now fires only for invalid JSON; genuine
  sentinel leaks in broken buffers still repair to the same JSON as before.
- **Trailing backticks inside an unterminated string are preserved.**
  `RestitchFence` treated any trailing backtick run as the Qwen3 closing
  envelope without tracking JSON string state, so a truncation inside an open
  string value ending with a markdown fence lost those bytes and claimed a
  repair. The fence now counts as a closing envelope only when the scan ends
  outside a JSON string; in-string backticks are left for brace balancing to
  close.
- **A mid-stream upstream read failure returns HTTP 502.** `serve` used to
  discard the `io.ReadAll` error on a truncated upstream stream and rewrite
  `Content-Length` to the partial bytes, delivering an incomplete response as a
  clean 200 with no trace. The error now reaches the proxy error handler, which
  logs a `proxy error:` trace and returns 502.
- **Successful repairs are no longer traced when the stream is replayed
  unmodified.** Per-call traces are collected until the delivery decision is
  final; when a later call fails repair and the original upstream bytes are
  replayed, only the failed call and the replay notice are logged.
- **Malformed SSE frames veto synthesis.** A non-empty `data:` line that fails
  JSON unmarshal is recorded; if another call needed repair, `serve` replays
  the original upstream bytes and logs a failure trace naming the frame instead
  of synthesizing a stream that silently omits the malformed frame's tool call.
- **Multi-choice streams with a repaired call are replayed verbatim.** Tool
  calls are reassembled by choice and tool-call index; when more than one choice
  is present, `serve` replays the original upstream bytes instead of
  re-parenting every repaired call to choice 0.
- **`callpatch serve` rejects hostless or opaque `--upstream` URLs** (`http://`,
  `http:foo`, `http:///path`) at startup with the existing `invalid --upstream
  URL` error instead of reporting a serving line and returning 502 for every
  request.

## [0.4.0] - 2026-11-16

### Fixed

- **A code fence inside a string value is no longer mistaken for the Qwen3
  envelope.** `RestitchFence` searched for the first ` ``` ` anywhere in the
  arguments buffer, so a truncated tool call that writes markdown (a fence
  inside the `content` value) was rewritten to the fence body and reported as
  repaired — `{"n":1,"s":"```\n123\n` came back as `123` with `_repaired: true`
  and exit 0. The fence now counts as the envelope only when it sits on a buffer
  boundary (a leading opener or a trailing backtick run), an empty inner text
  leaves the buffer untouched, and a fence-only tail no longer erases the JSON.
- **Truncation at a JSON member boundary is repaired.** `BalanceBraces` closed
  structure but left the partial token truncation creates, so a stream cut after
  a comma, after a colon, or mid-key could not be repaired: `{"a":1,` became
  `{"a":1,}`, `{"a":` became `{"a":}`, `{"a":"x","b` became `{"a":"x","b"}`.
  The pipeline then reported "still invalid JSON after repair", `callpatch
  repair` exited 1 on a repairable stream, and `serve` replayed the broken
  upstream bytes. The incomplete trailing member of the innermost open container
  is now dropped before closing, keeping every complete member and inventing
  nothing.
- **A compressed upstream stream no longer bypasses repair.** The proxy
  forwarded the agent's `Accept-Encoding`, so an upstream that gzipped its
  `text/event-stream` body handed the reassembler opaque bytes: zero tool calls,
  no trace, HTTP 200, and the broken stream replayed untouched. The proxy now
  drops `Accept-Encoding` on the outbound request so the transport negotiates
  and decompresses transparently; repair always sees readable SSE.

## [0.3.0] - 2026-10-14

### Fixed

- **Empty arguments no longer fail repair.** A zero-argument tool call legally
  carries `arguments: ""`, but `json.Valid` rejects the empty buffer, so the
  pipeline reported "still invalid JSON after repair", the CLI exited 1 on a
  valid stream, and the proxy re-synthesized it. Empty (or whitespace-only)
  arguments now pass through untouched.
- **Failed repairs replay the upstream stream verbatim.** When a tool call
  cannot be repaired to valid JSON, the proxy now replays the original bytes
  instead of synthesizing a new stream. Synthesis drops unparseable chunks,
  re-parents every tool call to choice 0 and can fabricate a `finish_reason`;
  an unrepairable stream must reach the client as the upstream sent it. This
  supersedes the v0.2.0 best-effort-synthesis behavior.
- **Escape parity in `BalanceBraces` / `UnescapeQuotes`.** A stream truncated
  right after a *complete* escaped backslash (even trailing run) kept its
  quote-less shape broken: the old byte-inspection fixup dropped one backslash
  of the pair, so the DeepSeek pipeline (which has no unescape step) failed the
  repair and the qwen3 pipeline mangled the value. Both primitives now use
  trailing-run parity: only a dangling (odd) escape is dropped.

### Added

- **Raw control characters inside string values are repaired.** Local CN models
  emit raw newlines/tabs inside string arguments (multiline shell commands,
  code snippets); these are illegal in JSON strings and were unrepairable.
  `BalanceBraces` is string-state aware, so it now escapes raw LF/TAB to
  `\n`/`\t` and drops bare CR framing noise while scanning — valid streams are
  untouched.
- **Release binaries.** A `release` workflow now cross-builds
  linux/darwin/windows amd64+arm64 binaries and attaches them to the GitHub
  release on every `v*` tag (the v0.2.0 release shipped with zero assets).

## [0.2.0] - 2026-09-10

### Fixed

- **Repair claims are now verified.** A tool-call arguments buffer whose repair
  still does not parse as valid JSON (e.g. truncation mid-key) is emitted with
  `"_repaired": false`, a `repair failed:` stderr line, and a non-zero exit —
  v0.1.0 claimed `"_repaired": true` and exit 0 for those buffers.
- **Realistic model IDs resolve the right RepairSpec.** Streams carrying ids
  like `deepseek-ai/DeepSeek-V4` or `Qwen/Qwen3-32B` (what llama.cpp / vLLM
  actually emit) now fuzzy-match the registry instead of silently falling back
  to the qwen3 spec, which left DeepSeek sentinel runs inside the output.
- `callpatch repair a.sse b.sse` now rejects extra positional arguments
  instead of silently ignoring every file after the first.

### Added

- **`callpatch serve`** (the m2 milestone): a live HTTP/SSE reverse proxy —
  `callpatch serve --upstream http://127.0.0.1:8081 --listen :8080` forwards
  requests to a local OpenAI-compatible server and repairs streamed
  tool-call envelopes in-flight, re-emitting clean OpenAI SSE. Streams that
  need no repair are replayed byte-identically; repairs and failures are
  traced to stderr in the `repaired: ...` format.
- CHANGELOG.md and a version-lockstep test (VERSION file, CLI `version`
  output, and `web/site.json` meta.content_version must agree).

## [0.1.0] - 2026-08-12

### Added

- Initial release: `callpatch repair --trace <file.sse>` reassembles recorded
  OpenAI-compatible SSE failure traces and repairs tool-call argument JSON.
- RepairSpec registry with the qwen3 (fence restitch, quote unescape, brace
  balance) and deepseek-v4 (sentinel strip, brace balance) rules.
- Recorded failure-trace fixtures for fence-split, truncation, unbalanced
  braces, and DeepSeek sentinel leaks (`testdata/*.sse`).
