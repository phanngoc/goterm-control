# Workspace folders

Each customer workspace has one folder on disk, and everything its agents
touch is inside it. Its projects are folders inside that one. An agent working
for workspace A cannot read or write anything of workspace B, nor of the
operator.

```
<sandbox.root>/<workspace-id>/        0700; its own uid on Linux (sandbox.uid_base)
    projects/<slug>/                  a channel that is a project (channels.workspace)
    rooms/<room-id>/                  a room that belongs to no project: #general, a DM
    runs/<context-id>/                a task tree's shared scratch
    artifacts/<context>/<task>/       artifact bytes (artifacts.workspace_id = the workspace)
    uploads/<yyyy-mm-dd>/             files dropped into a message
    home/                             HOME of the CLI a turn runs
    tmp/                              TMPDIR and CLAUDE_CODE_TMPDIR of a turn
    agents/<agent-id>/                a workspace agent's own: home, state, transcripts, logs
                                      (docs/hosted-agents.md; one agent never sees another's)
```

A **channel is a project**: it has a folder under `projects/`. A **room** that
belongs to no project (#general, a direct message) gets its own folder under
`rooms/`, created the first time a turn works there.

The operator's workspace (`w_default`) keeps its old folders:
`~/goterm-projects`, `~/goterm-shared/{runs,artifacts,uploads}`, and the
agent's own `~/goterm-workspace-N` for a room with no project. None of it is
shared with a customer.

## One resolver

`coord.WorkspaceLayout(ws)` (`internal/coord/layout.go`) is the only place a
customer's folder is chosen. Everything that needs a folder asks it:

| Who | What |
|-----|------|
| `CreateProjectIn` | `projects/<slug>` |
| `RoomDir` / `EnsureRoomDir` (room turns, mention tasks) | the project's folder, else `rooms/<id>` |
| `TaskWorkspace` | a root task works where its room works; every other task in `runs/<context>` of the task's workspace |
| `PutArtifact` | `artifacts/`, with `artifacts.workspace_id` set (schema v32) |
| `/api/uploads/` | `uploads/` of the room's workspace (`X-Channel`); served as `/api/uploads/w/<ws>/…` to members only |
| `sandbox.Dirs` | creates the whole tree (`TestTreeMatchesLayout` keeps the two lists equal) |

The root is `sandbox.root`. A gateway exports it as `BOMCLAW_WORKSPACES_ROOT`
so the CLI an agent runs and the remote CLI a sandboxed turn reaches resolve
the same folders. With the sandbox off there is no root, customer workspaces
fall back to the legacy folders, and their turns are refused (below).

**Invariant.** A customer's task works inside its workspace's tree or not at
all: `EnsureTaskWorkspace` refuses a folder outside it, and `sandbox.Prepare`
refuses a working folder outside the tree. It used to map such a folder into
`projects/` by its last element, which is how one task ended up in two places.

## Fail-closed

- A customer workspace's turn runs in its sandbox, or it does not run.
  `claude` refuses one when the sandbox is off. `codex` and `opencode` refuse
  every customer turn (`chat.RequireUnsandboxed`), because they have no
  sandbox path yet.
- `billing.Plan` no longer treats a room whose workspace it cannot read as the
  operator's. That fallback used to run the turn unsandboxed.
- A customer's turn gets `chat.CustomerSystemPrompt` instead of the agent's own
  `system_prompt`, which describes the operator's machine. It also gets none of
  the agent's memory.

## The macOS profile

`sandbox-exec` starts from "allow default". The profile then shuts the whole
`$HOME`, `/private/tmp` and the gateway's own `TMPDIR`. It opens these back up:

- **read-only:** the toolchains on the `PATH` under the home (a version
  manager's whole folder: `.nvm`, `.pyenv`, …) and the CLI's own install;
- **read-only, after the sensitive folders are shut again:** the bomclaw
  binary;
- **read-write:** the workspace's own tree.

Before this, the profile was a list of folders to hide. That list missed
`~/goterm-shared` and `~/goterm-workspace*`, and a sandboxed turn could read
and write both.

On Linux bubblewrap already mounts only what is listed. It now mounts the
workspace's whole tree at its own path, so a path one agent names is the same
path for the next.

## Checking

```
bomclaw sandbox check --account <name>    # fences, a live call, and the CLI running its tools
bomclaw workspace folders [--fix]         # what of each customer workspace lives outside its folder
```

`workspace folders --fix` handles three kinds of finding:

- **Run folders** in the shared root are copied in. The old copy stays until a
  person removes it.
- **Artifacts** are moved and their row is updated.
- **Project folders** elsewhere are only reported.

The command exits 1 while anything is left outside.

## Not done yet

- Running codex and opencode in the sandbox. Codex's ChatGPT login has to
  reach the proxy the way a claude token does. Until then, those agents cannot
  serve customer workspaces.
- The one-shot CLI provider (wiki Ask) runs on the host with the CLI's default
  tools. Its prompt is a customer's text.

## Moving to another machine

The database is portable (schema v33). The two places it names a folder the
system works in, `channels.workspace` and `channel_repos.path`, are stored as:

| Stored | Meaning |
|--------|---------|
| `~/goterm-projects/trading` | under the home of the user bomclaw runs as (`/Users/ngocp` on the Mac, `/home/bomclaw` on the VPS) |
| `@ws/<workspace>/projects/web` | under the workspaces root (`sandbox.root`: `~/bomclaw-ws` on the Mac, `/srv/bomclaw/ws` on the VPS) |
| `/anything/else` | as written |

`coord.StorePath` writes this form and `coord.LoadPath` reads it on the
current machine, so a copied `coord.db` works on the VPS without rewriting
rows. Text that only records history (messages, run logs, task results)
keeps the paths it was written with.

The vault key is the file `connector-vault.key` beside `coord.db`. It moves
with the data folder. On the VPS it can stay a file or go into
`BOMCLAW_VAULT_KEY`. The macOS Keychain is opt-in (`bomclaw vault keychain`)
and does not exist on Linux, so leave the file in place.

`bomclaw storage --config <agent config>` lists every place one agent keeps
data and where each goes on the VPS. It fails if anything would not survive
the move: a folder still stored by this machine's absolute path, or a vault
key held only by the Keychain. It also lists config lines that name the home
absolutely; write `~/…` there instead (`sandbox.root` accepts `~` too).
Moving is then: stop the gateways, copy what `bomclaw storage` lists, start
on the VPS.

A rollback to a binary older than v33 reads `~/…` as a relative path. To
roll back, restore the coord.db backup taken before the deploy.
