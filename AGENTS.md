# getmytools agent guide

getmytools is the helper between a working model and a big toolbox: it holds
every tool from every MCP server and hands the model only the few an ask needs
(`get_tool`), learning over time which ones those are. Go 1.24, one module, no
outside dependencies, no build step for the page (`internal/server/page.html`
is embedded). Read [docs/design.md](docs/design.md) first.

| Path | What |
|---|---|
| `cmd/getmytools` | config from `GMT_*` and `servers.json`; `serve`, `stdio`, `pick`, `list` |
| `internal/mcp` | wire types; upstream clients (streamable HTTP, stdio) |
| `internal/toolbox` | the shelf: every upstream tool as `<server>__<tool>`, refresh, call |
| `internal/picker` | the decision model: words (BM25), meaning (embeddings), memory, then a small model; `Words` |
| `internal/memory` | global memory (`memory.json`) and the picks log (`picks.jsonl`) |
| `internal/server` | sessions, the MCP front (HTTP + stdio), `/api`, the page |
| `internal/fakes` | fake MCP servers, a fake model, a made-up house toolbox |
| `demo/` | `go run ./demo`: twenty asks against the fake house, words vs model |

## Rules

- **It adds no powers.** getmytools only hands over tools from servers it was
  given, with the powers of their tokens. A tool that needs a Yes still needs
  it upstream.
- **The caller's allow list is the wall.** `GMT_ALLOW_<NAME>` is checked when
  the model is shown tools, when tools are handed, and again at every call. A
  model never sees or gets a tool outside it.
- **The model picks, code checks.** Only names from the list it was shown, at
  most `GMT_MAX`, no repeats. A bad or empty answer falls back to words.
- **Only handed tools run.** `use_tool` and direct calls work only for tools
  the session holds (or `GMT_ALWAYS`).
- **One key per harness**, at least 16 characters, kept as a hash. A session
  belongs to the caller that started it.
- **Memory is about tools, not chats.** It keeps counts, words and pairs, never
  tool arguments or results. The picks log keeps asks (no arguments).
- Every model call goes through `GMT_MODEL_URL` (Argos), behind the Model
  calls switch (`GMT_MODEL_CALLS=off`).
- Secrets in env vars only; `servers.json` names them (`token_env`).
- New behaviour gets a test (`go test ./...`), the wall especially. Test names:
  `TestPicker_*`, `TestServer_*`, `TestMemory_*`, `TestMCP_*`, `TestToolbox_*`,
  `TestConfig_*`. After changing the picker or its prompt, run `go run ./demo`
  with a real model.
- Run `gofmt -w .` and `go vet ./...` before committing.
