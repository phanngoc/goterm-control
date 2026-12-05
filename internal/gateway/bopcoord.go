package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Where business records meet the rooms, tasks and messages people and agents
// already work in.
//
// The two halves live in different databases on purpose — bop.db holds what
// a business is, coord.db holds who is talking and working — and this file is
// the only place that holds both. It gives bop:
//
//   - two runners, post and task, that rules and pipelines (and the record
//     drawer, for a person) use to say something in a room or hand work to an
//     agent; each links what it made back onto the record;
//   - the checker that keeps a link inside its workspace;
//   - the probe that tells bop when a linked task ends;
//   - the live view of a record's links (a task's state, a message's text).
//
// Both kinds of reader are served by the same content. A message carries a
// one-line card naming the record and its id; a task's body ends with the
// record's id and the MCP tools that read and update it. A person clicks the
// card; an agent reads the id.

// registerBOPCoord adds the coord half to bop. Called by RegisterBOPRunners.
func registerBOPCoord(deps Deps) {
	if deps.Coord == nil {
		return
	}
	bop.RegisterRunner("post", func(ctx context.Context, c bop.RunnerCall) (map[string]any, error) {
		return runPost(deps, c)
	})
	bop.RegisterRunner("task", func(ctx context.Context, c bop.RunnerCall) (map[string]any, error) {
		return runTask(deps, c)
	})
	if deps.BOP != nil {
		deps.BOP.SetLinkChecker(BOPLinkChecker(deps.Coord))
		deps.BOP.WatchTasks(func(id string) (string, string, bool) {
			t, err := deps.Coord.GetTask(id)
			if err != nil || t == nil {
				return "", "", false
			}
			return t.State, t.Result, true
		})
	}
}

// workspaceRoom resolves a room reference — an id, a name with or without
// "#", or an id without its "ch_" — to a room of the workspace. Direct
// messages are not rooms here: automation does not speak in people's DMs.
func workspaceRoom(cdb *coord.DB, workspace string, ref any) (*coord.Channel, error) {
	id, _ := ref.(string)
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if id == "" {
		return nil, fmt.Errorf("a room is required")
	}
	if cdb == nil {
		return nil, errNoCoord()
	}
	c, err := cdb.GetChannel(id)
	if err != nil && !strings.HasPrefix(id, "ch_") {
		c, err = cdb.GetChannel("ch_" + id)
	}
	if err != nil {
		all, lerr := cdb.ListChannels("", "")
		if lerr != nil {
			return nil, lerr
		}
		for i := range all {
			if strings.EqualFold(all[i].Name, id) && all[i].WorkspaceID == workspace {
				c, err = &all[i], nil
				break
			}
		}
	}
	// One answer for "elsewhere" and "absent": a rule does not learn what
	// other workspaces hold.
	if err != nil || c == nil || c.WorkspaceID != workspace || c.Kind == coord.ChannelDM || !c.ArchivedAt.IsZero() {
		return nil, fmt.Errorf("no room %q", id)
	}
	return c, nil
}

// BOPLinkChecker vouches for a link a person or an agent makes: the room,
// task or message exists and is the workspace's. A task belongs to the
// workspace of its project room; one with no room belongs to the default
// workspace only, where the operator works.
func BOPLinkChecker(cdb *coord.DB) bop.LinkChecker {
	return func(workspace, kind, ref string) (string, error) {
		switch kind {
		case bop.LinkRoom:
			c, err := workspaceRoom(cdb, workspace, ref)
			if err != nil {
				return "", err
			}
			return "#" + c.Name, nil
		case bop.LinkTask:
			t, err := cdb.GetTask(ref)
			if err != nil || t == nil || !taskInWorkspace(cdb, t, workspace) {
				return "", fmt.Errorf("no task %q", ref)
			}
			return t.Title, nil
		case bop.LinkMessage:
			m, err := cdb.GetMessage(ref)
			if err != nil || m == nil {
				return "", fmt.Errorf("no message %q", ref)
			}
			if _, err := workspaceRoom(cdb, workspace, m.ChannelID); err != nil {
				return "", fmt.Errorf("no message %q", ref)
			}
			return snippet(m.Body, 80), nil
		}
		return "", fmt.Errorf("unknown link kind %q", kind)
	}
}

func taskInWorkspace(cdb *coord.DB, t *coord.Task, workspace string) bool {
	if t.ChannelID == "" {
		return workspace == coord.DefaultWorkspaceID
	}
	c, err := cdb.GetChannel(t.ChannelID)
	return err == nil && c.WorkspaceID == workspace
}

var (
	mdCard   = regexp.MustCompile("📇\\s*\\[[^\\]]*\\]\\([^)]*\\)\\s*·?\\s*`rec_[0-9a-f]+`")
	mdLink   = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdRecID  = regexp.MustCompile("`rec_[0-9a-f]+`")
	mdEmphas = regexp.MustCompile("(\\*\\*|__|~~|`)")
)

// snippet is the first n runes of a message as a person skims it: links as
// their words, no emphasis marks, no record card, one line. Plain first and
// short second, so a cut never lands inside a link.
func snippet(s string, n int) string {
	s = mdCard.ReplaceAllString(s, "")
	s = mdLink.ReplaceAllString(s, "$1")
	s = mdRecID.ReplaceAllString(s, "")
	s = mdEmphas.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func withString(with map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := with[k]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

// recordRef is how a message or task names a record so both readers find it:
// "Deal · Acme Corp", its id, and the dashboard address of its drawer.
type recordRef struct{ label, id, url string }

func refOf(s *bop.Store, workspace, id string) *recordRef {
	if s == nil || id == "" {
		return nil
	}
	sys := bop.Actor{Workspace: workspace, Kind: "system"}
	r, err := s.GetRecord(sys, id)
	if err != nil {
		return nil
	}
	label := r.Title
	if o, err := s.Object(sys, r.Object); err == nil && o.Singular != "" {
		label = o.Singular + " · " + r.Title
	}
	return &recordRef{label: label, id: r.ID, url: "/app/admin/business/" + r.ID}
}

// card is the line a message carries: a link for people, the id for agents.
func (r *recordRef) card() string {
	return fmt.Sprintf("📇 [%s](%s) · `%s`", r.label, r.url, r.id)
}

// brief is the footer a task carries: what record it is about and how an
// agent reads and updates it.
func (r *recordRef) brief() string {
	return fmt.Sprintf("---\nViệc này gắn với record **%s** (`%s`).\n"+
		"- Đọc toàn bộ ngữ cảnh: tool `bop_context` với record `%s`.\n"+
		"- Cập nhật khi xong: `bop_update` (giá trị) hoặc `bop_transition` (trạng thái), và `bop_note` để ghi lại kết quả.\n"+
		"- Người xem trên dashboard: %s", r.label, r.id, r.id, r.url)
}

// runPost says something in a room. with: channel (or room), text, thread
// (reply under a message), card (false to leave out the record line).
// Outputs: message, channel. @names in the text wake those agents, as in
// any message.
func runPost(deps Deps, c bop.RunnerCall) (map[string]any, error) {
	room, err := workspaceRoom(deps.Coord, c.Workspace, withString(c.With, "channel", "room", "project"))
	if err != nil {
		return nil, err
	}
	text := withString(c.With, "text", "body")
	if text == "" {
		return nil, fmt.Errorf("post: with.text is required")
	}
	ref := refOf(c.Store, c.Workspace, c.Record)
	if ref != nil && c.With["card"] != false {
		text += "\n\n" + ref.card()
	}
	by := member(c.Actor)
	msg, wake, err := deps.Coord.PostMessage(coord.NewChannelMessage{
		ChannelID: room.ID, ThreadRoot: withString(c.With, "thread"),
		AuthorKind: by.Kind, AuthorID: by.ID, Body: text,
	})
	if err != nil {
		return nil, err
	}
	for _, who := range wake {
		NotifyAgents(deps.Coord, who, "", "about a mention in "+room.ID)
	}
	if c.Log != nil {
		fmt.Fprintf(c.Log, "posted in #%s (%s)\n", room.Name, msg.ID)
	}
	if err := c.Link(bop.LinkRoom, room.ID, "#"+room.Name); err != nil {
		return nil, err
	}
	if err := c.Link(bop.LinkMessage, msg.ID, snippet(text, 80)); err != nil {
		return nil, err
	}
	return map[string]any{"message": msg.ID, "channel": room.ID}, nil
}

// runTask hands work to an agent. with: title, body, assign (an agent of the
// workspace), project (or channel/room: the room the work belongs to),
// priority. Outputs: task. Outside the default workspace a task needs an
// assignee: an unassigned task may be claimed by any agent on the machine,
// including another company's.
func runTask(deps Deps, c bop.RunnerCall) (map[string]any, error) {
	title := withString(c.With, "title")
	if title == "" {
		return nil, fmt.Errorf("task: with.title is required")
	}
	var room *coord.Channel
	if r := withString(c.With, "project", "channel", "room"); r != "" {
		var err error
		if room, err = workspaceRoom(deps.Coord, c.Workspace, r); err != nil {
			return nil, err
		}
	}
	assign := strings.TrimPrefix(withString(c.With, "assign", "agent"), "@")
	if assign != "" {
		kind, id, err := resolveWorkspaceMember(deps, c.Workspace, assign)
		if err != nil {
			return nil, err
		}
		if kind != coord.MemberAgent {
			return nil, fmt.Errorf("task: %s is a person; tasks go to agents (mention a person in a post instead)", assign)
		}
		assign = id
	} else if c.Workspace != coord.DefaultWorkspaceID {
		return nil, fmt.Errorf("task: with.assign is required (an agent of this workspace)")
	}
	body := withString(c.With, "body")
	if ref := refOf(c.Store, c.Workspace, c.Record); ref != nil {
		if body != "" {
			body += "\n\n"
		}
		body += ref.brief()
	}
	priority := 0
	if p, ok := c.With["priority"].(float64); ok {
		priority = int(p)
	}
	n := coord.NewTask{CreatedBy: member(c.Actor).ID, AssignedTo: assign, Title: title, Body: body, Priority: priority}
	if room != nil {
		n.ChannelID = room.ID
	}
	t, err := deps.Coord.CreateTask(n)
	if err != nil {
		return nil, err
	}
	NotifyAgents(deps.Coord, assign, "", "about a new task")
	if c.Log != nil {
		fmt.Fprintf(c.Log, "task %s for %s\n", t.ID, map[bool]string{true: assign, false: "any agent"}[assign != ""])
	}
	if err := c.Link(bop.LinkTask, t.ID, title); err != nil {
		return nil, err
	}
	if room != nil {
		if err := c.Link(bop.LinkRoom, room.ID, "#"+room.Name); err != nil {
			return nil, err
		}
	}
	return map[string]any{"task": t.ID}, nil
}

// --- the live view --------------------------------------------------------------

// bopLinkView is a link with what coord knows now.
type bopLinkView struct {
	bop.Link
	// Name: a room's name, a task's title, a message's author.
	Name string `json:"name,omitempty"`
	// Status: a task's state.
	Status string `json:"status,omitempty"`
	// Who: a task's assignee (or claimer), a message's author.
	Who string `json:"who,omitempty"`
	// Text: a task's result, a message's text (shortened).
	Text string `json:"text,omitempty"`
	// Channel and Thread place a message (or a task) in its room.
	Channel string `json:"channel,omitempty"`
	Thread  string `json:"thread,omitempty"`
	// Missing: coord no longer has it.
	Missing bool `json:"missing,omitempty"`
}

func liveLinks(cdb *coord.DB, links []bop.Link) []bopLinkView {
	out := make([]bopLinkView, 0, len(links))
	for _, l := range links {
		v := bopLinkView{Link: l}
		if cdb == nil {
			out = append(out, v)
			continue
		}
		switch l.Kind {
		case bop.LinkRoom:
			if c, err := cdb.GetChannel(l.Ref); err == nil {
				v.Name, v.Text, v.Channel = c.Name, c.Purpose, c.ID
			} else {
				v.Missing = true
			}
		case bop.LinkTask:
			if t, err := cdb.GetTask(l.Ref); err == nil && t != nil {
				v.Name, v.Status, v.Channel = t.Title, t.State, t.ChannelID
				v.Who = t.AssignedTo
				if v.Who == "" {
					v.Who = t.ClaimedBy
				}
				v.Text = snippet(t.Result, 300)
			} else {
				v.Missing = true
			}
		case bop.LinkMessage:
			if m, err := cdb.GetMessage(l.Ref); err == nil && m != nil {
				v.Who, v.Text, v.Channel, v.Thread = m.AuthorID, snippet(m.Body, 300), m.ChannelID, m.ThreadRoot
			} else {
				v.Missing = true
			}
		}
		out = append(out, v)
	}
	return out
}

// --- RPC ------------------------------------------------------------------------

// bopCoordCall answers the bop.* methods that need coord as well as the
// store. ok is false for any other method.
func bopCoordCall(deps Deps, a bop.Actor, method string, p bopParams) (out any, ok bool, err error) {
	s := deps.BOP
	switch method {
	case "bop.records.context":
		c, err := s.Context(a, p.ID)
		if err != nil {
			return nil, true, err
		}
		return struct {
			*bop.RecordContext
			Links []bopLinkView `json:"links,omitempty"`
		}{c, liveLinks(deps.Coord, c.Links)}, true, nil
	case "bop.links.list":
		links, err := s.Links(a, p.Record)
		if err != nil {
			return nil, true, err
		}
		return liveLinks(deps.Coord, links), true, nil
	case "bop.links.add":
		return nil, true, s.AddLink(a, p.Record, p.Kind, p.Ref, "")
	case "bop.links.remove":
		return nil, true, s.RemoveLink(a, p.Record, p.Kind, p.Ref)
	case "bop.links.records":
		recs, err := s.LinkedRecords(a, p.Kind, p.Ref, p.Limit)
		return recs, true, err
	case "bop.records.post", "bop.records.task":
		// A person does by hand what a rule's post/task step does — as
		// themselves: their name on the message, their write access to
		// the record checked first.
		if _, err := s.GetRecord(a, p.Record); err != nil {
			return nil, true, err
		}
		if s.CanWrite(a, p.Record) != nil {
			return nil, true, fmt.Errorf("%w: you cannot change this record", ErrForbidden)
		}
		var with map[string]any
		if len(p.With) > 0 {
			if err := json.Unmarshal(p.With, &with); err != nil {
				return nil, true, err
			}
		}
		call := bop.RunnerCall{Workspace: a.Workspace, Record: p.Record, Actor: a.String(), Store: s, With: with, By: a}
		if method == "bop.records.post" {
			out, err = runPost(deps, call)
		} else {
			out, err = runTask(deps, call)
		}
		return out, true, err
	}
	return nil, false, nil
}

// --- mentions -------------------------------------------------------------------

// bopActorOf is a coord member as a bop actor in workspace ws, with their
// role there. ok is false for someone who is not a member — a rule's "bop"
// voice, a deleted account.
func bopActorOf(cdb *coord.DB, ws, kind, id string) (bop.Actor, bool) {
	role, err := cdb.WorkspaceRole(ws, kind, id)
	if err != nil || role == "" {
		return bop.Actor{}, false
	}
	return bop.Actor{Workspace: ws, Kind: kind, ID: id, Role: role}, true
}

// WatchBOPMentions links every message this process posts to the records it
// names, as its author: a person pasting a record into #sales, an agent
// answering about rec_…, a rule's announcement. Call once at startup, after
// deps.BOP is set.
func WatchBOPMentions(deps Deps) {
	if deps.Coord == nil || deps.BOP == nil {
		return
	}
	deps.Coord.OnPosted(func(m coord.ChannelMessage) {
		if !strings.Contains(m.Body, "rec_") {
			return
		}
		c, err := deps.Coord.GetChannel(m.ChannelID)
		if err != nil {
			return
		}
		a, ok := bopActorOf(deps.Coord, c.WorkspaceID, m.AuthorKind, m.AuthorID)
		if !ok {
			return
		}
		deps.BOP.LinkMentions(a, m.Body, m.ID, snippet(m.Body, 80))
	})
}

// BOPBrief is the business part of an agent's prompt for message m: the
// records m (and its thread's first line) names, and the room's records —
// as this agent may see them. Empty when the agent is not in the room's
// workspace or there is nothing to say.
func BOPBrief(deps Deps, m coord.ChannelMessage) string {
	if deps.Coord == nil || deps.BOP == nil {
		return ""
	}
	c, err := deps.Coord.GetChannel(m.ChannelID)
	if err != nil {
		return ""
	}
	a, ok := bopActorOf(deps.Coord, c.WorkspaceID, coord.MemberAgent, deps.AgentID)
	if !ok {
		return ""
	}
	text := m.Body
	if m.ThreadRoot != "" {
		if root, err := deps.Coord.GetMessage(m.ThreadRoot); err == nil && root != nil {
			text = root.Body + "\n" + text
		}
	}
	return deps.BOP.Brief(a, c.ID, bop.RecordIDs(text))
}
