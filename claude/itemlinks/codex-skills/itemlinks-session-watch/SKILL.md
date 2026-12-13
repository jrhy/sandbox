---
name: itemlinks-session-watch
description: Watch live Claude Code sessions mirrored by the itemlinks sidecar (SSE) and relay their activity, either ambiently via a watcher subagent or in foreground "mission mode"; also search session history with cass. Use when asked to monitor, relay, audit, or query what a live or past Claude/itemlinks session is doing.
---

# itemlinks / session watching

Two durable layers, choose by need:

- **Ambient** — a watcher subagent reports bursts of activity asynchronously (minutes-scale latency, survives between turns).
- **Mission** — the current session holds a blocking watch and relays frames within seconds (needs an open turn; user can steer/interrupt without losing the stream).
- **History** — `cass` indexes all agent transcripts for search after the fact.

## Pieces

- itemlinks repo: `~/sandbox/claude/itemlinks` — read its `AGENTS.md` for the sidecar HTTP/SSE API. Sessions live in `data/<session>.port` + `data/<session>.token` (token mode 600; stale port files outlive sessions — a refused connection means try another or skip).
- Collector: `scripts/itemlinks-collect.sh` here (deployed copy at `~/inst/itemlinks-collect.sh`). Tails every live sidecar into one merged, session-tagged log. Edit the `DATA`/`OUT` vars at the top for other environments.
- Merged log (default): `~/inst/itemlinks-merged-events.log`, lines are `"<epoch> <session-tag8> <SSE line>"`.
- cass: release binary `~/inst/coding_agent_session_search/target/release/cass`, data dir `~/inst/cass-data`. Set `CASS_AUTO_REFRESH=0` and use `--robot` in agent contexts. Rust toolchains live in the real `~/.rustup` (repo pins nightly-2026-08-31, already installed); build with `TMPDIR` existing.

## Starting the collector

Run it in a **persistent exec session** (`exec /bin/zsh .../itemlinks-collect.sh`, tty). Do NOT use `nohup ... &` — the harness reaps detached orphans. Verify frames appear within ~30 s (`: ping` every 25 s per session).

## Mission mode (foreground watch)

```sh
M=~/inst/itemlinks-merged-events.log
LAST=$(wc -l < "$M")
timeout 280 tail -n +"$((LAST+1))" -f "$M" \
  | awk '/event: (row|tool)/ {getline; print; fflush()}' \
  | head -N
```

Then poll the session with EMPTY `write_stdin` waits (they return the instant output appears; up to 300 s). Hard-won rules — every one of these was a real failure:

- **Replay from a line marker** (`tail -n +N -f`), never `tail -n0 -f`: attach-gap frames are lost forever with attach-at-end.
- **`fflush()` after every `print`** in awk: block-buffered pipe output deadlocks against `head` (nothing ever arrives).
- Re-attach per report with a fresh marker; the log on disk is ground truth — when relay seems stuck, `grep 'event: row' $M | tail` shows whether capture, watch, or relay failed.

## Ambient mode (watcher subagent)

Spawn a subagent (or resume one) with this protocol; it ends its turn to notify the parent, and the parent MUST resume it immediately with the newest marker (an unre-resumed watcher watches nothing):

1. Gap-scan the merged log for rows newer than the given marker (uuid + `at` epoch-ms); report everything unseen.
2. Blocking watch: same `tail -n +N -f | awk ... fflush()` pattern (inline paths; `$VAR` does not reach `bash -c` inner shells).
3. Wait for exchange completion: a bare user row means the reply is still in flight — keep waiting for its tool/assistant rows (or ~3 min) instead of yielding.
4. End turn on: assistant row, complete exchange, or 10-min quiet → one-line liveness ping. Always end with a report; never start a window longer than ~10 min.
5. If the merged log stops growing for 2+ min, check the collector process; if dead, restart it in the subagent's own tty session and report the repair. Read-only; never `POST /prompt` unless explicitly tasked; never truncate the log.

The parent should resume the watcher BEFORE composing replies to the user (send is async) so relays never idle.

## History search with cass

```sh
export CASS=~/inst/coding_agent_session_search/target/release/cass
export CASS_AUTO_REFRESH=0 CLAUDE_CONFIG_DIR=~/.claude
$CASS index --data-dir ~/inst/cass-data          # incremental; picks up new transcripts
$CASS search "<terms>" --data-dir ~/inst/cass-data --robot --limit 5
```

Rows relayed via itemlinks carry `uuid`/`at`; cass hits carry `source_path`/`line_number`/`created_at` — the `at` matches `created_at` to the ms, so a live relay can be cross-validated against the index.
