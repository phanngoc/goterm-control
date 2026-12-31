package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// The standing part of a room prompt, said once per conversation.
//
// The project's brief, the clock, the roster and how to answer are the same
// text on every turn of a thread, about 5k tokens of it, and a resumed
// conversation still holds the copy its first turn was given. Later turns get
// only the sections that have changed, and a line saying the rest stands.
//
// What a conversation holds is known by CLI session: a new session, a
// compacted one (its summary does not keep the text) or a turn that failed
// starts over with everything.

// briefSection is one standing section. stamp is what decides whether it has
// changed: the text itself, unless part of it is only the state of this minute.
type briefSection struct{ name, title, text, stamp string }

func (s briefSection) sum() string {
	v := s.stamp
	if v == "" {
		v = s.text
	}
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:8])
}

// briefRecord is what a conversation was given, as channel_sessions.brief.
type briefRecord struct {
	Session  string            `json:"session"`
	Sections map[string]string `json:"sections"`
}

func (r briefRecord) String() string {
	if r.Session == "" {
		return ""
	}
	b, _ := json.Marshal(r)
	return string(b)
}

// givenBrief is what session already holds, nil for none.
func givenBrief(raw, session string) map[string]string {
	var r briefRecord
	if raw == "" || session == "" || json.Unmarshal([]byte(raw), &r) != nil || r.Session != session {
		return nil
	}
	return r.Sections
}

func briefSums(sections []briefSection) map[string]string {
	out := map[string]string{}
	for _, s := range sections {
		if s.text != "" {
			out[s.name] = s.sum()
		}
	}
	return out
}

// renderBrief writes the sections a conversation holding given still needs.
func renderBrief(sections []briefSection, given map[string]string) string {
	var b strings.Builder
	var kept []string
	for _, s := range sections {
		if s.text == "" {
			continue
		}
		if given[s.name] == s.sum() {
			kept = append(kept, s.title)
			continue
		}
		if given[s.name] != "" {
			b.WriteString("_(The section below has changed since you were given it; this replaces it.)_\n\n")
		}
		b.WriteString(s.text)
	}
	if len(kept) > 0 {
		b.WriteString("Unchanged since your earlier turn in this thread, and still in force: " + strings.Join(kept, ", ") +
			". Your reply is posted into the thread as before. `bomclaw agents` says who is online now.\n")
	}
	return b.String()
}
