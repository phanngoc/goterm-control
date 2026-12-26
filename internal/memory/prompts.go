package memory

import (
	"fmt"
	"strings"
	"time"
)

// NoReplySentinel is what the agent replies with after a successful flush
// turn when it has nothing to say to the user (openclaw NO_REPLY pattern).
const NoReplySentinel = "NO_REPLY"

// indexHeader opens the memory block of a new session: what is there and how
// to look it up. It carries no date and no notes, so it changes only when
// MEMORY.md does and the prompt before a conversation stays cached.
// Placeholders: %[1]s = MEMORY.md path, %[2]s = notes dir.
const indexHeader = `

## Persistent Memory

You remember earlier conversations through markdown files: %[1]s (curated, long-term) and %[2]s/YYYY-MM-DD.md (daily notes). Below is only an index of them. The content is not in this prompt; look it up when the work touches it:

    bomclaw memory search "<words>"      # entries that match, from every file; accents do not matter
    bomclaw memory get MEMORY.md:12      # read on from a line that search printed

1. Search BEFORE you answer about earlier work, decisions, dates, people or preferences, and BEFORE you change, run, deploy or publish anything named in the index: its entry may say that the obvious way is wrong. An entry's first words below are not the entry.
2. Do not search for what this conversation, the project's own docs or the code already tell you.
3. When an important fact emerges (a decision, a preference, a change of state, a follow-up), save it without announcing it: bomclaw memory add "<one line that makes sense on its own>"
4. A lasting fact goes into %[1]s as well: correct the entry that is there rather than adding a second one, and begin it with words that say when it matters — the index shows only its beginning.
5. Never store secrets. These files are the memory; do not write to ~/.claude/projects/.../memory/.

### Index of MEMORY.md

`

// policyHeader is the memory usage policy injected at the top of the memory
// block. All paths are ABSOLUTE: the Claude CLI has its own built-in memory
// feature pointing at ~/.claude/projects/<cwd>/memory/, and relative paths
// like "memory/..." get resolved against that store instead of the workspace.
// Placeholders: %[1]s = MEMORY.md path, %[2]s = notes dir, %[3]s = today's note.
const policyHeader = `

## Persistent Memory

You have persistent memory stored as markdown files:
- %[1]s — curated long-term memory (stable facts, preferences, active projects, key decisions). Keep it lean (< ~200 lines).
- %[2]s/YYYY-MM-DD.md — append-only daily notes. Today's file: %[3]s

Rules:
1. MANDATORY: before answering questions about prior work, decisions, dates, people, preferences, or TODOs not visible in this conversation, search memory first: grep -ri "<keyword>" %[2]s %[1]s
2. When an important fact emerges (a decision, preference, project state change, follow-up), silently append a short bullet to %[3]s. Do not announce it or ask permission.
3. Periodically synthesize durable facts from daily notes into %[1]s; remove stale entries.
4. Never store secrets (tokens, passwords, keys) in memory files.
5. These EXACT absolute paths are the bot's memory store. Do NOT write these notes into any ~/.claude/projects/.../memory/ directory or other memory location.
`

// defaultFlushPrompt is sent as a user turn on the resumed session right
// before it is reset. Placeholders: %[1]s = today's note (absolute),
// %[2]s = MEMORY.md (absolute).
const defaultFlushPrompt = `[Memory flush — session is about to be reset; its context will be lost]
Review this conversation and append anything worth remembering to %[1]s (create it if missing):
decisions made, current task state and next steps, new facts about the user or projects, open TODOs.
Use short markdown bullets under a "## HH:MM" heading. Update %[2]s only if a durable long-term fact emerged.
Write ONLY to those exact absolute paths — not to any ~/.claude/projects/.../memory/ directory.
If nothing is worth saving, write nothing. Do not address the user. When done, reply with exactly: ` + NoReplySentinel + "\n"

// memorySeed is the initial MEMORY.md created by Bootstrap.
const memorySeed = `# MEMORY.md — Long-Term Memory

<!--
Curated long-term memory for the assistant. Keep it lean (< ~200 lines):
synthesize, don't transcribe. Detailed day-to-day observations belong in
memory/YYYY-MM-DD.md; promote only durable facts here and prune stale ones.
Sections you may want: User, Preferences, Active Projects, Decisions.
-->
`

// FlushPrompt returns the prompt for a silent memory-flush turn. A custom
// prompt from config may embed {today} which expands to the ABSOLUTE path of
// today's daily note.
func (m *Manager) FlushPrompt(now time.Time) string {
	if p := strings.TrimSpace(m.cfg.FlushPrompt); p != "" {
		return strings.ReplaceAll(p, "{today}", m.TodayNotePath(now))
	}
	return fmt.Sprintf(defaultFlushPrompt, m.TodayNotePath(now), m.MemoryFilePath())
}

// IsNoReply reports whether a flush reply is the bare NO_REPLY sentinel.
func (m *Manager) IsNoReply(reply string) bool {
	return strings.TrimSpace(reply) == NoReplySentinel
}
