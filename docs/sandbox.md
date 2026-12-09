# Sandbox for customer workspaces

A customer workspace's agent turn runs isolated; the operator's own workspace
(plan Internal) does not. Off until `sandbox.enabled: true`.

One sandbox per turn, not per workspace: it starts in milliseconds and is gone
when the turn ends, so an idle workspace costs only disk. One 8 vCPU / 16 GB
VPS runs about 12 turns at once and any number of idle workspaces.

## Layers

| Layer | Linux | macOS (dev) |
|-------|-------|-------------|
| Files | bubblewrap mounts only `/usr` (ro), the CLI install (ro), the workspace's whole tree (`<root>/<ws>`) and its `home/` | sandbox-exec shuts the whole home, `/private/tmp` and the host's TMPDIR, then opens toolchains (ro) and the workspace's tree — see [workspace-folders.md](workspace-folders.md) |
| Processes | own pid namespace, `--die-with-parent` | — |
| Resources | `systemd-run --scope` per turn: MemoryMax, CPUQuota, TasksMax | — |
| Network | no network device; a relay inside forwards to the turn's proxy socket | only the proxy's loopback port |
| Credential | the CLI holds a per-turn token; the egress proxy swaps it for the real key/token | same |
| User | uid per workspace when the gateway runs as root (`sandbox.uid_base`) | — |

The egress proxy (`internal/egress`) serves the model API under `/anthropic`
(API key → `x-api-key`, subscription token → `Authorization: Bearer` +
`anthropic-beta: oauth-2025-04-20`) and an HTTP/CONNECT proxy for everything
else, following the workspace's **internet policy**.

### Internet policy per workspace

Each workspace's owners and admins choose what its agents reach, on
**Workspace → Bảo mật Internet** (`/app/admin/network`, RPC
`workspace.network|set_network|network_dismiss`, stored in coord
`workspace_network`, schema v35). Modelled on Devin's security profiles:

| Mode | Reaches |
|------|---------|
| `open` (default; no row = open) | any public host, minus the workspace's deny list |
| `allowlist` | `egress.DefaultAllow` (GitHub, npm, PyPI, Go) + `sandbox.allow_domains` + the workspace's allow list, minus its deny list |
| `off` | nothing on the internet; the model API and `/mcp`, `/connect`, `/ops` still work (served by the proxy, not reached over the internet) |

Patterns: `tinhte.vn`, `*.vnexpress.net` (subdomains, not the apex), an IP or
a CIDR; a pasted URL is cut to its host (`egress.CleanPatterns`).

The floor holds in every mode and no workspace lifts it: never a private,
loopback, link-local, CGNAT or metadata address (judged on the resolved IP,
which is then dialed, so DNS cannot change between check and connect), and
only ports 80 and 443.

- The policy is read when a turn starts (`sandbox.Config.Network`), so a
  change applies from the next turn. A publish build (`Manager.Command`)
  always reaches the registries, whatever the mode (deny still applies).
- Every refusal is recorded per workspace (`egress_blocks`: host, reason,
  count, last agent) and listed on the page with **Cho phép** / **Bỏ qua**;
  saving a policy drops the hosts it now lets through.
- The 403 tells the agent where the policy is changed, and the sandbox prompt
  (`Manager.PromptNote`) states the current mode, so the agent tells the
  person which host was refused and that an owner/admin can open it.
- Not done: Devin CLI's "limited" (GET/HEAD only) mode — an HTTPS CONNECT
  hides the method unless TLS is intercepted.

Inside a sandbox, nothing that opens the shared databases or deploy secrets
runs: those hold every workspace. What a customer's agent needs from bomclaw
is served by the gateway, outside, on the proxy's port, scoped by the turn's
token (`cmd/bomclaw/gatewaytools.go`):

| Path | What | Scope |
|------|------|-------|
| `/mcp/<set>` | bomclaw's MCP servers (publish, connectors, wiki, business) over HTTP; the CLI's `--mcp-config` is rewritten to point here | the turn's workspace (wiki: its room) |
| `/connect/<connector>/…` | connector calls; the gateway adds the key | the workspace's connections |
| `/ops/run` | `bomclaw ch list\|read\|post\|mentions\|new\|join\|repo list`, `task new\|sub\|claim\|list\|show\|progress\|block\|done\|fail\|close`, `artifact put\|get\|list`, `note add\|search\|list`, `msg`, `schedule add\|list\|show\|enable\|disable\|remove\|run-now` | the workspace's rooms, threads, tasks, artifacts, notes and clocks |

`/ops/run` is the remote CLI (`cmd/bomclaw/remotecli.go`). The agent types
the same commands as anywhere else; inside the sandbox (`BOMCLAW_OPS_URL` and
`BOMCLAW_TURN_TOKEN` set) the CLI sends the command line to the gateway,
which runs the same binary on the host with `BOMCLAW_SCOPE`. Identity is the
token's agent; `--agent`, `--db`, `--file`, `--out`, `--context` and `--projects-dir` (and `--all` on `ch` and `artifact`)
are refused; every room, thread, task and artifact named is checked with the
rule a person reading a room is held to (`coord.CanReadChannel`): the room is
in the turn's workspace and is public there or the agent is in it, so a DM
between two people is out of reach. Lists are filtered the same way. `artifact put --file` and
`artifact get --out` read and write on the sandbox's side. Any other command
that needs the database says so instead of failing on the denied folder.

What changes inside a turn, compared with the operator's shell:

- `task claim` takes from the workspace's rooms only (`coord.ClaimTaskIn`).
  `task sub` checks the parent, `--to` and every `--input` artifact.
- `ch new` refuses a name that already exists (creating would add the agent
  to that room), makes the room in the workspace with its folder under the
  workspace's sandbox folder, and puts in the person the turn answers, not
  the operator. `ch join` joins open rooms only, never a DM. `ch repo` is
  `list` only: the others use the operator's GitHub login.
- `note` reads and writes the workspace's own notes (scope `ws:<id>`, or
  `ws:<id>/<agent>` with `--private`). The operator's shared notes are not
  shown to it, and its notes are not in the operator's view or `NOTES.md`.
- `msg` posts in the task's room (with `--task`) or the turn's room, naming
  the recipient, instead of an agent-to-agent DM, which lives in the
  operator's workspace. The recipient must be an agent of the workspace.
- `schedule` makes clocks that open a task in one of the workspace's rooms,
  always quiet: the default delivery is the operator's Telegram chat, so the
  result stays on the task. `--command`, `--cwd`, `--timeout` and `--owner`
  are refused, and a turn never reaches a system clock or a command clock,
  even one set on its own room.
- Not served: `task cancel|answer|resume` (a person's), `ch bind|archive`,
  `note render`.

Plugin hooks are not started: they run `bomclaw hook`, which opens the same
files.

## Config

```yaml
sandbox:
  enabled: true
  root: /srv/bomclaw/ws        # <root>/<workspace>/{projects,rooms,runs,artifacts,uploads,home,tmp}
  allow_domains: ["*.vercel.app"]  # always reachable in a workspace's allowlist mode
  memory_mb: 1024
  cpu_percent: 100
  uid_base: 0                  # >0 and gateway as root: one uid per workspace
router:
  mode: on                     # customer workspaces
  internal_mode: shadow        # the operator's own
```

## Check before enabling

```
bomclaw sandbox check --account <name-in-tokens.yaml>
```

Seven fences (no credential in env, other workspace unreadable, gateway
folders unreadable, gateway port, metadata service, off-allowlist host, own
folder writable) and one live model call through the proxy. All must pass.
On Linux, a login account's token is read from its folder's
`.credentials.json`; on macOS logins live in the keychain, so use a token
account.

## Moving from the Mac to a VPS

1. Build: `GOOS=linux GOARCH=amd64 go build -o bomclaw-linux-amd64 ./cmd/bomclaw`
   (with the dashboard built into `internal/gateway`, as `deploy.sh` does).
2. On the VPS: `sudo ./deploy/linux/install.sh ./bomclaw-linux-amd64`.
3. Stop the Mac gateways; run `bomclaw storage --config <each agent's config>` and copy what it lists (the database is portable since v33, see [workspace-folders.md](workspace-folders.md#moving-to-another-machine)): each agent's `config.yaml` and `.env`, `coord.db`,
   `tokens.yaml` and `goterm.db` files. Point `coord.path` at
   `/opt/bomclaw/data/coord.db`. Never copy the repo's config over a live one.
4. Fill `/etc/litestream.yml`; `systemctl enable --now litestream`.
5. `sudo -u bomclaw /opt/bomclaw/bomclaw sandbox check --account <name>`.
6. `sandbox.enabled: true`; `systemctl enable --now bomclaw-gateway@1 bomclaw-dashboard`.
7. Point the Cloudflare tunnel at the VPS (no public ports).
8. Nightly `deploy/linux/backup-workspaces.sh` from cron.
