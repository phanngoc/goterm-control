# Token economy

What a turn costs is mostly the conversation in front of it, not the answer.
List prices of Opus 5.6 per million tokens: cache read $0.20, input $4, cache
write (one hour) $8, output $20. In the week of 25–31/12/2026 cache writes were
61% of the spend. So the rules here are about two things: writing less, and
not writing the same thing twice.

| What | Where | Setting |
|---|---|---|
| A call is charged its own cost | `internal/claude/ledger.go` | |
| Five CLI tools nobody uses are not offered (5k tokens per conversation) | `economyArgs` | `claude.disallowed_tools` |
| Long command output goes to a file, the model gets its start and the path | `cliSettings` | `claude.bash_output_max_chars` |
| Agents are told to search before they read | `toolOutputPrompt` | |
| Long idle conversations are compacted once | `internal/gateway/idlecompact.go` | `claude.idle_compact_minutes`, `claude.idle_compact_tokens` |
| The room prompt's standing sections are said once | `internal/gateway/brief.go` | |
| A warm conversation stays on its token | `credentials.Pool.PickFor` | |
| A new default model waits for a cold cache | `coord.WarmModel` | |
| A cache miss says why | `coord.CacheMiss`, Trace → Tối ưu | |

## Cost of a call

The CLI's `total_cost_usd` and `modelUsage` are running totals of the
conversation, carried across `--resume`. The ledger keeps the last total per
CLI session and books the difference. With no last total (the first call after
a restart) or when the CLI has started counting again, it takes whichever
reading the call's own tokens at list price agree with, or that price itself.
Traces written before this change charged each turn for all the turns before
it; they are not corrected.

## Idle compaction

Claude Code compacts a large conversation by itself shortly before its cache
expires, but not under `-p`. The gateway does it instead. Every minute each
agent looks at the last call of its conversations; one is compacted when it
ended 50 to 57 minutes ago, held at least 200k tokens, and will have a next
turn: a room thread below its turn cap in a room that is not archived, a task
that is not finished, or a chat's active session. Only the operator's own.

The run is `claude -p --resume … /compact`, launched like any turn (same
prompt, memory, tools), so the conversation is read from cache and the new
system prompt is rendered from current settings. `gate.go` keeps it apart from
turns: it does not start while one runs, and a turn that arrives meanwhile
waits, for at most the five minutes a compaction may take. One attempt per
idle stretch, failed or not. It shows in Trace as a `compact` run of the
conversation.

What is lost: earlier turns become a summary. An agent that needs an exact
line from before has to look it up again (the transcript, the repo, memory).

## The room prompt

Turn one of a thread carries everything. Later turns carry what is about that
turn, the sections that changed since, and one line saying the others stand.
What a conversation holds is recorded in `channel_sessions.brief` with the CLI
session it was said to, and forgotten when that conversation is compacted, or a
turn fails or is resumed after a restart. Should the conversation turn out to
be gone, the new one is sent the full prompt (`Session.FreshPrompt`).

## Looked at and left out

- A filter for test and CI logs: 3.6% of tool output, not worth a hook.
- Sonnet for subagents: not decided by the owner; everything stays on Opus 5.6
  medium.
