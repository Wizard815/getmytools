# Design

## The idea

A big toolbox hurts a model. A hundred tool schemas fill its context before
it starts, and it picks the wrong tool more often. Small local models suffer
most. Hermes Studio saw it: with 250 tools, hy4-flash could not even use
Hermes's own tool search (`docs/hermes-tool-load.md` in hermes-studio).

getmytools moves the choosing to a helper. The working model asks in plain
words. The helper, a small model that holds the whole toolbox, hands over
what fits. The working model never searches, so it doesn't need to be good at
searching.

## What others did (checked 2026-12-15)

- **Anthropic Tool Search Tool**: tools are marked `defer_loading` and the
  model searches them (regex or BM25). Opus 4 went from 49% to 74% right
  tools on large MCP sets, and Opus 4.5 from 79.5% to 88.1%, with about 85%
  fewer tokens. Advice: keep the 3 to 5 most used tools always loaded.
- **MCP-Zero** (arXiv 2506.01056): the model writes a request for the tool it
  needs, and a two-step semantic search finds it (server, then tool). Tested on
  2,797 tools; 98% fewer tokens on APIBank.
- **RAG-MCP** (arXiv 2505.03275): embedding search before the model.
  Right-tool rate went from 13.6% to 43%, with half the prompt.
- **mcp-tool-gate** (MIT): a proxy with catalog, search, open, close and call
  meta-tools. It uses BM25 and `list_changed`, and reports about 99% fewer
  tokens. It doesn't learn.

What getmytools adds: a model, not search, does the choosing, and memory learns
from what really got used.

## How a pick is made

1. **Rank** every tool the caller may use. Three things count: words (BM25 over
   name, description and argument names), meaning (cosine, if embeddings are
   set), and memory (learned word weights, tools used together with what the
   chat holds, how often a tool is used at all, and a penalty for tools that
   get handed over and never touched).
2. **Memory fast path.** If the top tool's learned weight is past `GMT_FAST`,
   hand it over without a model call.
3. **Decision model.** If the caller may use up to `GMT_FULL` tools, the model
   sees all of them, one line each, in name order in the system message (so a
   llama-server prompt cache keeps it between asks). Otherwise it sees the
   `GMT_SHORT` best. The user message has the ask, the earlier asks in this
   chat, what it holds, what memory used before, and the closest by words.
   Tools are grouped by app under each server's `about` line
   (`servers.json`), so the model finds the app first.
4. **Code check.** Only names that were on the list, no repeats, at most
   `GMT_MAX`. A name that is nearly right (missing a word, under the wrong
   app) is repaired only when it can mean one tool. A plain-words "no" means
   nothing fits. A bad or failed answer falls back to words.
5. **Second look** (`GMT_CHECK`, on). The model sees its pick and up to six
   neighbours from the same app with full descriptions, and picks again.
   Still checked against the list and the caller's allow list.

The demo shows why step 3 shows the whole toolbox. When the model sees only
the word-search short list, it can't fix what word search missed ("make the
room dark" never matches `lights_off`). See README for the numbers.

## Memory

- **In a chat (session):** what it holds, the asks so far (the last 4 go to
  the model), what it used.
- **Global (`memory.json`):**
  - `words`: ask word to tool weight. It gains 1 the first time a handed tool
    is used, and loses 0.5 when the tool goes back unused.
  - `pairs`: tools used in the same chat.
  - `tools`: given, used, unused, calls, failed, last used.
  - `callers`: chats per harness, and in how many each tool was used (the
    starter kit).
- **Picks log (`picks.jsonl`):** every ask, hand-over, first use, unused
  return and chat end. It is the training set for a future fine-tuned picker
  (Overseer can import it). Arguments and results are never logged.

## The wall

- `GMT_ALLOW_<NAME>` is applied before ranking (the model never sees other
  tools), after the pick, and on every call.
- Only held tools (or `GMT_ALWAYS`) run, through `use_tool` or by name.
- Upstream tokens decide what a tool can do. getmytools adds no powers, and a
  proposal that waits for Wizard's Yes (A.U.T.O) still waits.

## Open

- Overseer collector for `picks.jsonl` (push, like the other apps).
- A fine-tuned picker from the log, once there is enough.
- Studio could run getmytools as one MCP server in place of many, or Studio-cli
  could use it in place of its own `mcp_tools` search past 12 tools.
