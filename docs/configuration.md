---
title: Configuration
layout: default
---

<section class="doc-page">
<div class="doc-content" markdown="1">

# Configuration

<p class="lead">BomClaw is designed to work with minimal configuration. Most fields have sensible defaults.</p>

## Configuration File

Edit `config.yaml` in the project root:

```yaml
claude:
  api_key: ""                    # Auto-detected from Claude CLI OAuth
  model: "claude-sonnet-4-6"     # Default model
  system_prompt: |
    You are an AI assistant with full control over this computer...

models:
  default: ""                    # Override claude.model
  # custom:                      # Add custom models
  #   - id: "deepseek-r1"
  #     name: "DeepSeek R1"
  #     context_window: 128000
  #     input_price: 0.55
  #     output_price: 2.19

session:
  data_dir: ""                   # Default: ~/.goterm/data
  # Sessions persist until explicit /reset command.

security:
  allowed_user_ids: []           # Telegram user whitelist (empty = all)

tools:
  shell_timeout: 60              # Seconds
  max_output_bytes: 8192         # Truncation limit
```

## Configuration Reference

### `claude`

| Field | Type | Default | Description |
|---|---|---|---|
| `api_key` | string | `""` | API key. Auto-detected from Claude CLI or `ANTHROPIC_API_KEY` env var. |
| `model` | string | `"claude-sonnet-4-6"` | Default model for new sessions. |
| `system_prompt` | string | (built-in) | System prompt sent with every request. |
| `setting_sources` | string | `"project,local"` | The Claude CLI's `--setting-sources`: which Claude Code settings files (and the `CLAUDE.md` beside them) an agent turn loads. The default leaves out the user-level ones, which belong to whoever runs the gateway — their personal `~/.claude/CLAUDE.md`, hooks and plugins. `"user,project,local"` restores the CLI's own default. |
| `effort` | string | `""` | The Claude CLI's `--effort` (`low`, `medium`, `high`, `xhigh`, `max`) for chat and task turns. Empty leaves the CLI default. Set it if your user settings carried an `effortLevel` the agents were relying on. |

### `models`

| Field | Type | Default | Description |
|---|---|---|---|
| `default` | string | `""` | Override `claude.model`. Takes precedence. |
| `custom` | list | `[]` | Additional model definitions (id, name, context_window, pricing). |

#### Custom Model Example

```yaml
models:
  custom:
    - id: "deepseek-r1"
      name: "DeepSeek R1"
      context_window: 128000
      input_price: 0.55
      output_price: 2.19
      aliases:
        - "deepseek"
        - "ds"
```

### `session`

| Field | Type | Default | Description |
|---|---|---|---|
| `data_dir` | string | `~/.goterm/data` | Directory for sessions and transcripts. |
| `reset.daily_at` | string | `"off"` | Rotate each chat's session daily at this local time, e.g. `"04:00"`. Memory is flushed first. |
| `reset.idle_minutes` | int | `0` | Rotate after this many idle minutes. `0` disables. |
| `reset.max_context_tokens` | int | `0` | Rotate a session whose conversation has grown past this many tokens, once the chat has been quiet for 20 minutes. `0` disables. |

Nothing rotates by default: how long a conversation gets, and when it is compacted, is left to the agent CLI. A task that waited for hours resumes its conversation too.

Rotation and the soft-threshold memory flush run from a background sweeper while a chat is quiet, so nobody waits for them. A message that arrives before a sweep has (the first after a restart) still rotates inline.

### `memory`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `true` | Give the agent a long-term memory: `MEMORY.md` and daily notes `memory/YYYY-MM-DD.md`. |
| `dir` | string | `claude.workspace` | Where those files are. Exported to turns as `BOMCLAW_MEMORY_DIR`. |
| `inject` | string | `index` | What a new conversation is given. `index`: the User/Preferences/Rules sections of `MEMORY.md`, and one line for every other entry; the agent looks the rest up. `full`: `MEMORY.md` and two days of notes, whole. |
| `max_file_chars`, `max_total_chars` | int | `20000`, `60000` | Caps for `inject: full`. |
| `flush.soft_threshold_tokens` | int | `0` | Have the agent write its memory out once a conversation passes this size. `0` never does. |

With `index`, the agent uses `bomclaw memory search <words>`, `bomclaw memory get <file>:<line>` and `bomclaw memory add <fact>`. Search is by words, in-process, over the files as they are; case and Vietnamese accents do not count. A `MEMORY.md` under 4,000 characters is given whole. An entry shows only its beginning in the index, so begin it with what it is about and when it matters.

### `security`

| Field | Type | Default | Description |
|---|---|---|---|
| `allowed_user_ids` | list | `[]` | Telegram user ID whitelist. Empty = allow everyone. |
| `approvals.rules` | list | `[]` | Shell commands that need a person's yes before an agent may run them. Each rule is a `name` and a `match` (a regular expression searched for in the command). Empty gates nothing. |
| `approvals.ttl_minutes` | int | `30` | How long a yes is good for. It covers one run of the exact command that was asked about. |

#### Approvals

The agents' CLIs run with permission checks off. `security.approvals.rules` puts the commands you choose behind an approval: a hook that runs before every shell command refuses a matching one, files a request, and tells you on Telegram and in the dashboard's **Chờ bạn** pane. Reply `ok` to the Telegram notice (anything else refuses, and is the reason the agent is told), press the button in the pane, or run `bomclaw approve yes <id>`.

```yaml
security:
  approvals:
    ttl_minutes: 30
    rules:
      - name: "push to main"
        match: 'git\s+push\b.*\b(main|master)\b'
      - name: "deploy to production"
        match: '\b(vercel|wrangler|fly)\b.*(--prod|\bdeploy\b)'
```

A yes is for one command by one agent, once. A request made from a task that then parks itself on you is released by the answer. It is a seatbelt, not a sandbox: a pattern matches text, so an agent that put the same command in a script would not be caught — the refusal tells it not to, and the hook log (`<workspace>/.bomclaw/hooks.log`) records every refusal.

### `tools`

| Field | Type | Default | Description |
|---|---|---|---|
| `shell_timeout` | int | `60` | Maximum seconds for shell command execution. |
| `max_output_bytes` | int | `8192` | Maximum output bytes before truncation. |

### `router`

Picks the model per turn (T0/T1/T2) so customers see credit, not models. See
[model-router.md](model-router.md).

| Key | Default | |
|-----|---------|--|
| `mode` | `on` | customer workspaces: `on`, `shadow`, `off` |
| `internal_mode` | `shadow` | the operator's own workspace and chats |
| `t0` / `t1` / `t2` | Haiku 5.5 / Sonnet 5.5 / Opus 5.6 | model per tier |
| `classifier` | `false` | ask the T0 model about unclear messages |

### `sandbox`

Isolates customer workspaces' turns. See [sandbox.md](sandbox.md).

| Key | Default | |
|-----|---------|--|
| `enabled` | `false` | |
| `root` | `/srv/bomclaw/ws` | one folder per workspace |
| `allow_domains` | `[]` | egress allowlist on top of the built-in one |
| `memory_mb` / `cpu_percent` | `1024` / `100` | per-turn cgroup (Linux) |
| `uid_base` | `0` | uid per workspace when the gateway runs as root |

## Environment Variables

Environment variables override `config.yaml` values:

| Variable | Overrides | Description |
|---|---|---|
| `ANTHROPIC_API_KEY` | `claude.api_key` | Anthropic API key for direct API access |
| `TELEGRAM_TOKEN` | N/A | Telegram bot token (required for Telegram) |

## Data Directory

All persistent data is stored under the configured `session.data_dir` (default: `~/.goterm/data/`):

```
~/.goterm/data/
  goterm.db               # SQLite database (sessions, messages)
  transcripts/
    chat_<id>.jsonl       # Per-session conversation log
```

> **Tip:** Back up `~/.goterm/data/` to preserve your conversation history across reinstalls.

## Gateway Options

Command-line flags for the `gateway` command:

| Flag | Default | Description |
|---|---|---|
| `--port` | `18789` | Port to listen on |
| `--bind` | `127.0.0.1` | Address to bind to |

```bash
# Default: localhost only
./bomclaw gateway

# Expose to local network
./bomclaw gateway --bind 0.0.0.0 --port 9000
```

> **Warning:** Binding to `0.0.0.0` exposes BomClaw to your entire network. Only do this on trusted networks, and always configure `security.allowed_user_ids`.

<div class="doc-nav">
  <a href="{{ '/dashboard' | relative_url }}">
    <div class="label">Previous</div>
    <div class="title">Dashboard</div>
  </a>
  <a href="{{ '/api-reference' | relative_url }}" class="next">
    <div class="label">Next</div>
    <div class="title">API Reference</div>
  </a>
</div>

## Dashboard accounts

```yaml
gateway:
  auth:
    enabled: true              # required before exposing the dashboard
    public_host: bot.example.org
    session_ttl_hours: 168
    signup: invite             # invite (default) | open | closed
```

Accounts and workspaces live in the shared coord database. See [Workspaces & accounts](workspaces.html).

</div>
</section>
