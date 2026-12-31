# GoTerm Control — Project Notes

## Known Ops Issues

### Telegram bot conflict on restart
When restarting the gateway service, stale Claude CLI subprocesses (spawned by previous bot sessions) can hold Telegram's `getUpdates` polling connection. This causes `"Conflict: terminated by other getUpdates request"` errors and the bot stops receiving messages.

**Fix checklist before restart:**
1. Kill any orphaned claude subprocesses: `pgrep -lf "claude -p .*--resume"` then `kill <pid>`

   Match on `claude -p .*--resume`, never `claude.*--resume`. The broad pattern
   also matches your own interactive Claude Code sessions, which resume too,
   and has killed one during a deploy. The gateway spawns the CLI with `-p`
   right after the binary (see `buildArgs` in `internal/claude/client.go`);
   interactive Claude Code does not, and that is the only reliable difference.
2. Clear Telegram state: `curl "https://api.telegram.org/bot${TOKEN}/deleteWebhook?drop_pending_updates=true"`
3. Then restart: `./bomclaw gateway restart`

**Root cause — there are two, and this file only had one until 2026-09-10:**

1. **Orphaned subprocesses.** `client.go` spawns `claude -p --resume <session>`
   as a child process. If the parent gateway dies (crash, restart) without
   killing the child, the orphaned claude process keeps its Telegram long-poll
   alive. The new gateway instance then conflicts with it.

   **Fixed 2026-09-12.** Children are spawned into their own process group and
   registered in `internal/execution/children.go`; `Bot.Shutdown()` and the
   gateway's own exit path both call `KillSpawned()`, which signals the group
   so a CLI's own helpers die with it. Two gaps were part of the same bug:
   `defer tgBot.Shutdown()` sat inside the `telegram.poll` branch, so agents 2
   and 3 never ran it, and `log.Fatalf` on a failed start skipped every defer.
   A `kill -9` of the gateway is still beyond reach — the checklist below stays
   useful for that.

2. **Two gateways, one token.** Telegram serves `getUpdates` to exactly one
   consumer per token. Agents 1 and 2 both had `TELEGRAM_TOKEN` in their `.env`
   — which overrides `telegram.token: ""` in config (`config.go` Load) — so
   both were polling the same bot, permanently. Fixed by `telegram.poll`
   (default true): agent 1 polls, agents 2 and 3 set it false. They still build
   the bot object, because that object is the shared turn engine `deps.Turn`;
   dropping the token instead would push the dashboard and `bomclaw send` onto
   the older non-streaming `agent.RunAgent` path.

   Check with: `grep -c "telegram polling off" ~/.goterm<N>/logs/gateway.err.log`

   **Superseded 2026-09-14: each agent now owns a distinct bot token**
   (@Goterm_bot / @Goterm2_bot / @Goterm3_bot), so all three poll and all three
   have `poll: true`. The mechanism above still applies the moment two agents
   share a token again. Anything that assumes "only agent 1 polls" is wrong
   now — that assumption shipped a channel forwarder that three gateways would
   have raced for, which is why every channel gateway names the agent that
   carries it. Since 2026-09-20 a room may have several gateways (coord v11,
   `channel_gateways` + `channel_deliveries`), and that per-row carrier is
   still what divides the work: a row is only ever seen by the process named
   on it. See `docs/channel-gateways.md`.

**Agents on this machine:** `bomclaw` (:18789, claude), `bomclaw2` (:18790,
codex), `bomclaw3` (:18791, opencode). One shared binary at
`~/.bomclaw/bomclaw`, so a deploy restarts all three. Each has its OWN Telegram
bot, so a Telegram message id only means something to the agent whose bot sent
it. Adding one: `docs/adding-an-agent.md`.

Both causes are now fixed in code. What remains is the ungraceful case (SIGKILL, power loss), where nothing in the process can run cleanup — that is what the checklist above is for.

## Accounts and workspaces

Logins live in coord.db (`accounts`, `auth_sessions`, `workspaces`,
`workspace_members`, `workspace_invites`), not in each agent's goterm.db. The
operator account keeps id `owner` (`coord.OwnerUserID`) so pre-workspace rooms
and DMs still belong to it. Two separate powers: workspace role
(owner/admin/member) vs `platform_admin` (the machine). Every dashboard RPC
passes `gateway.Authorize`; a new RPC a workspace member should reach must be
added to `memberMethods` there AND to `DetachedMethods` in relay.go. Bots enter
a workspace only via an operator (`bomclaw workspace add-agent`). Design:
`docs/workspaces.md`.

## Agent turns and the operator's own Claude Code setup

A turn spawns the `claude` CLI under the operator's login, and until
2026-12-02 it also loaded the operator's user-level settings: `~/.claude/CLAUDE.md`
with everything it imports, user hooks, user plugins, `effortLevel`. Measured
with CLI 2.1.327, an empty prompt carried 59,191 prompt tokens that way and
22,727 with `--setting-sources project,local`, which is now the default
(`claude.setting_sources`). Two things follow:

- Anything an agent should always know goes in its `system_prompt`, its
  workspace's project-level `CLAUDE.md`, or memory — not in `~/.claude`.
- Effort no longer arrives through the user settings. `claude.effort` in each
  agent's config says it; empty means the CLI default. The owner's choice since
  2026-12-25 is Opus with `medium` for every turn, on all three agents; do not
  raise it per kind of turn. A person's `#deep` or `#max` still raises one turn.

The CLI records a conversation's system prompt on its first request and
replays it on every resume until the conversation is compacted
(`--system-prompt-snapshot`, on by default). So a skill, plugin or prompt
change reaches a conversation that already exists only after its next
compaction or rotation, whatever `--append-system-prompt` says on later turns.

## Memory and long conversations (2026-12-26)

- An agent's memory is looked up, not injected. A new conversation gets an
  index of `MEMORY.md` (`internal/memory/index.go`) and finds the rest with
  `bomclaw memory search|get|add`. The index is built from `MEMORY.md` each
  time and must not carry a date or a note, so the prompt stays cacheable.
- The memory is the operator's: keep `memory` out of `remoteCommands` and
  `BOMCLAW_MEMORY_DIR` out of the sandbox's environment.
- The gateway does not rotate or set aside a conversation, in chat or in
  tasks. The CLI compacts its own. The owner decided this; the
  `session.reset` and `memory.flush` settings remain but are off by default.
- One exception, agreed on 2026-12-31: a conversation over 200k tokens that has
  been idle 50 minutes gets one `/compact`, while the prompt cache still holds
  it (`internal/gateway/idlecompact.go`). Operator's workspace only.

## Token economy (coord v48)

Writing a conversation to the prompt cache costs 40 times reading it, and the
cache lasts an hour from its last use. Design: `docs/token-economy.md`.

- `total_cost_usd` and `modelUsage` on the CLI's result line are the
  CONVERSATION's running totals. Book a call through `ledger.book`
  (`internal/claude/ledger.go`), never the raw figure. Costs in traces from
  before 2026-12-31 are several times too high for that reason.
- Everything that runs `claude --resume` on a conversation passes
  `internal/claude/gate.go`, so a turn and a compaction never share one.
- A room prompt's standing sections (project, clock, roster, how to answer) are
  said once per conversation (`internal/gateway/brief.go`). A new section that
  does not change from turn to turn belongs in `standing`; what is about this
  turn belongs in `promptHead`. Nothing that changes by the minute may be part
  of a section's stamp.
- The prompt cache belongs to the credential's organization. A turn that
  resumes a conversation picks its account with `Pool.PickFor`, never `Pick`:
  rotating a warm conversation to another subscription writes all of it again.
- Wide reading goes to the `Explore` subagent on Haiku (`explore_model`,
  `internal/claude/explore.go`). Every other subagent and every turn stay on the
  conversation's model.
- A changed default model reaches a conversation once its cache has expired
  (`coord.WarmModel`); `/model` in a chat still switches at once.

## Workspace folders (coord v32)

A customer workspace's files all live in `<sandbox.root>/<workspace-id>/`:
`projects/` (a channel is a project), `rooms/` (a room in no project),
`runs/`, `artifacts/`, `uploads/`, `home/`, `tmp/`. Choose such a folder only
through `coord.WorkspaceLayout`/`RoomDir`/`TaskWorkspace`, never by building
a path. A customer's turn runs sandboxed or not at all: codex and opencode
refuse customer turns until they have a sandbox path. Check with
`bomclaw sandbox check` and `bomclaw workspace folders`. Design:
`docs/workspace-folders.md`.

## Credentials and project variables (coord v29)

Every model credential (claude setup-tokens, Console keys, codex accounts,
vendor API keys) is one row in coord.db `credentials`, its value sealed
under the vault master key (`$BOMCLAW_VAULT_KEY` → macOS Keychain item
`bomclaw-vault-key` → `connector-vault.key`). `tokens.yaml` is imported once
and then only a leftover; `bomclaw credentials audit` lists every place a
credential still lives. CLI logins are not part of a pool any more. Project
variables live in coord.db `project_vars` (secrets sealed, write-only), and
in customer workspaces an agent's PROD publish waits for a person
(`workspaces.agent_prod_approval`). Docs: `docs/credential-pools.md`,
`docs/project-variables.md`. Never print or log a credential's value; the
store's fingerprint (`#a1b2c3d4e5`) is what to compare.

## Workspace agents (coord v36)

A customer workspace's agents are rows (`agents.kind = 'hosted'`), not
gateways: its admins add/edit/delete them on the Agents page, and the gateway
holding the `hosted_runner` lease carries all of them, each turn speaking as
its agent (`session.Persona`) inside `<root>/<ws>/agents/<id>/`. `ListAgents`
never returns them; `IsHostedAgent` + `HostedRunner()` route their pokes. Only
Claude Code is a ready core; one is ready only when it runs sandboxed, through
the proxy on the owner's pool, with tokens in the trace. Workspaces hold no
keys. Design: `docs/hosted-agents.md`.

## Connections (coord v37)

Every workspace, `w_default` included, keeps its service accounts as named
connections (`stripe-live`) in coord.db + the vault; projects bind one per
connector and env (all/preview/prod); turns, previews and apps call the
connector gateway and never hold a key. `secrets.yaml` no longer feeds a
project's connectors (it still holds the machine's own: Cloudflare, the
Google OAuth client). A PROD publish fails while a used connector has no
prod connection. Design: `docs/connections.md`.

## Hạ tầng and system alerts (coord v38)

Status, Economics, Token burn, Kết nối and Infra are one page,
`/app/infra/<tab>` (overview, alerts, cloud, machine, credit, tokens,
economics); their old addresses open the tab. The platform's cloud keys
(`secrets.*`) live on each provider's card in the Cloud tab; Connectors is
still a workspace's app connections. The dashboard process evaluates
`system_alerts` every 2 minutes (`gateway/alerts.go`); a gateway with a
Telegram bot sends each bad alert once. A new health signal belongs there as
a source, not as a page of its own. Design: `docs/infra-hub.md`.

## Tasks are plain (2026-12-23)

One request is one task, carried by one agent through review, merge and
deploy. No epics, stories, backlog, or tasks for a review or a deploy. A task
splits into at most 3 open sub-tasks, one level deep (`coord.MaxOpenChildren`,
`CreateSubTask`). `scripts/deploy.sh all` waits for running turns and shares
one restart, so never file a task to retry it. Why: `docs/design/plain-tasks.md`.

The turn that runs `deploy.sh all` ends; when the gateways are back the
outcome is handed back to that same session (`bomclaw deploy resume`: a room
turn in its thread, a task run as a follow-up in its task session), which
checks the live site and reports. Turns still running at the restart get
SIGTERM (`launchctl kickstart -k`) and resume in their session
(`internal/gateway/resume.go`, `internal/gateway/deployresume.go`). Never stop
gateways with `launchctl stop` + pkill: from an agent's sandbox the stop is
refused and the pkill kills the turns of live gateways, which then cannot
resume.

## Never wait for CI in a turn (coord v47)

A turn that pushed a pull request runs `bomclaw ci wait <pr> --merge --deploy
all` and ends. The agent's own gateway watches the checks
(`internal/gateway/ciwait.go`, rows in `ci_waits`): red opens that same session
again with the failing log; green merges the commit that was checked, runs
`deploy.sh`, and the deploy's hand-back opens the session once the new build is
up. Both hand-backs go through `handBack` (`deployresume.go`) and do not count
against the thread's turn cap. A task run that ends with a wait open is parked
(`blocked_on = 'ci'`), not completed. The watcher runs outside the agents'
sandbox with the operator's GitHub login: it does those two things and never a
command an agent supplies, only for the operator's own workspace, and an
approval rule on `gh pr merge` or `deploy.sh` still stops it. In a `/goal` turn
the CLI does not let the turn end, so there wait in the turn.

## The dashboard on a phone

Below md (768px) the dashboard is a stack of full screens, as in Slack's app:
five tabs, then list → room → thread, each one a history entry. `usePhone` and
the history helpers are in `dashboard/src/lib/phone.ts`, the frame in
`dashboard/src/mobile/`. When adding to the UI:

- A page gets its title and ‹ from the shell's `AppBar`; hide its own title
  with `max-md:hidden`. A new page needs an icon in `mobile/icons.tsx`.
- Close a phone screen with `goBack(up)`, never by only clearing state, or the
  phone's Back button leaves the wrong screen.
- Actions that show on hover need a `Sheet` on a phone, and a table wider than
  the screen needs a two-line row.
- `/app/messages/<room>?thread=<id>` opens a thread on every screen size.
