package bop

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// The business part of an agent's prompt, in the spirit of Ask Attio: an
// assistant that knows what the person is pointing at is one that does the
// right thing to the right record. Two kinds of pointing:
//
//   - explicit: the message (or its thread) names records — a card, a link,
//     a pasted rec_… id — and those come with their values, status, the moves
//     their workflow allows, their last note and the tasks about them;
//   - implicit: the room. A project room's linked records are what the room
//     is about, listed one line each, so "the Acme deal" resolves without a
//     search.
//
// Built as the agent, so it never shows a record the agent could not open
// itself, and short, because it travels in every turn.

var recordIDRe = regexp.MustCompile(`\brec_[0-9a-f]{20}\b`)

// RecordIDs lists the record ids a text mentions, first mention first.
func RecordIDs(text string) []string {
	var out []string
	for _, id := range recordIDRe.FindAllString(text, -1) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

const (
	briefMentioned = 6  // records described in full
	briefRoom      = 15 // room records listed
	briefAttrs     = 10 // values shown per record
	briefValueLen  = 120
)

// Brief is the business context for an agent working in a room: the records
// mentioned (in full) and the room's records (one line each). Empty when there
// is nothing to say.
func (s *Store) Brief(a Actor, roomID string, mentioned []string) string {
	if a.check() != nil {
		return ""
	}
	var b strings.Builder
	shown := map[string]bool{}
	var full []string
	for _, id := range mentioned {
		if len(full) == briefMentioned {
			break
		}
		if line := s.recordBrief(a, id); line != "" {
			full = append(full, line)
			shown[id] = true
		}
	}
	var room []string
	if roomID != "" {
		recs, _ := s.LinkedRecords(a, LinkRoom, roomID, briefRoom+len(shown))
		for _, r := range recs {
			if shown[r.ID] || len(room) == briefRoom {
				continue
			}
			room = append(room, "- "+s.recordLine(a, &r))
		}
	}
	if len(full) == 0 && len(room) == 0 {
		return ""
	}
	b.WriteString("## Dữ liệu business liên quan\n\n")
	if len(full) > 0 {
		b.WriteString("### Record được nhắc tới\n\nNgười hỏi đang chỉ vào những record này. Làm việc trên chính chúng, không đoán record khác cùng tên.\n\n")
		for _, f := range full {
			b.WriteString(f)
			b.WriteString("\n")
		}
	}
	if len(room) > 0 {
		b.WriteString("### Record của room này\n\nRoom gắn với các record sau; \"deal Acme\", \"ticket đó\"… thường là một trong số này.\n\n")
		b.WriteString(strings.Join(room, "\n"))
		b.WriteString("\n\n")
	}
	b.WriteString("Đọc đầy đủ một record bằng `bop_context`, tìm thêm bằng `bop_query`/`bop_search`. " +
		"Đổi trạng thái chỉ qua `bop_transition`. Việc bạn làm về một record thì ghi lại bằng `bop_note`, " +
		"và khi trả lời, nhắc record bằng id `rec_…` để người đọc mở được.\n\n")
	return b.String()
}

// recordLine is one record on one line: label, id, status, a few values.
func (s *Store) recordLine(a Actor, r *Record) string {
	obj, err := loadObjectByID(s.conn, r)
	label := r.Title
	if err == nil {
		label = obj.Singular + " · " + r.Title
	}
	line := fmt.Sprintf("**%s** `%s`", label, r.ID)
	if obj != nil {
		var bits []string
		for _, at := range obj.Attributes {
			if at.Config.Workflow != "" {
				if v, ok := r.Data[at.Slug]; ok && v != nil {
					bits = append([]string{fmt.Sprintf("%s: %v", strings.ToLower(at.Name), v)}, bits...)
				}
			}
		}
		if len(bits) > 0 {
			line += " — " + strings.Join(bits, ", ")
		}
	}
	return line
}

// recordBrief is a mentioned record in full, as a few markdown lines.
func (s *Store) recordBrief(a Actor, id string) string {
	c, err := s.Context(a, id)
	if err != nil {
		return ""
	}
	r := &c.Record
	var b strings.Builder
	fmt.Fprintf(&b, "- **%s · %s** `%s`\n", c.Object.Singular, r.Title, r.ID)
	var vals []string
	for _, at := range c.Object.Attributes {
		if len(vals) == briefAttrs {
			break
		}
		v, ok := r.Data[at.Slug]
		if !ok || v == nil || v == "" {
			continue
		}
		vals = append(vals, fmt.Sprintf("%s: %s", at.Name, briefValue(v)))
	}
	if len(vals) > 0 {
		fmt.Fprintf(&b, "  - %s\n", strings.Join(vals, " · "))
	}
	if len(c.Transitions) > 0 {
		var ts []string
		for _, t := range c.Transitions {
			ts = append(ts, fmt.Sprintf("%s (→ %s)", t.Key, t.To))
		}
		fmt.Fprintf(&b, "  - Bước bạn chạy được: %s\n", strings.Join(ts, ", "))
	}
	for _, g := range c.Related {
		var names []string
		for _, rr := range g.Records {
			names = append(names, fmt.Sprintf("%s `%s`", rr.Title, rr.ID))
		}
		if len(names) > 3 {
			names = append(names[:3], fmt.Sprintf("và %d nữa", len(names)-3))
		}
		fmt.Fprintf(&b, "  - %s: %s\n", g.Attribute, strings.Join(names, ", "))
	}
	var tasks []string
	for _, l := range c.Links {
		if l.Kind == LinkTask {
			st := l.State
			if st == "" {
				st = "submitted"
			}
			tasks = append(tasks, fmt.Sprintf("%s (%s, `%s`)", l.Title, st, l.Ref))
		}
	}
	if len(tasks) > 0 {
		fmt.Fprintf(&b, "  - Task về record này: %s\n", strings.Join(tasks, "; "))
	}
	if len(c.Notes) > 0 {
		sort.SliceStable(c.Notes, func(i, j int) bool { return c.Notes[i].UpdatedAt > c.Notes[j].UpdatedAt })
		n := c.Notes[0]
		fmt.Fprintf(&b, "  - Ghi chú mới nhất \"%s\": %s\n", n.Title, briefValue(n.Body))
	}
	return b.String()
}

func briefValue(v any) string {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	default:
		j, _ := json.Marshal(x)
		s = string(j)
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > briefValueLen {
		s = string(r[:briefValueLen]) + "…"
	}
	return s
}

func loadObjectByID(q querier, r *Record) (*Object, error) {
	var ws string
	if err := q.QueryRow(`SELECT workspace FROM records WHERE id=?`, r.ID).Scan(&ws); err != nil {
		return nil, err
	}
	return loadObject(q, ws, r.Object)
}
