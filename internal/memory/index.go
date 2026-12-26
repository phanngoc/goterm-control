package memory

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// What a new conversation is told of the memory: what is in it, not what it
// says.
//
// Until 2026-12-26 every new session carried MEMORY.md and two days of notes
// whole: 56% of agent 1's system prompt, read back at every step, whether the
// question had anything to do with them — and cut at 20,000 characters, so
// the end of the file was never seen at all. Like OpenClaw, a session now
// starts with a small standing part, and the notes are looked up with
// `bomclaw memory search` when the work touches them.
//
// The risk of looking things up is not knowing there is something to look up.
// So the index names every entry and how it begins, straight from MEMORY.md:
// there is no second file to keep in step with it.

const (
	// wholeUnder is the MEMORY.md small enough to be given as it is.
	wholeUnder = 4000
	// standingMax caps the sections that are always given whole.
	standingMax = 3000
	// indexMax caps the index.
	indexMax = 9000
	hookLen  = 150
	subLen   = 60
)

// standing names the sections that hold for every conversation: who the
// person is and how they want things done. They cannot be looked up "when
// needed" — nothing in a request says that they are.
var standing = regexp.MustCompile(`(?i)^(user|preferences?|rules?|always|người dùng|sở thích|quy tắc|luôn nhớ)\b`)

var (
	comments = regexp.MustCompile(`(?s)<!--.*?-->`)
	leadBold = regexp.MustCompile(`^\*\*(.+?)\*\*`)
	mdLink   = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
)

// index renders MEMORY.md as a session's standing part.
func (m *Manager) index() string {
	data, err := os.ReadFile(m.MemoryFilePath())
	text := strings.TrimSpace(comments.ReplaceAllString(string(data), ""))
	if err != nil || text == "" {
		return "(MEMORY.md is empty)\n"
	}
	if len([]rune(text)) <= wholeUnder {
		return text + "\n"
	}
	var b strings.Builder
	whole := false
	used := 0
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "#") {
			title := strings.TrimSpace(strings.TrimLeft(l, "#"))
			whole = standing.MatchString(title)
			if !strings.HasPrefix(l, "# ") {
				fmt.Fprintf(&b, "\n%s\n", l)
			}
			continue
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		if whole && used < standingMax {
			b.WriteString(clip(l, standingMax-used) + "\n")
			used += len([]rune(l))
			continue
		}
		switch {
		case strings.HasPrefix(l, "- "), strings.HasPrefix(l, "* "):
			fmt.Fprintf(&b, "- %s\n", clip(plain(l[2:]), hookLen))
		case strings.HasPrefix(strings.TrimSpace(l), "- "):
			// A point under an entry: its name is enough to know it exists.
			sub := strings.TrimSpace(l)[2:]
			if t := leadBold.FindStringSubmatch(sub); t != nil {
				sub = t[1]
			}
			fmt.Fprintf(&b, "  - %s\n", clip(plain(sub), subLen))
		}
	}
	out := strings.TrimSpace(b.String())
	if r := []rune(out); len(r) > indexMax {
		out = string(r[:indexMax]) + "\n[the index goes on in " + m.MemoryFilePath() + "]"
	}
	return out + "\n"
}

func plain(s string) string {
	s = mdLink.ReplaceAllString(s, "$1")
	return strings.TrimSpace(strings.NewReplacer("**", "", "`", "", "~~", "").Replace(s))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	return s
}
