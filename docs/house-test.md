# House test (2026-12-18)

Can a small decision model pick the right tool out of Wizard's real toolbox?

## The toolbox

303 tools, read from the code of the apps that run in the house
(`demo/house/tools.json`), with one "about" line per app
(`demo/house/shelves.json`):

| App | Tools | From |
|---|---|---|
| unraid | 126 | the Unraid management agent on RaidLab (live tool list) |
| faith | 58 | FAITH connectors |
| orb | 57 | Pondering Orb (money and stock tools left out) |
| odysseus | 22 | Odysseus |
| workshop | 15 | Workshop `/mcp` |
| atlas | 9 | Atlas truckd `/mcp` |
| auto | 6 | A.U.T.O hub MCP |
| radio | 5 | Radio Tower `/mcp` |
| bmo | 5 | B.M.O |

Some tools overlap on purpose, because they do in the house: Unraid, Orb and
A.U.T.O can all tell you how RaidLab is doing. The answer lists accept each
tool that would really do the job.

## The asks

`want | tools that count as right` (`-` = nothing should be handed):

- `dev.txt`: 89 asks, used to tune the prompt.
- `holdout.txt`: 60 asks, written before tuning. Seen during tuning, so its
  numbers lean a little kind.
- `holdout2.txt`: 64 asks, written after tuning, run once at the end. This is
  the fair number.

Run: `go run ./demo/eval -asks demo/house/holdout2.txt -model <name> -check -repeat 2`
(set `GMT_MODEL_URL` and `GMT_MODEL_KEY`). An ask is right if any handed tool
is on its list, or, for `-`, if nothing is handed.

## Results

Models on OpenRouter as a stand-in for Argos. Settings: whole toolbox shown,
about lines, second look on (`GMT_CHECK`), at most 3 tools.

| Picker | dev | holdout | holdout2 (fair) | tools per ask | median time |
|---|---|---|---|---|---|
| Words only (BM25) | 75% | | | 2.5 | |
| Gemma 4 26B-A4B | 97% | 98% | **97%** (124/128) | 1.0 | 1.7 s |
| gpt-oss-20b (`GMT_MODEL_EFFORT=low`) | 97% | 97% | **93%** (119/128) | 1.0 | 2.3 s |
| Gemma 3 12B (+ bge-m3 embeddings) | 98% | 90% | **88%** (112/128) | 1.0 | 2.9 s |

There is no Gemma 4 12B; Gemma 3 12B stood in for it.

What went wrong:

- **Gemma 3 12B learned the practice set** (98%) but stays near 88-90% on new
  asks. It mixes up neighbours across apps: the porch light goes to the
  truck's lights, "is plex running" to Orb's app check, memory use to Docker
  stats, "call my mom" to sending a message.
- **gpt-oss-20b** sometimes gives an empty answer or says no to a fair ask
  ("build the docker image of my repo in a sandbox"). Five of 128 asks fell
  back to words.
- **All three** sent "what's the wiki page for workshop say" to Orb's wiki,
  not C.E.N.T.E.R (Radio Tower's help desk). An about line that says "the
  house wiki is C.E.N.T.E.R, in radio" would likely fix it.

## What helped and what didn't

| Change | Effect |
|---|---|
| Whole toolbox instead of a short list | the biggest gain (also on 2026-12-15) |
| About line per app, tools grouped by app | +5 to 11 points on dev |
| Parse the last JSON object, repair near names, plain "no" = nothing | gpt-oss from 87% to 92% |
| Second look (pick, plus same-app neighbours with full descriptions) | +2 to 4 points |
| Retry on 429 and 5xx | removes word fallbacks when the model server is busy |
| App first, then tool | worse; removed |
| Asking 3-5 times and voting | no gain; removed |
| Embeddings as extra second-look candidates | no gain |

## Verdict

Use a model of Gemma 4 26B-A4B's class (4B active, fast on an MI50) as the
decision model. A 12B dense model is not enough for over 95% on a toolbox
this size. Memory learning on real use was not part of this test; it should
lift every model on asks that come back.
