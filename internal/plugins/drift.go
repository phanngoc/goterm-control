package plugins

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// A conversation's system prompt is written once. claude records it on the
// first request and replays it on every resume until the conversation is
// compacted (--system-prompt-snapshot); codex and opencode fold it into the
// opening message of the thread. The kit's MCP servers, commands and
// environment, on the other hand, are passed to every launch. So when a
// project turns a plugin on or off, or trusts one, an existing conversation
// gets the new tools on its next turn while its prompt still describes the
// old set: a skill that tells the model to call a tool it no longer has, or a
// tool no skill explains.
//
// ChangedSince closes that gap without throwing the conversation away. Each
// agent remembers, per conversation, which plugins its prompt was last told
// about (Remember, after a turn that went through); a later turn whose kit
// differs carries a short note saying what changed. The note is in the
// conversation from then on, so it is said once per change.

// toldFile is where an agent keeps that record, in its own workspace.
const toldFile = "conversation-plugins.json"

// Bounds on the record: entries of conversations not seen for this long are
// dropped, and at most this many are kept (the most recent).
const (
	toldMaxAge     = 60 * 24 * time.Hour
	toldMaxEntries = 2000
)

// toldEntry is what one conversation was told: each active plugin, and
// whether its code (commands, MCP servers, hooks) ran.
type toldEntry struct {
	Plugins map[string]bool `json:"plugins"`
	At      time.Time       `json:"at"`
}

// toldMu serialises the record's read-modify-write within the gateway; turns
// of one agent run in one process.
var toldMu sync.Mutex

// told is what the kit puts in front of the model: active plugins and
// whether each one's code runs.
func (k *Kit) told() map[string]bool {
	out := map[string]bool{}
	if k == nil {
		return out
	}
	for _, p := range k.Plugins {
		if p.Status == Active {
			out[p.Name] = !p.Untrusted && p.runsCode()
		}
	}
	return out
}

func (k *Kit) toldPath() string {
	if k == nil || k.AgentWorkspace == "" {
		return ""
	}
	return filepath.Join(k.AgentWorkspace, ".bomclaw", toldFile)
}

func readTold(path string) map[string]toldEntry {
	m := map[string]toldEntry{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	if json.Unmarshal(raw, &m) != nil {
		return map[string]toldEntry{}
	}
	return m
}

// ChangedSince is the note a turn of conversation should carry because the
// plugins loaded now are not the ones its prompt was written with, or "" when
// they are the same, when conversation is new ("" — its prompt is written
// from this kit), or when the kit has no agent workspace to keep a record in.
// A conversation with no record — begun before the record existed — is told
// the current set in full, once.
func (k *Kit) ChangedSince(conversation string) string {
	path := k.toldPath()
	if conversation == "" || path == "" {
		return ""
	}
	toldMu.Lock()
	prev, ok := readTold(path)[conversation]
	toldMu.Unlock()
	now := k.told()
	if !ok {
		return k.fullNote(now)
	}
	return k.diffNote(prev.Plugins, now)
}

// Remember records the kit as what conversation's prompt now describes: its
// first turn (the prompt was written from this kit) or a turn that carried
// ChangedSince's note. Call it only once the turn went through, so a note on
// a failed turn is said again.
func (k *Kit) Remember(conversation string) {
	path := k.toldPath()
	if conversation == "" || path == "" {
		return
	}
	toldMu.Lock()
	defer toldMu.Unlock()
	m := readTold(path)
	now := k.told()
	if e, ok := m[conversation]; ok && sameTold(e.Plugins, now) && time.Since(e.At) < 24*time.Hour {
		return // nothing to write; the stamp is refreshed at most daily
	}
	m[conversation] = toldEntry{Plugins: now, At: time.Now().UTC()}
	pruneTold(m, time.Now())
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func sameTold(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for name, code := range a {
		if c, ok := b[name]; !ok || c != code {
			return false
		}
	}
	return true
}

func pruneTold(m map[string]toldEntry, now time.Time) {
	for id, e := range m {
		if now.Sub(e.At) > toldMaxAge {
			delete(m, id)
		}
	}
	if len(m) <= toldMaxEntries {
		return
	}
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return m[ids[i]].At.After(m[ids[j]].At) })
	for _, id := range ids[toldMaxEntries:] {
		delete(m, id)
	}
}

const driftHead = "[system] The plugins loaded here have changed since this conversation began, " +
	"so the skill index and plugin list in your system prompt are out of date. Go by this instead:\n"

func (k *Kit) diffNote(prev, now map[string]bool) string {
	var lines []string
	for _, name := range sortedNames(now) {
		code, was := prev[name]
		switch {
		case !was:
			lines = append(lines, "- now loaded: "+k.describe(name, now[name]))
		case code && !now[name]:
			lines = append(lines, fmt.Sprintf("- %s: its commands and MCP tools no longer run here (it needs trust again); its skills stay", name))
		case !code && now[name]:
			lines = append(lines, fmt.Sprintf("- %s: its commands and MCP tools now run here%s", name, k.code(name)))
		}
	}
	for _, name := range sortedNames(prev) {
		if _, ok := now[name]; !ok {
			lines = append(lines, fmt.Sprintf("- no longer loaded: %s — its skills, commands and tools are not available in this turn", name))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return driftHead + strings.Join(lines, "\n") + k.availableLine()
}

// fullNote is for a conversation whose prompt may be of any age: the set as
// it is now, short, with where to look for more.
func (k *Kit) fullNote(now map[string]bool) string {
	if len(now) == 0 {
		return ""
	}
	return "[system] Plugins loaded in this turn: " + strings.Join(sortedNames(now), ", ") + ". " +
		"Your system prompt may have been written with a different set; where they differ, this list is right " +
		"(`bomclaw plugins show <name>` says what one brings)." + k.availableLine()
}

func (k *Kit) availableLine() string {
	if l := strings.TrimSpace(k.libraryLine()); l != "" {
		return "\n" + l
	}
	return ""
}

// describe is one plugin newly in the kit: its skills (with the file to
// read, since the index does not have them) and, if it runs, its code.
func (k *Kit) describe(name string, code bool) string {
	p := k.Find(name)
	if p == nil {
		return name
	}
	s := name
	if p.Description != "" {
		s += " — " + p.Description
	}
	for _, sk := range p.SkillList {
		s += fmt.Sprintf("\n  skill %s: read %s before using it", sk.Name, sk.Path)
	}
	if code {
		s += k.code(name)
	} else if p.Untrusted && p.runsCode() {
		s += "\n  its commands and MCP tools do not run until it is trusted for this project"
	}
	return s
}

// code names what a plugin's code adds to the turn.
func (k *Kit) code(name string) string {
	p := k.Find(name)
	if p == nil || p.Untrusted {
		return ""
	}
	var parts []string
	if len(p.Commands) > 0 {
		parts = append(parts, "commands "+strings.Join(p.Commands, ", "))
	}
	if len(p.Servers) > 0 {
		names := make([]string, 0, len(p.Servers))
		for n := range p.Servers {
			names = append(names, n)
		}
		sort.Strings(names)
		parts = append(parts, "MCP "+strings.Join(names, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n  brings: " + strings.Join(parts, "; ")
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
