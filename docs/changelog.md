---
title: Changelog
layout: default
---

<section class="doc-page">
<div class="doc-content" markdown="1">

# Changelog

<p class="lead">Release notes for BomClaw. The current release is <strong>v0.2.0</strong> — tagged 2026-04-25. <a href="https://github.com/phanngoc/goterm-control/releases/tag/v0.2.0" target="_blank" rel="noopener">View on GitHub →</a></p>

## Unreleased

### Added
- **Plugins by project.** With `plugins.project_scoped`, a turn loads the core plugins, the agent's `global:` ones and what the project's `bomclaw.json` lists under `"plugins"`; an entry may name a git source, fetched once into a library all agents share. Plugins page: the library, and each project's list with its settings. `bomclaw project new --template`. Off by default.
- **Connections for customer workspaces + connector gateway** — managed (email from the workspace's own domain, web search, web read, storage; charged in credit, capped by plan), workspace and personal connections, keys sealed in a write-only vault; agents and published apps call through the gateway, which injects the key. Customer agents get publish/connectors/business tools over MCP/HTTP, scoped to their workspace; customer sites are built in the sandbox and hosted by BomClaw. Workspace page: Kết nối. See [Connectors](connectors.html).
- **Model router + AI credit** — customers never pick a model: each turn is routed to T0 (Haiku 5.5), T1 (Sonnet 5.5) or T2 (Opus 5.5) by rules over free signals, with `#nhanh` / `#kỹ` / `#max` and a per-room mode to decide by hand. Credit replaces the monthly USD budget (coord v27): tokens at API list price × 26.300 × 1,6 plus 0,1 credit per turn minute, included per plan (Pro 200, Team 1.000, Business 3.000, Free 30 once), a per-turn cap with a live meter, concurrency per workspace, packs recorded in Phân quyền. Answers show "Kỹ · −48 credit". See [Model router](model-router.html).
- **Sandbox for customer workspaces** — one bubblewrap sandbox per turn on Linux (namespaces, systemd cgroup scope, no network device), sandbox-exec on macOS; an egress proxy is the only way out, with an allowlist, no private addresses, and the real credential swapped in outside the sandbox. `bomclaw sandbox check`, Linux deploy kit in `deploy/linux/`. See [Sandbox](sandbox.html).
- **Workspaces & accounts (Slack-style)** — signup/login by username or email, invite links, workspace switcher, Workspace pane (people, bots, invites, roles), people named in rooms and mentionable by username. Operator vs workspace roles; members cannot reach the machine. `bomclaw user …`, `bomclaw workspace …`, `gateway.auth.signup`. Password reset by email, emailed invites, two-factor sign-in (TOTP + recovery codes) and Sign in with Google. See [Workspaces](workspaces.html). (#286)

- **Answers stream as they are written** — text deltas from the Claude CLI reach Telegram, the dashboard and rooms as they arrive, instead of a block at a time.
- **Traces name the time before the first output** — `queue`, `cli-start` and `first-token` phases, the memory-flush turn, and each model call's real context size (`runs.context_tokens`).
- **A turn in flight can be told something.** A message sent while a Claude agent is working — on Telegram, in the thread it is answering, in the owner's Direct room, or typed into a running task — goes into the running turn and is read at the model's next step, instead of waiting for the turn to finish the job as first asked. Telegram says which happened: handed to the turn, or queued behind it. Interrupting (`cancel`, "■ Dừng & chỉ hướng") still stops the turn outright.
- **Approvals.** `security.approvals.rules` puts chosen shell commands behind a person's yes: the agent's CLI refuses a matching command, files a request, and you answer on Telegram (reply `ok`), in **Chờ bạn**, or with `bomclaw approve yes|no <id>`. One command, one agent, one run. Off until you add a rule. See [Configuration](configuration.html#approvals).
- **Criteria that check themselves.** A line `check: <command>` in a goal's acceptance is run in the project folder when the goal is declared done. A failing check sends the work back with its output before any reader is asked; passing ones are reported to the reader as settled.
- **`bomclaw bench harvest`** writes a draft replay suite from real work that went wrong — goals sent back, tasks out of attempts, runs you stopped. Drafts are not scored until someone writes their setup and check (`bench run --skip-drafts` runs the finished ones). Traces of failed work are kept 90 days.
- Workspace members see **Chờ bạn** for the rooms they are in, and can answer there.
- What a peer writes about a task (`bomclaw msg --task`) reaches the run working on it, like the owner's lines do. The roster an agent sees says which peers are busy, and on what. `bomclaw task sub` now requires `--acceptance`.
- **"Chờ bạn" — one place for what is waiting on you.** Every task an agent has stopped to ask about, across rooms and agents, in a dashboard pane with the question and a box to answer from, and on Telegram as `/waiting`. A question nobody answers is asked once more after `tasks.remind_after_hours` (default 6; negative turns it off).
- **A hand-off can come back.** `bomclaw task new --to <peer> --thread <id> --wake-me` names the delegating agent in the thread when the peer's task finishes, so it picks the result up and carries on. Without `--wake-me` nothing changes: the result is posted and nobody is woken.
- An agent named in a room alongside others is told who else was named. A thread that reaches an agent's turn cap says so, once, instead of going quiet.
- A sub-task is handed its project's `AGENTS.md`; a verifier is told where the work is and asked to run what can be run.
- `claude.setting_sources`, `claude.effort`, `session.reset.max_context_tokens`, `tasks.remind_after_hours`. See [Configuration](configuration.html).

### Changed
- Files a project's repo brings (`AGENTS.md`, `bomclaw.json`, plugin files) are read with a size limit and only when they are plain files inside the project. A plugin's settings cannot replace bomclaw's own variables, and a customer workspace's turn no longer carries the agent's own plugin settings.
- Signing in from a link to a task or a room stays on that link.
- **One request is one task.** Epics, stories, the backlog, `--after` and the plan gate are gone from `bomclaw task` (`--level`, `--backlog`, `--after`, `task plan|start|after`) and from the board. The agent that takes a task also reviews its own diff, merges and deploys; it splits only large parts that run in parallel, at most 3 open and one level deep. See [Plain tasks](design/plain-tasks.html).
- **`scripts/deploy.sh all` waits instead of refusing.** It builds at once, restarts the gateways when the running turns end (10 minutes at most), and a second deploy meanwhile shares that restart.
- **Agent turns no longer load the operator's own Claude Code setup.** `claude.setting_sources` defaults to `project,local`, so `~/.claude/CLAUDE.md`, user hooks and user plugins stay out of agent turns (59k → 23k prompt tokens for an empty prompt where this was measured). If your agents relied on something in your user settings — an `effortLevel`, say — set it in `config.yaml` (`claude.effort`) or restore `user,project,local`.
- **Session rotation and memory flushes run while a chat is quiet**, from a background sweeper, instead of in front of the next message.
- **A rework is verified again.** The follow-up a rejected verification opens is read by a peer when it finishes; after two rounds that still fall short the next follow-up waits on a person, with the checker's words as the question.
- Dashboard logins move to the shared coord database; the old single account is imported as the operator (`owner`). Sign in once again after upgrading.

### Fixed
- **A conversation is told when its plugins change.** A conversation's prompt is written once, so turning a plugin on or off for a project (or a trust that lapsed) gave an existing conversation tools no skill explained, or a skill for a tool it no longer had. A resumed turn whose plugins differ from what its prompt was written with now carries one `[system]` paragraph saying what is loaded now and what is not; once per change, on claude, codex and opencode. See [Plugins](design/plugins.html).
- The project Plugins panel's suggestions read `bomclaw.json` bounded and inside the project, like every other read of it.
- **An agent's `@peer` in a room reply now wakes the peer.** The reply is written over the agent's progress line, and only a freshly posted message recorded mentions — the peer was rung with nothing to find.
- The "context is large, save notes" flush fired on the first turn of every session: it compared against a figure summed over every request of the turn. It uses the last request's size.
- The dashboard's stop now stops a turn the dashboard started.
- A session whose conversation the provider no longer has starts a new one instead of failing every turn until `/reset`.

## Latest release

**v0.2.0** rolls up every change since v0.1.0: multi-session Telegram UI, SQLite hybrid storage, live `/status` reporting, rolling tool-progress window, typing + streamer heartbeat, session recovery fix, and the memory-package removal.

- **Multi-session** — `/sessions` inline keyboard, `/new`, tap to switch
- **Live `/status`** — elapsed time, last tool call, collected/queued message counts
- **SQLite storage** — sessions + messages persisted in `~/.goterm/data/goterm.db`
- **Rolling tool progress** — first 8 tools + sampled checkpoints every 10
- **Configurable execution timeout** — `claude.execution_timeout` (default 20 min)
- **Typing + heartbeat** — Telegram `typing…` keepalive + elapsed-time placeholder while Claude thinks

Full notes below.

## [0.2.0] - 2026-04-25

Second release since v0.1.0, rolling up multi-session support, the SQLite storage migration, live status reporting, and a batch of streaming/indicator fixes.

### Added

- **Multi-session support** — each chat can hold multiple parallel Claude sessions. `/sessions` lists them with an inline keyboard; `/new` starts a new one; tapping a row switches the active session.
- **Live `/status`** — reports whether the agent is currently running (elapsed, tool count, last tool, current task) and how many messages are waiting in the collector/engine queues. Ported from openclaw's `taskLine` pattern.
- **Rolling-window tool progress** — long runs now show the first 8 tools plus sampled checkpoints every 10, e.g. `Bash → Read → … → (+10 more) → Grep → Edit → …`, instead of truncating to the first few.
- **Configurable execution timeout** — `claude.execution_timeout` (default 20 min) caps stuck Claude CLI turns so the queue lane can recover automatically.
- **Typing indicator** — per-chat keepalive loop sends Telegram `typing…` while the agent works; TTL auto-matches `execution_timeout`, with heartbeat dedup to avoid wasted API calls.
- **Streamer heartbeat** — placeholder updates with elapsed time during Claude's thinking phase so the message doesn't look frozen before the first token arrives.
- **History context injection** — when a session is idle-reset (first message or after `/reset`), recent conversation history is loaded from SQLite and prepended to the system prompt.
- **Custom slash command forwarding** — unknown `/commands` are now passed through to Claude instead of being rejected, so user-defined skills under `.claude/commands/` work from Telegram.

### Changed

- **SQLite hybrid storage** — migrated from file-based storage (JSON + JSONL) to SQLite via `modernc.org/sqlite` (pure Go, no CGO). Sessions, messages, and the meta/version table all live in `~/.goterm/data/goterm.db`; transcripts are still written as JSONL for audit. Existing `sessions.json` is auto-imported on first run and kept in place for rollback.
- **Session recovery** — stale `ActiveSessionID` now falls back to the most recently updated session in the `ChatState` instead of wiping all sessions for the chat.
- **Bash tool labels** — show the subpath (e.g. `cd ../goterm-control`) instead of head-truncating long absolute paths.
- **Telegram chat-action TTL** — removed the separate `chat_action_ttl` config; it now tracks `execution_timeout` automatically.

### Fixed

- `/status` no longer reports `Queue: 0 pending` while a turn is actively running — it now shows `🔄 Running · Xs · tools: N` with the latest tool call.
- Typing indicator stops correctly when the agent finishes, even if the turn was cancelled mid-tool-call.
- Streamer no longer sends duplicate heartbeat edits when the elapsed bucket hasn't advanced.
- GitHub Pages renders markdown inside `<details>` tags (added the required blank line).

### Removed

- **Memory package** — the cross-session memory store (`internal/memory/` + FTS5 table) was dropped. It duplicated Claude's own session history and complicated the context budget; the `messages` table + history injection cover the remaining use case.

### Docs

- Platform-specific install guides for Mac and Ubuntu/Linux aimed at non-technical users.
- Getting-started no longer walks through raw API-key setup (OAuth / subscription path is the default).
- Added a Philosophy section to the GitHub Pages homepage.

---

## [Unreleased - superseded] - 2026-04-10

### SQLite Hybrid Storage Migration

Migrated from file-based storage (JSON + JSONL) to SQLite hybrid model for improved durability, query capability, and scalability.

#### Added

- **`internal/storage/` package** — centralized SQLite backend using `modernc.org/sqlite` (pure Go, no CGO)
  - `db.go` — database lifecycle with WAL mode, busy timeout, auto-migration
  - `schema.go` — DDL for sessions, messages, memory tables with FTS5 full-text search
  - `migrate.go` — auto-import from legacy `sessions.json` and `memory/memory.jsonl` on first run
  - `sessions.go` — `SQLiteSessionStore` implementing `SessionPersister` interface
  - `memory.go` — `SQLiteMemoryStore` with FTS5 search (replaces O(n) linear scan)
  - `messages.go` — `SQLiteMessageStore` for persistent conversation history
  - `db_test.go` — 12 tests covering all stores, migration, and idempotent open

- **Persistent compaction summary** — `compact_summary` field on sessions survives restart
- **Conversation message history** — user + assistant messages stored in SQLite `messages` table per turn
- **FTS5 full-text search** — memory entries indexed for fast keyword search with automatic sync triggers
- **Auto-migration** — existing `sessions.json` and `memory/memory.jsonl` imported into SQLite on first run (original files kept for rollback)

#### Changed

- **`internal/session/manager.go`** — `store *Store` changed to `store SessionPersister` interface for backend flexibility
- **`internal/session/session.go`** — added `CompactSummary` field, `Snapshot()`, `NewFromDB()` methods
- **`internal/memory/store.go`** — added `MemoryBackend` interface (`Append`, `Search`, `ReadAll`)
- **`internal/memory/inject.go`** — `BuildMemoryContext()` accepts `MemoryBackend` interface instead of concrete `*Store`
- **`internal/bot/bot.go`** — wiring switched from JSON file stores to `storage.Open()` + SQLite adapters
- **`internal/bot/handler.go`** — added `MessageStore` interface and message persistence in `runClaude()`
- **`internal/gateway/methods.go`** — `Deps.Memory` changed from `*memory.Store` to `memory.MemoryBackend`
- **`cmd/bomclaw/main.go`** — gateway command uses SQLite-backed session and memory stores

#### Storage Model Comparison

| Component | Before | After |
|-----------|--------|-------|
| Sessions | `sessions.json` (single JSON file) | SQLite `sessions` table |
| Messages | Not stored (Claude CLI owns state) | SQLite `messages` table |
| Memory | `memory/memory.jsonl` (linear scan) | SQLite `memory` table + FTS5 index |
| Transcripts | `transcripts/*.jsonl` | Unchanged (JSONL audit trail kept) |
| Compaction | In-memory only (lost on restart) | Persistent `compact_summary` column |
| Database | None | `~/.goterm/data/goterm.db` (single file) |

#### Technical Details

- **SQLite pragmas**: `journal_mode=WAL`, `busy_timeout=5000`, `foreign_keys=ON`, `synchronous=NORMAL`
- **Schema versioning**: `meta` table tracks `schema_version` for future migrations
- **Dual-write**: JSONL transcripts still written alongside SQLite for audit compliance
- **Backward compatible**: existing `*session.Store` and `*memory.Store` still satisfy the new interfaces
- **Binary size**: +15MB (pure-Go SQLite driver, no CGO dependency)

</div>
</section>
