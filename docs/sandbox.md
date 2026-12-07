# Sandbox for customer workspaces

A customer workspace's agent turn runs isolated; the operator's own workspace
(plan Internal) does not. Off until `sandbox.enabled: true`.

One sandbox per turn, not per workspace: it starts in milliseconds and is gone
when the turn ends, so an idle workspace costs only disk. One 8 vCPU / 16 GB
VPS runs about 12 turns at once and any number of idle workspaces.

## Layers

| Layer | Linux | macOS (dev) |
|-------|-------|-------------|
| Files | bubblewrap mounts only `/usr` (ro), the CLI install (ro), the workspace's `projects/` and `home/` | sandbox-exec denies the gateways' folders, `~/.claude`, `~/.ssh`, the operator's projects, other workspaces |
| Processes | own pid namespace, `--die-with-parent` | — |
| Resources | `systemd-run --scope` per turn: MemoryMax, CPUQuota, TasksMax | — |
| Network | no network device; a relay inside forwards to the turn's proxy socket | only the proxy's loopback port |
| Credential | the CLI holds a per-turn token; the egress proxy swaps it for the real key/token | same |
| User | uid per workspace when the gateway runs as root (`sandbox.uid_base`) | — |

The egress proxy (`internal/egress`) serves the model API under `/anthropic`
(API key → `x-api-key`, subscription token → `Authorization: Bearer` +
`anthropic-beta: oauth-2025-04-20`) and an HTTP/CONNECT proxy for everything
else: only allowlisted hosts (`egress.DefaultAllow` + `sandbox.allow_domains`),
never a private, loopback, link-local or metadata address.

Inside a sandbox, nothing that opens the shared databases or deploy secrets
runs: those hold every workspace. What a customer's agent needs from bomclaw
is served by the gateway, outside, on the proxy's port, scoped by the turn's
token (`cmd/bomclaw/gatewaytools.go`):

| Path | What | Scope |
|------|------|-------|
| `/mcp/<set>` | bomclaw's MCP servers (publish, connectors, wiki, business) over HTTP; the CLI's `--mcp-config` is rewritten to point here | the turn's workspace (wiki: its room) |
| `/connect/<connector>/…` | connector calls; the gateway adds the key | the workspace's connections |
| `/ops/run` | `bomclaw ch list\|read\|post\|mentions`, `task new\|list\|show\|progress\|done\|fail`, `artifact put\|get\|list` | the workspace's rooms, threads, tasks and artifacts |

`/ops/run` is the remote CLI (`cmd/bomclaw/remotecli.go`). The agent types
the same commands as anywhere else; inside the sandbox (`BOMCLAW_OPS_URL` and
`BOMCLAW_TURN_TOKEN` set) the CLI sends the command line to the gateway,
which runs the same binary on the host with `BOMCLAW_SCOPE`. Identity is the
token's agent; `--agent`, `--db`, `--file`, `--out`, `--all` and `--context`
are refused; every room, thread, task and artifact named is checked with the
rule a person reading a room is held to (`coord.CanReadChannel`): the room is
in the turn's workspace and is public there or the agent is in it, so a DM
between two people is out of reach. Lists are filtered the same way. `artifact put --file` and
`artifact get --out` read and write on the sandbox's side. Any other command
that needs the database says so instead of failing on the denied folder.

Plugin hooks are not started: they run `bomclaw hook`, which opens the same
files.

## Config

```yaml
sandbox:
  enabled: true
  root: /srv/bomclaw/ws        # <root>/<workspace>/{projects,home}
  allow_domains: ["*.vercel.app"]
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
3. Stop the Mac gateways; copy each agent's `config.yaml` and `.env`, `coord.db`,
   `tokens.yaml` and `goterm.db` files. Point `coord.path` at
   `/opt/bomclaw/data/coord.db`. Never copy the repo's config over a live one.
4. Fill `/etc/litestream.yml`; `systemctl enable --now litestream`.
5. `sudo -u bomclaw /opt/bomclaw/bomclaw sandbox check --account <name>`.
6. `sandbox.enabled: true`; `systemctl enable --now bomclaw-gateway@1 bomclaw-dashboard`.
7. Point the Cloudflare tunnel at the VPS (no public ports).
8. Nightly `deploy/linux/backup-workspaces.sh` from cron.
