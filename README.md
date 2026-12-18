# getmytools

A helper that stands between a working model and a big toolbox. The house
stack has about a hundred MCP tools; one ask needs maybe three. getmytools
holds all of them and gives the model only three of its own:

- **`get_tool`**: "say what you want to do, and on what". A small decision
  model reads the whole toolbox and hands over the one to three tools that
  fit, like a kid passing the right socket wrench.
- **`use_tool`**: call a handed tool by name, for harnesses that don't
  refresh their tool list mid-chat.
- **`put_back`**: give tools back when done.

It learns as it goes. In a chat, it remembers earlier asks and what the chat
holds. Across chats (global memory), it learns which words led to which
tools, which tools get handed over and never used, which go together, and
each harness's starter kit: the tools it uses in most chats come up front.

```text
working model ──get_tool("why did plex stop")──▶ getmytools ──▶ decision model (Argos)
       ▲                                            │   holds every tool from
       └────── titan__read_logs (+ schema) ◀─────────┘   radio, workshop, A.U.T.O, HA …
```

## Does it work?

Twenty plain-words asks against a made-up house of 99 tools (`go run ./demo`,
2026-12-15, models on OpenRouter as a stand-in for Argos):

| How it picks | First time | Same needs, new words, after one round of use |
|---|---|---|
| Words only (BM25) | 6/20 | 10/20 |
| Words + meaning (bge-base embeddings) | 10/20 | 15/20 |
| Model, shown only the 12 closest by words | 7/20 | 12-13/20 |
| **Model sees the whole toolbox** (Gemma 4 26B-A4B) | **19/20** | **20/20** |
| **Model sees the whole toolbox** (Qwen 4 35B-A3B) | **20/20** | **20/20** |

It handed over 1.1 tools per ask, and each ask took 0.7 to 1.2 s through
OpenRouter. When memory already knows an ask well, it skips the model. So the
middle man works best when it sees every tool, which is the default up to 400
tools (`GMT_FULL`).

On Wizard's real toolbox (303 tools from nine apps, 2026-12-18), on asks the
prompt was never tuned on: Gemma 4 26B-A4B 97%, gpt-oss-20b 93%, Gemma 3 12B
88%. See [docs/house-test.md](docs/house-test.md).

Others have done this too: Anthropic's Tool Search Tool, the MCP-Zero and
RAG-MCP papers, and gateways like mcp-tool-gate. They use word or embedding
search; getmytools adds a model that picks, and memory that learns. See
[docs/design.md](docs/design.md).

## Run it

```bash
cp .env.example .env              # keys, model, allow lists
cp servers.example.json data/servers.json   # your MCP servers (into the volume)
docker compose up -d --build
```

Page: `http://<server>:8185` (what it learned, and a box to try an ask).
MCP: `/mcp` (streamable HTTP). API: `/api`. Or as a local command:
`getmytools stdio`. Hook-up for Hermes Studio, Studio-cli and Claude Code:
[docs/harnesses.md](docs/harnesses.md).

```bash
getmytools list                    # the toolbox
getmytools pick "read the plex logs"   # what an ask would get (hands nothing over)
```

## Settings

| Env | Default | What |
|---|---|---|
| `GMT_ADDR` | `:8185` | where `serve` listens |
| `GMT_DATA` | `/data` | memory (`memory.json`) and the picks log (`picks.jsonl`) |
| `GMT_SERVERS` | `/data/servers.json` | the upstream MCP servers (see `servers.example.json`) |
| `GMT_KEY_<NAME>` | | one key per harness (16+ characters) |
| `GMT_ALLOW_<NAME>` | `*` | what that harness may be handed: globs on `server__tool` |
| `GMT_ADMIN` | | callers that may wipe memory and see every caller's stats |
| `GMT_MODEL_URL`, `GMT_MODEL`, `GMT_MODEL_KEY` | | the decision model (OpenAI-compatible; Argos) |
| `GMT_MODEL_PRIORITY` | `high` | `X-Argos-Priority`: a chat is waiting on the pick |
| `GMT_MODEL_EFFORT` | | `reasoning_effort` for thinking models (`low` for gpt-oss) |
| `GMT_CHECK` | `on` | second look: the model checks its pick against the tools next to it (one more call) |
| `GMT_NOTES` | | a line about the house for the decision model (which machine is which) |
| `GMT_EMBED_MODEL`, `GMT_EMBED_URL` | | optional embeddings for meaning search |
| `GMT_MODEL_CALLS` | `on` | `off` = words and memory only, no model calls |
| `GMT_MAX` | `3` | most tools per ask |
| `GMT_FULL` | `400` | the model sees the whole toolbox up to this many tools; past it, the `GMT_SHORT` closest (0 = never) |
| `GMT_SHORT` | `12` | short list size past `GMT_FULL` |
| `GMT_HELD` | `12` | most tools a chat holds; the one used longest ago goes back first |
| `GMT_ALWAYS` | | tools every chat holds from the start (globs) |
| `GMT_FAST` | `4` | learned uses after which memory answers an ask alone (0 = always ask the model) |
| `GMT_KIT`, `GMT_KIT_AFTER`, `GMT_KIT_SHARE` | `on`, `5`, `0.5` | starter kit: after 5 chats, tools used in half of them come up front |
| `GMT_IDLE` | `2h` | a quiet chat ends; tools it never used teach memory |
| `GMT_REFRESH` | `10m` | how often the toolbox is re-read |
| `GMT_CALLER` | `local` | caller name for `stdio` |

## Limits

- A stdio upstream must be a program inside the image. Prefer servers that
  speak HTTP.
- The decision model sees tool names and one line each. Tools with empty or
  vague descriptions get picked badly. Fix the description upstream.
- Tested with fakes and real models on OpenRouter only. Not tested yet: Argos
  models, the real house servers, Hermes, Claude Code.

PolyForm Shield 1.0.0, see [LICENSE](LICENSE).
