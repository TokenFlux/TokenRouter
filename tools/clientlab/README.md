# Client laboratory (T6)

These pinned CLI coding agents connect to the in-process TokenRouter gateway across the T6 scenario suites in `backend/internal/app/client_lab*_scenario_test.go`. The suite exercises real client request builders, SSE decoders, WebSocket transports, MCP stdio integration, and tool execution loops against scripted fake upstreams or live provider proxies without external databases.

Pinned packages in `package.json`:

- `@openai/codex` `0.172.0` (OpenAI Responses client)
- `@anthropic-ai/claude-code` `2.1.333` (Anthropic Messages client, tested in `--bare` and default modes)
- `@earendil-works/pi-coding-agent` `1.7.0` (`openai-completions`, `openai-responses`, `anthropic-messages`, and `google-generative-ai` modes)
- `@deepseek-ai/dsh` `0.2.2-rc.5` (DeepSeek Harness, Anthropic Messages client via `llm-deepseek`)

Configuration templates live under `templates/codex/`, `templates/claude-code/`, `templates/pi/`, and `templates/dsh/`. Local test helpers live under `scripts/` (including `scripts/mock_mcp_server.mjs`, a zero-dependency Node.js stdio MCP server used for >64-byte tool-name truncation and deferred `ToolSearch` / `tool_reference` round-trips). Each test renders its config into `t.TempDir()` with isolated home, config, and working directories.

## Scripted mode

Install the locked client binaries once, then run the T6 scenarios from the repository root:

```sh
cd tools/clientlab && npm ci
TOKENROUTER_CLIENTLAB=1 go -C backend test ./internal/app -run '^TestClientLab' -count=1 -timeout 30m -v
```

Scripted T6 subtests run in parallel behind a bounded subprocess semaphore. Set `TOKENROUTER_CLIENTLAB_CONCURRENCY` (1 to 8; defaults to `min(max(GOMAXPROCS, 2), 4)`) to tune parallel CLI subprocesses. `record` and `live` modes remain serialized.

The scripted suites cover all 64 `[route_table]` rows plus the 5 Stage 5 `[off_table]` rows across four scenario groups:

- Core route and protocol matrix (`client_lab_scenario_test.go`): native and IR conversion routes, Stage 2/3/5/7 matrices, and config/template guards.
- Agent workflows (`client_lab_agent_workflows_scenario_test.go`): multi-turn tool chains, session resume, tool error recovery, split commentary-plus-tool turns, interleaved parallel deltas, Responses and Gemini stream quirks, >64-byte MCP tool names, Claude `ToolSearch` / `tool_reference`, multimodal images, structured output schemas, and UTF-8 edge payloads.
- Reasoning, cache, and recovery (`client_lab_reasoning_cache_scenario_test.go`): `redacted_thinking`, empty-summary encrypted reasoning, text-attached Gemini `thoughtSignature`, multi-effort and model-capability matrices, same-protocol cross-account `ProviderID` switching, HTTP 400 signature/ciphertext recovery retries, and cache TTL `UsageLog` plus `ProtocolConversion` diagnostics.
- Transport, faults, and platforms (`client_lab_transport_faults_scenario_test.go`, `client_lab_platforms_scenario_test.go`): upstream 4xx/5xx error envelopes, `max_tokens`/`refusal` finish reasons, pre-semantic and keepalive-committed SSE errors, client disconnect/cancel health isolation, Claude `--output-format json`, extended Codex WebSocket bridge scenarios, Antigravity OAuth (Claude and Gemini), Qoder COSY (including XML/JSON/DSML text-tool decoding), and extended cloud/OAuth platform checks (Bedrock EventStream, Vertex Claude, Anthropic/OpenAI/Gemini OAuth, Kimi, Zhipu).

Ordinary `go test ./...` runs skip subprocess execution when `TOKENROUTER_CLIENTLAB` is unset, while still running template, output-parser, route-matrix, and safety-gate unit tests.

## Record client corpus

Set `TOKENROUTER_CLIENTLAB_MODE=record` to write raw client request captures into `backend/internal/protocol/testkit/testdata/corpus/_incoming/`, then sanitize and verify them with `cmd/corpus`:

```sh
TOKENROUTER_CLIENTLAB=1 TOKENROUTER_CLIENTLAB_MODE=record go -C backend test ./internal/app -run '^TestClientLab' -count=1 -v
go -C backend run ./internal/protocol/testkit/cmd/corpus import ./internal/protocol/testkit/testdata/corpus/_incoming
go -C backend run ./internal/protocol/testkit/cmd/corpus verify ./internal/protocol/testkit/testdata/corpus
```

`_incoming/` is ignored by Git so unsanitized captures stay out of `git status` and pre-push checks.

## Live canary container

Live mode (`TOKENROUTER_CLIENTLAB_MODE=live`) forwards requests through `mockupstream`'s `proxy-record` mode to real providers. Because a real model chooses the shell commands executed by each CLI agent, the test refuses to start unless `TOKENROUTER_CLIENTLAB_CONTAINER=1` is present. Only `Dockerfile` sets that variable in its entrypoint.

Build and run a disposable container when running live canaries:

```sh
docker build -f tools/clientlab/Dockerfile -t tokenrouter-clientlab .
docker run --rm \
  -e TOKENROUTER_CLIENTLAB_MODE=live \
  -e TOKENROUTER_CLIENTLAB_LIVE_OPENAI_BASE_URL \
  -e TOKENROUTER_CLIENTLAB_LIVE_OPENAI_API_KEY \
  -e TOKENROUTER_CLIENTLAB_LIVE_ANTHROPIC_BASE_URL \
  -e TOKENROUTER_CLIENTLAB_LIVE_ANTHROPIC_API_KEY \
  -e TOKENROUTER_CLIENTLAB_LIVE_GEMINI_BASE_URL \
  -e TOKENROUTER_CLIENTLAB_LIVE_GEMINI_API_KEY \
  -e TOKENROUTER_CLIENTLAB_LIVE_GROK_BASE_URL \
  -e TOKENROUTER_CLIENTLAB_LIVE_GROK_API_KEY \
  -e TOKENROUTER_CLIENTLAB_LIVE_DEEPSEEK_BASE_URL \
  -e TOKENROUTER_CLIENTLAB_LIVE_DEEPSEEK_API_KEY \
  tokenrouter-clientlab
```

Each family also accepts an optional `TOKENROUTER_CLIENTLAB_LIVE_<PROVIDER>_MODEL` (`OPENAI`, `ANTHROPIC`, `GEMINI`, `GROK`, `DEEPSEEK`) override when testing a specific upstream model ID. Upstream API keys stay on the proxy side and are not passed to the CLI agent subprocesses, which always authenticate to the local gateway with a synthetic lab key.
