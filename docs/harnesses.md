# Hooking up a harness

Every harness gets its own key (`GMT_KEY_<NAME>`) and allow list
(`GMT_ALLOW_<NAME>`). Take the house's MCP servers out of the harness and put
them in getmytools' `servers.json`; the harness then lists only getmytools.
Keep the harness's own built-in tools (bash, files) where they are.

## Hermes Studio / Hermes

MCP page → add a server: URL `http://getmytools:8185/mcp`, header
`Authorization: Bearer <GMT_KEY_STUDIO>`. Hermes keeps a chat's tools fixed
(for the prompt cache), so handed tools usually don't appear in its list
mid-chat. The model calls them through `use_tool`, which the `get_tool`
answer explains. Turn Hermes's own tool search off for that profile; it is
not needed with three tools.

## Studio-cli

In `~/.studio-cli/config.json`:

```json
{ "mcp": { "tools": { "url": "http://getmytools:8185/mcp",
                       "headers": { "Authorization": "Bearer ${GMT_KEY_STUDIOCLI}" } } } }
```

With only three tools, Studio-cli passes them to the model directly (its own
`mcp_tools` search starts past 12 tools).

## Claude Code

```bash
claude mcp add --transport http tools http://getmytools:8185/mcp \
  --header "Authorization: Bearer $GMT_KEY_CLAUDE"
```

or as a local command (one chat per process; no key needed):

```bash
claude mcp add tools -- getmytools stdio
```

## Any harness without MCP

```bash
curl -s -H "Authorization: Bearer $KEY" http://getmytools:8185/api/pick \
  -d '{"want": "read the last errors", "on": "plex"}'
# -> {"session": "…", "tools": [{"name", "description", "inputSchema"}], "by": "model", …}
curl -s -H "Authorization: Bearer $KEY" http://getmytools:8185/api/call \
  -d '{"session": "…", "name": "titan__read_logs", "arguments": {"target": "plex"}}'
curl -s -H "Authorization: Bearer $KEY" http://getmytools:8185/api/end -d '{"session": "…"}'
```

Ending the session (or 2 h of quiet) is what teaches memory which tools
went unused.

## Checking what it learned

The page at `/` shows tools by use, the words that bring each one, the never
handed ones and your starter kit. `GET /api/rank?want=…` shows the scores for
an ask without handing anything over. An admin caller can wipe one tool's
memory (`DELETE /api/memory?tool=<name>`) or all of it (`tool=*`).
