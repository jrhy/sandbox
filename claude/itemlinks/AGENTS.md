# AGENTS.md — itemlinks

A Claude Code mod that mirrors the session to a local browser page and a small
read/write HTTP API (the "sidecar", Bun, `sidecar/server.ts`). Item inference
(definitions and refinements of IDs like `F1`, `R2`) lives in `sidecar/items.js`,
shared by the page and the API.

## Using a live session's API

Discover a session: read `data/<session>.port` and `data/<session>.token`
(token file is mode 600). Stale files outlive sessions: a refused connection
means try another. Authenticate every data route with `?t=$TOKEN` or
`Authorization: Bearer $TOKEN`.

```sh
PORT=$(cat data/<session>.port); TOKEN=$(cat data/<session>.token)
B="http://127.0.0.1:$PORT"
```

Routes (all read routes are token-gated; nothing secret is ever served):

| Route | Use |
| --- | --- |
| `GET /items/<ID>` | one item: every version (definition + refinements) with row, role, time |
| `GET /items` | all itemized IDs |
| `GET /search?q=...&context=2` | grep prompts/replies/tool summaries; matches carry surrounding rows (`&re=1` for regex) |
| `GET /text` | whole transcript as markdown |
| `GET /rows?since=<ms>` | raw rows, or only newer than an exclusive timestamp cursor |
| `GET /events` | SSE stream: `row` (finished turns), `draft` (streaming, chatty), `tool`, `status` |
| `POST /prompt` | queue a prompt; needs `origin: $B` header as well as the token |

Answering "what is X about": prefer `/items/<ID>` for the item itself,
`/search` when you want the conversation around it. Do not pull the whole
transcript unless the question needs it.

## Watching a session with SSE

Every event is an `event: <name>` line followed by a `data: <json>` line — a
filter must keep both; matching only `event:` lines drops the payloads. The
server sends `: ping` comments every 25 s. Run the stream in its own terminal
session (so it outlives single commands) and poll it; each poll returns only
new frames. Catch up first, then follow:

```sh
curl -s "$B/rows?t=$TOKEN" > history.json
curl -sN "$B/events?t=$TOKEN" | awk '/^:/{next} /^event:/{keep=($2=="row")} keep'
```

Sending prompts: `curl -s -X POST "$B/prompt?t=$TOKEN" -H "origin: $B"
-H 'content-type: application/json' -d '{"text":"..."}'` → the session submits
it between turns; the model reads it as sent by the plugin.

## Working on this repo

- The sidecar reads `sidecar/server.ts` fresh per start and `index.html` per
  request, but imports `items.js` once — changes there need a sidecar restart
  to affect the API (the page picks them up on refresh).
- After changing inference rules, check both shapes still index: `**F1. x**`
  and `**F1 (refined):** y`.
