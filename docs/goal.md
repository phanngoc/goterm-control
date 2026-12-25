---
title: Goals (/goal)
layout: default
---

<section class="doc-page">
<div class="doc-content" markdown="1">

# Goals

<p class="lead">Give the agent a condition, and it keeps working, turn after turn, until a separate judge says the condition holds.</p>

`/goal` is the Claude Code CLI's own goal loop. After every turn a small model reads the conversation and decides whether the condition is met; if not, the agent goes on with the judge's reason in hand. The gateway lets the command through and wraps it: it shows each verdict, caps the number of turns, runs `check:` commands the judge cannot run, clears the goal whenever its turn ends, and hands a goal that cannot be met to a person.

Works on agents with `provider: claude`. Available in a Telegram chat, the dashboard, a project room thread (`@agent /goal …`) and the owner's Direct room.

## Commands

| Command | What it does |
|---|---|
| `/goal <condition>` | Set a goal and start working on it. Replaces any goal the conversation had. |
| `/goal` | Where the goal stands: state, verdicts so far, the judge's last reason, the judge's token use. |
| `/goal clear` | Stop and clear it. Also `stop`, `off`, `reset`, `none`, `cancel`. In Telegram this stops a goal that is running. |
| `/goal resume` | Set again the goal a restart or a stop cut off. |

`/cancel` while a goal runs stops the turn and clears the goal.

## Machine checks

Lines starting with `check:` under the condition are commands, not part of what the judge reads:

```
/goal the API returns 404 for unknown ids
check: go test ./internal/api/...
```

When the judge says the condition holds, the gateway runs each check in the conversation's working folder, under the same sandbox and approval gate as task checks. If one fails, the goal is set again with the failure attached and the agent goes back to work — at most twice; after that the goal waits on a person.

## Limits and handover

- **Turn cap.** `claude.goal_max_turns` (default 20) "not met yet" verdicts, then the gateway stops the turn and clears the goal. The judge cannot count turns, so writing "or stop after N turns" into the condition has no effect.
- **Time in a room.** No turn has a time limit since 2026-12-25 — not a reply, not a goal. A goal stops at `goal_max_turns`, at the credit cap, or when a person stops it; `claude.goal_timeout` (minutes, default 0 = none) still caps one if an operator wants that.
- **Waiting on you.** A goal that hits the cap, that the judge gives up on, whose checks keep failing, or whose agent stalls is put in **Chờ bạn** (`/waiting`, the dashboard inbox). Answering it there continues the work as a task with the goal as its criteria; `/goal resume` continues it in the conversation instead.

## Restarts

The goal lives inside the CLI conversation, so it survives a killed process: the next message in that conversation — even a memory flush — would start the loop again. The gateway records every goal in `goterm.db`. After a restart, a goal that was running is marked interrupted, the owner is told on Telegram, and the goal is cleared from the conversation before anything else runs in it. `/goal resume` sets it again.

Session housekeeping (memory flush, rotation) never runs on a conversation with a goal in progress, and clears a leftover goal before it flushes.

## Cost

The judge reads the whole conversation after every turn, on the CLI's small fast model. Its tokens are shown by `/goal`, in the dashboard's Goals list, and as `goal-judge` marks on the turn's trace; each verdict is a `goal-verdict` mark.

## Configuration

```yaml
claude:
  goal_max_turns: 20   # "not met yet" verdicts before the gateway stops a goal
  goal_timeout: 0      # minutes, for a goal started from a room; 0 = no limit (default)
```

</div>
</section>
