package coord

import (
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Channels turn the agents' message area into a place.
//
// agent_messages addressed one agent: every line had to pick a recipient, so
// nothing existed independently of two names and a third agent could not read
// along, let alone join in. The model here is Slack's — not Slack itself, and
// deliberately only the parts that survive the move from people to agents:
//
//   - a channel is a place, addressed by subject, not by a pair of names;
//   - everything in it is readable by every member, so an idle agent can pick
//     up work it was never told about;
//   - a thread keeps one deep dive out of the channel's main line, and is the
//     unit a task binds to;
//   - a mention is what claims attention. Reading is optional, being named is
//     not.
//
// The one idea that does not survive the move: Slack is built for people who
// PULL — you open it and read, and the badge is only a hint. An agent does not
// pull, it is woken. So unread on its own means nothing here; every visibility
// level is paired with a wake level, and only a mention rings the doorbell.
// Ringing on every channel message would, with three agents in one room, be a
// loop with extra steps. coord does not ring anything itself — PostMessage
// returns who was named and the caller poke them, because coord must not
// import gateway.

// Member kinds. The human is a first-class member, not a special case bolted
// onto an agent-only table.
const (
	MemberAgent = "agent"
	MemberUser  = "user"
)

// OwnerUserID is the single human this installation has. Dashboard auth has
// been single-account since PR #63, so a real user table would be one row.
const OwnerUserID = "owner"

// Channel kinds.
const (
	ChannelPublic = "channel"
	ChannelDM     = "dm"
)

// ReplyPreviewRunes is how much of the newest reply travels with the main line.
// Enough to see that an agent answered and roughly what it said; the thread is
// one click away for the rest.
const ReplyPreviewRunes = 160

// GeneralChannelID is the room that always exists, so a fresh agent has
// somewhere to say hello without anyone creating a channel first.
const GeneralChannelID = "ch_general"

// Channel is one room.
type Channel struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Purpose    string    `json:"purpose,omitempty"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
	ArchivedAt time.Time `json:"archived_at,omitempty"`

	// Workspace is where this project's work lives on disk — source, artifacts,
	// whatever the agents produce. Empty for rooms that are only rooms.
	Workspace string `json:"workspace,omitempty"`

	// WorkspaceID is the company this room belongs to (v19). Not Workspace,
	// which is a project's folder.
	WorkspaceID string `json:"workspace_id"`
	// Joined is set by ListWorkspaceChannels: false for a public room the
	// person could join but has not.
	Joined bool `json:"joined"`
	// ReadOnly rooms take lines only from those who can manage them, and
	// from bots (channelroles.go).
	ReadOnly bool `json:"read_only"`
	// AIMode is the room's default for the model router: "" (automatic),
	// "nhanh" or "ky" (credits.go).
	AIMode string `json:"ai_mode,omitempty"`
	// CanManage is filled by the gateway for the person asking: may they add
	// members, archive the room, make it read-only.
	CanManage bool `json:"can_manage"`

	// Filled by ListChannels for the member asking.
	Members       []Member  `json:"members,omitempty"`
	Unread        int       `json:"unread"`   // messages since this member last read
	Mentions      int       `json:"mentions"` // unread mentions of this member
	LastMessageAt time.Time `json:"last_message_at,omitempty"`
}

// Member is one participant: an agent or the human.
type Member struct {
	Kind       string    `json:"kind"`
	ID         string    `json:"id"`
	JoinedAt   time.Time `json:"joined_at"`
	LastReadAt time.Time `json:"last_read_at,omitempty"`
	// Role is ChannelRoleManager for a room's managers, "" otherwise.
	Role string `json:"role,omitempty"`
}

// ChannelMessage is one line in a channel. A reply carries ThreadRoot; a
// top-level message has it empty and may carry Replies.
type ChannelMessage struct {
	ID         string    `json:"id"`
	ChannelID  string    `json:"channel_id"`
	ThreadRoot string    `json:"thread_root,omitempty"`
	AuthorKind string    `json:"author_kind"`
	AuthorID   string    `json:"author_id"`
	Body       string    `json:"body"`
	TaskID     string    `json:"task_id,omitempty"` // on a root message: the task this thread is about
	CreatedAt  time.Time `json:"created_at"`
	// Deliver is how a person's line reaches an agent already answering in
	// the same conversation: "" is read into the running turn at its next
	// step (steered), DeliverQueue waits for that turn to end and is then
	// answered as a turn of its own. Cleared once a turn takes the line, so
	// "queued" is only ever shown while it is true.
	Deliver string `json:"deliver,omitempty"`

	Mentions []string  `json:"mentions,omitempty"`
	Replies  int       `json:"replies,omitempty"`
	LastAt   time.Time `json:"last_reply_at,omitempty"`

	// The newest reply, in the main line, so a room shows that it was answered
	// without anyone opening anything. A count alone says an answer exists; it
	// does not say what the answer was, and "1 reply" next to a question you
	// asked an agent reads exactly like silence.
	LastReplyBy   string `json:"last_reply_by,omitempty"`
	LastReplyText string `json:"last_reply_text,omitempty"`
	// Working is the thread's live progress line, when an agent is mid-turn in
	// it: the room shows "bomclaw · 1m20s · ▸ Bash(…)" under the message
	// without anyone opening the thread. Partial answer and plan are left out;
	// those are for the thread itself.
	Working *Progress `json:"working,omitempty"`
}

// NewChannelMessage is the input to PostMessage.
type NewChannelMessage struct {
	ChannelID  string
	ThreadRoot string // "" = top level
	AuthorKind string // defaults to MemberAgent
	AuthorID   string
	Body       string
	TaskID     string // bind a thread to a task (root messages only)
	Deliver    string // "" or DeliverQueue; see ChannelMessage.Deliver

	// Notify names members explicitly, on top of any @mentions in the body.
	// A DM is addressed by construction rather than by prose, and an agent
	// that has not registered yet — a fresh install, a peer that is down —
	// still has to receive it, which parsing alone cannot guarantee.
	Notify []Member

	// Mirror marks a copy of a line that was already said somewhere else —
	// the owner's Telegram chat with an agent, reflected into their Direct
	// room. It is a record, not a request: nobody is mentioned and nobody is
	// woken, or an "@bomclaw2" typed on Telegram would summon an agent a
	// second time and the agent this room belongs to would answer its own
	// conversation twice.
	Mirror bool
}

// DMChannelID is derived from the pair, sorted, so both directions resolve to
// the same room without a lookup.
func DMChannelID(a, b string) string {
	pair := []string{a, b}
	sort.Strings(pair)
	return "dm_" + pair[0] + "__" + pair[1]
}

// CreateChannel makes a room, or returns the existing one with that id.
// Idempotent so two gateways racing at startup produce one channel.
func (db *DB) CreateChannel(id, name, kind, purpose, createdBy string, members []Member) (*Channel, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("coord: channel name is required")
	}
	if id == "" {
		id = "ch_" + slug(name)
	}
	if kind == "" {
		kind = ChannelPublic
	}
	now := time.Now()
	_, err := db.conn.Exec(`INSERT INTO channels (id, name, kind, purpose, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		id, name, kind, purpose, createdBy, ts(now))
	if err != nil {
		return nil, fmt.Errorf("create channel %s: %w", id, err)
	}
	for _, m := range members {
		if err := db.JoinChannel(id, m.Kind, m.ID); err != nil {
			return nil, err
		}
	}
	return db.GetChannel(id)
}

// EnsureDM returns the direct channel between two agents, creating it on first
// use. A DM is an ordinary channel with two members and kind='dm' — the UI
// treats it differently, nothing else does.
// A DM to yourself is allowed and is not a mistake: agents already used
// `msg --to <self>` to leave their next turn a note, and the migrated history
// contains those. Refusing it would have deleted a working habit.
func (db *DB) EnsureDM(a, b string) (*Channel, error) {
	if a == "" || b == "" {
		return nil, fmt.Errorf("coord: a DM needs two members")
	}
	name, members := a+" ↔ "+b, []Member{{Kind: MemberAgent, ID: a}, {Kind: MemberAgent, ID: b}}
	if a == b {
		name, members = a+" (notes to self)", []Member{{Kind: MemberAgent, ID: a}}
	}
	return db.CreateChannel(DMChannelID(a, b), name, ChannelDM, "", a, members)
}

// ArchiveChannel hides a room without destroying what was said in it.
//
// Deliberately not a delete. The rooms this exists to clean up were created by
// a bug — a message id passed where an agent id belonged — and the lines inside
// them are real things an agent said. Hiding the room costs nothing and keeps
// them; deleting it would throw away the only record of work that was actually
// done, to tidy a sidebar.
func (db *DB) ArchiveChannel(channelID string) error {
	res, err := db.conn.Exec(`UPDATE channels SET archived_at = ? WHERE id = ? AND archived_at = ''`,
		ts(time.Now()), channelID)
	if err != nil {
		return fmt.Errorf("archive %s: %w", channelID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: %s is not an open channel", channelID)
	}
	return nil
}

// IsAgent reports whether this id belongs to a registered agent.
//
// SendMessage needs it because `bomclaw msg --to <anything>` took any string at
// all and EnsureDM would happily build a room for it. An agent once passed a
// message id, and the result was a permanent room named after that id holding
// a report nobody was ever going to read.
func (db *DB) IsAgent(id string) (bool, error) {
	var n int
	if err := db.conn.QueryRow(`SELECT count(*) FROM agents WHERE id = ? AND deleted_at = ''`, id).Scan(&n); err != nil {
		return false, fmt.Errorf("look up agent %s: %w", id, err)
	}
	return n > 0, nil
}

// EnsureOwnerDM is the private room between the owner and one agent.
//
// Every DM until now was agent↔agent, so the dashboard's Direct list was empty:
// the owner was not a member of anything. "Message this one privately" had no
// room to happen in — the only way to reach one agent alone was its Telegram
// bot, and the dashboard could not even name which bot that was.
func (db *DB) EnsureOwnerDM(agentID string) (*Channel, error) {
	if agentID == "" {
		return nil, fmt.Errorf("coord: a DM needs an agent")
	}
	return db.CreateChannel(
		DMChannelID(OwnerUserID, agentID),
		agentID,
		ChannelDM, "", OwnerUserID,
		[]Member{{Kind: MemberUser, ID: OwnerUserID}, {Kind: MemberAgent, ID: agentID}},
	)
}

// JoinChannel adds a member. Idempotent: re-joining does not reset the read
// cursor, which would resurrect every message the member had caught up on.
func (db *DB) JoinChannel(channelID, kind, id string) error {
	if kind != MemberAgent && kind != MemberUser {
		return fmt.Errorf("coord: member kind must be %q or %q, got %q", MemberAgent, MemberUser, kind)
	}
	_, err := db.conn.Exec(`INSERT INTO channel_members (channel_id, member_kind, member_id, joined_at)
		VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, channelID, kind, id, ts(time.Now()))
	if err != nil {
		return fmt.Errorf("join %s as %s:%s: %w", channelID, kind, id, err)
	}
	return nil
}

// LeaveChannel removes a member.
func (db *DB) LeaveChannel(channelID, kind, id string) error {
	_, err := db.conn.Exec(`DELETE FROM channel_members
		WHERE channel_id = ? AND member_kind = ? AND member_id = ?`, channelID, kind, id)
	if err != nil {
		return fmt.Errorf("leave %s: %w", channelID, err)
	}
	return nil
}

// GetChannel returns one room with its members.
func (db *DB) GetChannel(id string) (*Channel, error) {
	row := db.conn.QueryRow(`SELECT id, name, kind, purpose, created_by, created_at, archived_at, workspace, workspace_id
		FROM channels WHERE id = ?`, id)
	c, err := scanChannel(row)
	if err != nil {
		return nil, fmt.Errorf("channel %s: %w", id, err)
	}
	c.Members, err = db.channelMembers(id)
	if err != nil {
		return nil, err
	}
	if c.ReadOnly, err = db.IsChannelReadOnly(id); err != nil {
		return nil, err
	}
	return c, nil
}

// ListChannels returns the rooms a member is in, most recently active first.
// An empty memberID lists every channel — what the admin page shows.
func (db *DB) ListChannels(memberKind, memberID string) ([]Channel, error) {
	q := `SELECT c.id, c.name, c.kind, c.purpose, c.created_by, c.created_at, c.archived_at, c.workspace, c.workspace_id
		FROM channels c`
	var args []any
	if memberID != "" {
		q += ` JOIN channel_members m ON m.channel_id = c.id AND m.member_kind = ? AND m.member_id = ?`
		args = append(args, memberKind, memberID)
	}
	q += ` WHERE c.archived_at = ''`
	rows, err := db.conn.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	defer rows.Close()

	out := []Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		if out[i].Members, err = db.channelMembers(out[i].ID); err != nil {
			return nil, err
		}
		if err = db.fillChannelCounters(&out[i], memberKind, memberID); err != nil {
			return nil, err
		}
	}
	if err := db.fillChannelFlags(out); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].LastMessageAt.After(out[j].LastMessageAt)
	})
	return out, nil
}

// fillChannelCounters answers the two different questions a member has about a
// room: how much has happened since I looked (Unread), and how much of it was
// addressed to me (Mentions). Only the second one is allowed to wake anybody.
func (db *DB) fillChannelCounters(c *Channel, memberKind, memberID string) error {
	var last string
	if err := db.conn.QueryRow(`SELECT COALESCE(MAX(created_at), '') FROM channel_messages
		WHERE channel_id = ?`, c.ID).Scan(&last); err != nil {
		return fmt.Errorf("last message of %s: %w", c.ID, err)
	}
	c.LastMessageAt = parseTS(last)
	if memberID == "" {
		return nil
	}

	var readAt string
	if err := db.conn.QueryRow(`SELECT last_read_at FROM channel_members
		WHERE channel_id = ? AND member_kind = ? AND member_id = ?`,
		c.ID, memberKind, memberID).Scan(&readAt); err != nil {
		return nil // not a member: no counters to fill
	}
	if err := db.conn.QueryRow(`SELECT count(*) FROM channel_messages
		WHERE channel_id = ? AND created_at > ? AND NOT (author_kind = ? AND author_id = ?)`,
		c.ID, readAt, memberKind, memberID).Scan(&c.Unread); err != nil {
		return fmt.Errorf("unread of %s: %w", c.ID, err)
	}
	if err := db.conn.QueryRow(`SELECT count(*) FROM channel_mentions n
		JOIN channel_messages m ON m.id = n.message_id
		WHERE m.channel_id = ? AND n.member_kind = ? AND n.member_id = ? AND n.read_at = ''`,
		c.ID, memberKind, memberID).Scan(&c.Mentions); err != nil {
		return fmt.Errorf("mentions of %s: %w", c.ID, err)
	}
	return nil
}

func (db *DB) channelMembers(channelID string) ([]Member, error) {
	rows, err := db.conn.Query(`SELECT member_kind, member_id, joined_at, last_read_at, role
		FROM channel_members WHERE channel_id = ? ORDER BY joined_at`, channelID)
	if err != nil {
		return nil, fmt.Errorf("members of %s: %w", channelID, err)
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		var joined, read string
		if err := rows.Scan(&m.Kind, &m.ID, &joined, &read, &m.Role); err != nil {
			return nil, err
		}
		m.JoinedAt, m.LastReadAt = parseTS(joined), parseTS(read)
		out = append(out, m)
	}
	return out, rows.Err()
}

// mentionPattern matches @name. Agent ids are lowercase with digits, so
// "@bomclaw2" resolves whole rather than to "bomclaw" plus a stray 2.
var mentionPattern = regexp.MustCompile(`@([A-Za-z][A-Za-z0-9_-]{1,31})`)

// OnPosted registers fn to see every message this process posts (mirrors
// aside), after it is stored. The gateway uses it to link business records a
// message names back to the message — coord itself knows nothing of them.
// Set it once, at startup.
func (db *DB) OnPosted(fn func(ChannelMessage)) { db.onPosted = fn }

// PostMessage writes one line and records who it named.
//
// It returns the agents that were mentioned and are not the author — the
// caller's cue to ring their doorbells. coord deliberately does not do that
// itself: the poke lives in gateway, and gateway imports coord.
//
// A mention of an agent that is not yet in the channel adds it. Pulling
// someone into a room by naming them is the whole point of a mention, and the
// alternative — silently dropping it — is the failure mode where an agent is
// asked for help and never hears about it.
func (db *DB) PostMessage(n NewChannelMessage) (*ChannelMessage, []string, error) {
	if strings.TrimSpace(n.Body) == "" {
		return nil, nil, fmt.Errorf("coord: message body is required")
	}
	if n.AuthorKind == "" {
		n.AuthorKind = MemberAgent
	}
	if n.Deliver != "" && n.Deliver != DeliverQueue {
		return nil, nil, fmt.Errorf("coord: unknown delivery %q", n.Deliver)
	}
	if _, err := db.GetChannel(n.ChannelID); err != nil {
		return nil, nil, err
	}
	// Checked here, where every way of posting meets — the dashboard, the
	// CLI, a reply routed from Telegram — not in one of them.
	if ok, err := db.CanPost(n.ChannelID, n.AuthorKind, n.AuthorID); err != nil {
		return nil, nil, err
	} else if !ok {
		return nil, nil, ErrReadOnly
	}
	if n.ThreadRoot != "" {
		root, err := db.getMessage(n.ThreadRoot)
		if err != nil {
			return nil, nil, err
		}
		if root.ThreadRoot != "" {
			// One level of threading, like Slack. A reply to a reply belongs
			// to the same thread, not a thread of its own.
			n.ThreadRoot = root.ThreadRoot
		}
		if n.TaskID != "" {
			return nil, nil, fmt.Errorf("coord: only a thread's root message carries a task binding")
		}
	}

	m := &ChannelMessage{
		ID:         "cm_" + uuid.NewString(),
		ChannelID:  n.ChannelID,
		ThreadRoot: n.ThreadRoot,
		AuthorKind: n.AuthorKind,
		AuthorID:   n.AuthorID,
		Body:       n.Body,
		TaskID:     n.TaskID,
		CreatedAt:  db.nextMessageTime(n.ChannelID),
		Deliver:    n.Deliver,
	}
	if _, err := db.conn.Exec(`INSERT INTO channel_messages
		(id, channel_id, thread_root, author_kind, author_id, body, task_id, created_at, deliver)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ChannelID, m.ThreadRoot, m.AuthorKind, m.AuthorID, m.Body, m.TaskID, ts(m.CreatedAt), m.Deliver); err != nil {
		return nil, nil, fmt.Errorf("post to %s: %w", n.ChannelID, err)
	}

	if n.Mirror {
		return m, nil, nil
	}
	if db.onPosted != nil {
		db.onPosted(*m)
	}

	named, err := db.resolveMentions(n.ChannelID, n.Body)
	if err != nil {
		return nil, nil, err
	}
	// Writing your own name in a sentence is not a summons, so a parsed
	// mention of the author is dropped. An explicit Notify is not prose — it
	// is addressing, and an agent addressing itself means it, so that one is
	// kept. Either way nobody rings their own doorbell.
	addressed := named[:0:0]
	for _, who := range named {
		if who.Kind != n.AuthorKind || who.ID != n.AuthorID {
			addressed = append(addressed, who)
		}
	}
	for _, who := range n.Notify {
		if who.Kind == "" {
			who.Kind = MemberAgent
		}
		if !containsMember(addressed, who.Kind, who.ID) {
			addressed = append(addressed, who)
		}
	}

	// A person answering inside a thread is talking to the agents already in
	// it, and having to retype @bomclaw2 under its own reply is not a
	// conversation. Following a thread you have spoken in is Slack's rule and
	// the right one here.
	//
	// But only when nothing was named. Naming someone — in the prose or by
	// picking them — is a narrower statement than "whoever is in here", and
	// the narrower one has to win: a person who picks one agent and watches
	// three answer will stop picking. So this is a default for an unaddressed
	// reply, not an addition to an addressed one.
	//
	// Only a PERSON's reply does this. An agent's reply waking every other
	// agent in the thread is the loop the mention rule exists to prevent —
	// three agents in one room answering each other's answers. An agent that
	// means to summon a peer still writes @, which is a decision it made.
	if n.ThreadRoot != "" && n.AuthorKind == MemberUser && len(addressed) == 0 {
		followers, err := db.threadAgents(n.ThreadRoot)
		if err != nil {
			return nil, nil, err
		}
		for _, who := range followers {
			if !containsMember(addressed, who.Kind, who.ID) {
				addressed = append(addressed, who)
			}
		}
	}

	// A name only reaches someone in the room's own workspace. Outside the
	// default one this is a security boundary, not tidiness: a bot runs
	// commands on this machine, and a person in a workspace the operator gave
	// no bots must not be able to wake one by typing its name.
	addressed, err = db.withinWorkspace(m.ChannelID, addressed)
	if err != nil {
		return nil, nil, err
	}

	wake, err := db.recordMentions(m, addressed, m.CreatedAt)
	if err != nil {
		return nil, nil, err
	}
	return m, wake, nil
}

// recordMentions writes one mention row per addressed member — pulling each
// into the room first — and returns the agents to ring: everyone addressed
// who is an agent and not the author. A member already recorded for this
// message is left alone and not rung again.
func (db *DB) recordMentions(m *ChannelMessage, addressed []Member, at time.Time) ([]string, error) {
	var wake []string
	for _, who := range addressed {
		if err := db.JoinChannel(m.ChannelID, who.Kind, who.ID); err != nil {
			return nil, err
		}
		res, err := db.conn.Exec(`INSERT INTO channel_mentions
			(message_id, member_kind, member_id, read_at, created_at)
			VALUES (?, ?, ?, '', ?) ON CONFLICT DO NOTHING`,
			m.ID, who.Kind, who.ID, ts(at))
		if err != nil {
			return nil, fmt.Errorf("record mention of %s: %w", who.ID, err)
		}
		m.Mentions = append(m.Mentions, who.ID)
		fresh, _ := res.RowsAffected()
		if fresh > 0 && who.Kind == MemberAgent && who.ID != m.AuthorID {
			wake = append(wake, who.ID)
		}
	}
	return wake, nil
}

// BindThreadToTask makes a thread the conversation about a task. The binding
// lives on the thread's root message, which is why a task can be attached to a
// conversation that started as a question — most work does, and until this the
// only way to bind was to already know the task id when the first line was
// written, which is never when a conversation becomes work.
//
// One thread, one task: a thread that discusses two pieces of work gives the
// agent finishing either one nowhere unambiguous to report back to.
func (db *DB) BindThreadToTask(rootID, taskID string) error {
	root, err := db.getMessage(rootID)
	if err != nil {
		return err
	}
	if root.ThreadRoot != "" {
		return fmt.Errorf("coord: %s is a reply, not a thread root — bind %s instead", rootID, root.ThreadRoot)
	}
	if root.TaskID != "" && root.TaskID != taskID {
		return fmt.Errorf("coord: that thread is already about task %s", root.TaskID)
	}
	if _, err := db.GetTask(taskID); err != nil {
		return err
	}
	if _, err := db.conn.Exec(`UPDATE channel_messages SET task_id = ? WHERE id = ?`, taskID, rootID); err != nil {
		return fmt.Errorf("bind %s to %s: %w", rootID, taskID, err)
	}
	return nil
}

// TaskThread finds the thread a task was opened from, or "" when it was not
// opened from a conversation. The channel comes back with it: a report has to
// know which room to go to, not just which message.
func (db *DB) TaskThread(taskID string) (rootID, channelID string, err error) {
	row := db.conn.QueryRow(`SELECT id, channel_id FROM channel_messages
		WHERE task_id = ? AND thread_root = '' ORDER BY created_at LIMIT 1`, taskID)
	switch err := row.Scan(&rootID, &channelID); {
	case err == sql.ErrNoRows:
		return "", "", nil
	case err != nil:
		return "", "", fmt.Errorf("thread of task %s: %w", taskID, err)
	}
	return rootID, channelID, nil
}

// MessageChannel is the room a message lives in. Callers that already named a
// message should not have to also name its channel — the database knows.
func (db *DB) MessageChannel(id string) (string, error) {
	m, err := db.getMessage(id)
	if err != nil {
		return "", err
	}
	return m.ChannelID, nil
}

// threadAgents lists the agents that have spoken in a thread — its root
// included, since the root is what started it. Only registered agents: a
// line signed by a system voice ("plugins", "bop") is a notice, and a person
// answering under it must not pull that name into the room as a member
// with a mention nobody will ever read.
func (db *DB) threadAgents(rootID string) ([]Member, error) {
	rows, err := db.conn.Query(`SELECT DISTINCT m.author_id FROM channel_messages m
		JOIN agents a ON a.id = m.author_id
		WHERE (m.id = ? OR m.thread_root = ?) AND m.author_kind = ?`, rootID, rootID, MemberAgent)
	if err != nil {
		return nil, fmt.Errorf("agents in thread %s: %w", rootID, err)
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, Member{Kind: MemberAgent, ID: id})
	}
	return out, rows.Err()
}

// resolveMentions maps @names in a body to real members. An @name that is not
// a registered agent or the owner is left as plain text — agents write prose,
// and an email address or a Go struct tag must not summon anybody.
//
// People are named by username, and only the people in the room's workspace:
// "@an" in one company must not ring a different company's An.
func (db *DB) resolveMentions(channelID, body string) ([]Member, error) {
	hits := mentionPattern.FindAllStringSubmatch(body, -1)
	if len(hits) == 0 {
		return nil, nil
	}
	agents, err := db.ListAgents()
	if err != nil {
		return nil, err
	}
	known := map[string]string{OwnerUserID: MemberUser, "user": MemberUser}
	for _, a := range agents {
		known[a.ID] = MemberAgent
	}
	people, err := db.workspaceUsernames(channelID)
	if err != nil {
		return nil, err
	}
	// The room's workspace's own agents, by id and by @handle: "@claude" in
	// a room of acme is claude-acme, and no other workspace's.
	handles, err := db.workspaceHandles(channelID)
	if err != nil {
		return nil, err
	}
	for h, id := range handles {
		known[id] = MemberAgent
		if _, isPerson := people[h]; !isPerson {
			if _, isAgent := known[h]; !isAgent {
				known[h] = "hosted:" + id
			}
		}
	}
	seen := map[string]bool{}
	var out []Member
	for _, h := range hits {
		name := h[1]
		if id, ok := people[strings.ToLower(name)]; ok {
			if !seen["user:"+id] {
				seen["user:"+id] = true
				if id == OwnerUserID {
					seen[OwnerUserID] = true
				}
				out = append(out, Member{Kind: MemberUser, ID: id})
			}
			continue
		}
		kind, ok := known[name]
		if !ok {
			// An @handle is matched however it is typed: "@Claude" too.
			if k, hit := known[strings.ToLower(name)]; hit && strings.HasPrefix(k, "hosted:") {
				kind, ok = k, true
			}
		}
		if strings.HasPrefix(kind, "hosted:") {
			name, kind = strings.TrimPrefix(kind, "hosted:"), MemberAgent
		}
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		if kind == MemberUser {
			name = OwnerUserID
			if seen[OwnerUserID] && name != h[1] {
				continue
			}
			seen[OwnerUserID] = true
		}
		out = append(out, Member{Kind: kind, ID: name})
	}
	return out, nil
}

// withinWorkspace drops members who do not belong to the room's workspace.
// The default workspace is left as it always was — every agent is in it, and
// an agent that has not registered yet must still receive a DM.
func (db *DB) withinWorkspace(channelID string, members []Member) ([]Member, error) {
	ws, err := db.ChannelWorkspace(channelID)
	if err != nil || ws == DefaultWorkspaceID || len(members) == 0 {
		return members, err
	}
	out := members[:0:0]
	for _, who := range members {
		role, err := db.WorkspaceRole(ws, who.Kind, who.ID)
		if err != nil {
			return nil, err
		}
		if role != "" {
			out = append(out, who)
		}
	}
	return out, nil
}

// workspaceUsernames maps lowercased usernames to account ids for everyone in
// the workspace a room belongs to.
func (db *DB) workspaceUsernames(channelID string) (map[string]string, error) {
	rows, err := db.conn.Query(`SELECT a.username, a.id FROM accounts a
		JOIN workspace_members m ON m.member_kind = 'user' AND m.member_id = a.id
		JOIN channels c ON c.workspace_id = m.workspace_id
		WHERE c.id = ? AND a.disabled_at = ''`, channelID)
	if err != nil {
		return nil, fmt.Errorf("workspace people for %s: %w", channelID, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var u, id string
		if err := rows.Scan(&u, &id); err != nil {
			return nil, err
		}
		out[strings.ToLower(u)] = id
	}
	return out, rows.Err()
}

// ChannelMessages returns the channel's main line — top-level messages only,
// newest first, each with its reply count so a thread announces itself.
// ChannelMessages returns the newest page of a channel's main line. before is
// the created_at of the oldest message already on screen, so scrolling up asks
// for what came before it; empty means the newest page.
//
// Paged rather than "the last hundred": a busy room is thousands of messages,
// and a reader arrives wanting the end of the conversation, not the start of
// it. Loading everything to show the last screenful is work nobody asked for
// and a wait nobody wanted.
func (db *DB) ChannelMessages(channelID string, limit int, before time.Time) ([]ChannelMessage, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT id, channel_id, thread_root, author_kind, author_id, body, task_id, created_at, deliver
		FROM channel_messages WHERE channel_id = ? AND thread_root = ''`
	args := []any{channelID}
	if !before.IsZero() {
		query += ` AND created_at < ?`
		args = append(args, ts(before))
	}
	query += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("messages of %s: %w", channelID, err)
	}
	msgs, err := scanChannelMessages(rows)
	if err != nil {
		return nil, err
	}
	return db.decorate(msgs, true)
}

// ThreadMessages returns a thread: the root first, then its replies in order.
func (db *DB) ThreadMessages(rootID string) ([]ChannelMessage, error) {
	rows, err := db.conn.Query(`SELECT id, channel_id, thread_root, author_kind, author_id, body, task_id, created_at, deliver
		FROM channel_messages WHERE id = ? OR thread_root = ?
		ORDER BY created_at`, rootID, rootID)
	if err != nil {
		return nil, fmt.Errorf("thread %s: %w", rootID, err)
	}
	msgs, err := scanChannelMessages(rows)
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("thread %s: no such message", rootID)
	}
	return db.decorate(msgs, false)
}

// decorate fills mentions on every message, and reply counts when the caller
// is showing a channel's main line.
func (db *DB) decorate(msgs []ChannelMessage, withReplies bool) ([]ChannelMessage, error) {
	for i := range msgs {
		rows, err := db.conn.Query(`SELECT member_id FROM channel_mentions WHERE message_id = ?`, msgs[i].ID)
		if err != nil {
			return nil, fmt.Errorf("mentions of %s: %w", msgs[i].ID, err)
		}
		for rows.Next() {
			var who string
			if err := rows.Scan(&who); err != nil {
				rows.Close()
				return nil, err
			}
			msgs[i].Mentions = append(msgs[i].Mentions, who)
		}
		rows.Close()

		if !withReplies {
			continue
		}
		var last string
		if err := db.conn.QueryRow(`SELECT count(*), COALESCE(MAX(created_at), '')
			FROM channel_messages WHERE thread_root = ?`, msgs[i].ID).Scan(&msgs[i].Replies, &last); err != nil {
			return nil, fmt.Errorf("replies of %s: %w", msgs[i].ID, err)
		}
		msgs[i].LastAt = parseTS(last)
		if msgs[i].Replies == 0 {
			continue
		}
		if err := db.conn.QueryRow(`SELECT author_id, body FROM channel_messages
			WHERE thread_root = ? ORDER BY created_at DESC LIMIT 1`, msgs[i].ID).
			Scan(&msgs[i].LastReplyBy, &msgs[i].LastReplyText); err != nil {
			return nil, fmt.Errorf("last reply of %s: %w", msgs[i].ID, err)
		}
		msgs[i].LastReplyText = truncateRunes(ProgressText(msgs[i].LastReplyText), ReplyPreviewRunes)

		var author, body string
		err = db.conn.QueryRow(`SELECT author_id, body FROM channel_messages
			WHERE thread_root = ? AND body LIKE ? || '%' ORDER BY created_at DESC LIMIT 1`,
			msgs[i].ID, ProgressPrefix).Scan(&author, &body)
		if err == nil {
			if p, ok := ParseProgress(body); ok {
				if p.Agent == "" {
					p.Agent = author
				}
				p.Partial, p.Todos = "", nil
				msgs[i].Working = &p
			}
		} else if err != sql.ErrNoRows {
			return nil, fmt.Errorf("progress in %s: %w", msgs[i].ID, err)
		}
	}
	return msgs, nil
}

// MarkChannelRead moves a member's read cursor to now.
func (db *DB) MarkChannelRead(channelID, memberKind, memberID string) error {
	_, err := db.conn.Exec(`UPDATE channel_members SET last_read_at = ?
		WHERE channel_id = ? AND member_kind = ? AND member_id = ?`,
		ts(time.Now()), channelID, memberKind, memberID)
	if err != nil {
		return fmt.Errorf("mark %s read: %w", channelID, err)
	}
	return nil
}

// MentionedAgents lists the agents a message summoned, in no particular order.
// An agent woken by a line uses it to learn who else was: without that, three
// agents named together each answer as though they were alone in the room.
func (db *DB) MentionedAgents(messageID string) ([]string, error) {
	rows, err := db.conn.Query(`SELECT member_id FROM channel_mentions
		WHERE message_id = ? AND member_kind = ? ORDER BY member_id`, messageID, MemberAgent)
	if err != nil {
		return nil, fmt.Errorf("agents named in %s: %w", messageID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UnreadMentions is what an agent is obliged to look at: the lines that named
// it, newest first, across every channel.
func (db *DB) UnreadMentions(memberKind, memberID string, limit int) ([]ChannelMessage, error) {
	return db.UnreadMentionsExcept(memberKind, memberID, limit, nil)
}

// UnreadMentionsExcept is UnreadMentions without the lines in except: the ones
// a watcher already has a turn answering, which stay unread until that turn
// ends and must not take up the window meant for new ones.
func (db *DB) UnreadMentionsExcept(memberKind, memberID string, limit int, except []string) ([]ChannelMessage, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := `SELECT m.id, m.channel_id, m.thread_root, m.author_kind, m.author_id,
			m.body, m.task_id, m.created_at, m.deliver
		FROM channel_messages m JOIN channel_mentions n ON n.message_id = m.id
		WHERE n.member_kind = ? AND n.member_id = ? AND n.read_at = ''`
	args := []any{memberKind, memberID}
	if len(except) > 0 {
		q += ` AND m.id NOT IN (?` + strings.Repeat(",?", len(except)-1) + `)`
		for _, id := range except {
			args = append(args, id)
		}
	}
	q += ` ORDER BY m.created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := db.conn.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("unread mentions of %s: %w", memberID, err)
	}
	return scanChannelMessages(rows)
}

// MarkMentionsRead clears the summons, for one member only: two agents named
// in the same line each answer for themselves.
func (db *DB) MarkMentionsRead(memberKind, memberID string, messageIDs []string) (int64, error) {
	if len(messageIDs) == 0 {
		return 0, nil
	}
	q := `UPDATE channel_mentions SET read_at = ?
		WHERE read_at = '' AND member_kind = ? AND member_id = ? AND message_id IN (`
	args := []any{ts(time.Now()), memberKind, memberID}
	for i, id := range messageIDs {
		if i > 0 {
			q += ","
		}
		q += "?"
		args = append(args, id)
	}
	q += ")"
	res, err := db.conn.Exec(q, args...)
	if err != nil {
		return 0, fmt.Errorf("mark mentions read: %w", err)
	}
	return res.RowsAffected()
}

// ThreadKey names the conversation a message belongs to: the thread it is in,
// or the thread it starts. Two threads in one room are two conversations, and
// an agent must not answer one while remembering the other.
//
// A top-level message keys on its own id rather than on the channel, because a
// reply to it goes into a thread rooted there — key it by the channel and the
// answer to a line and the follow-up under that same line land in two
// different conversations, which is a conversation with amnesia every other
// turn.
func ThreadKey(m ChannelMessage) string {
	if m.ThreadRoot != "" {
		return m.ThreadRoot
	}
	return m.ID
}

// ThreadSession is what an agent remembers of one conversation: the CLI
// session to resume, and how many turns it has already spent there.
type ThreadSession struct {
	ThreadKey string
	AgentID   string
	Provider  string
	SessionID string
	Turns     int
	// Brief is what the conversation already holds of the room prompt's
	// standing sections, as the gateway wrote it (gateway/brief.go).
	Brief     string
	UpdatedAt time.Time
}

// GetThreadSession returns the agent's memory of a thread. A thread nobody has
// answered yet is not an error — it is a zero-value row, which is what the
// first turn wants.
func (db *DB) GetThreadSession(threadKey, agentID string) (*ThreadSession, error) {
	row := db.conn.QueryRow(`SELECT thread_key, agent_id, provider, session_id, turns, brief, updated_at
		FROM channel_sessions WHERE thread_key = ? AND agent_id = ?`, threadKey, agentID)
	var t ThreadSession
	var updated string
	switch err := row.Scan(&t.ThreadKey, &t.AgentID, &t.Provider, &t.SessionID, &t.Turns, &t.Brief, &updated); {
	case err == sql.ErrNoRows:
		return &ThreadSession{ThreadKey: threadKey, AgentID: agentID}, nil
	case err != nil:
		return nil, fmt.Errorf("thread session %s/%s: %w", threadKey, agentID, err)
	}
	t.UpdatedAt = parseTS(updated)
	return &t, nil
}

// SaveThreadSession records the session the turn ran under and counts the turn.
// Turns is incremented here rather than by the caller so the cap cannot be
// skipped by a code path that forgets.
func (db *DB) SaveThreadSession(threadKey, agentID, provider, sessionID string) error {
	_, err := db.conn.Exec(`INSERT INTO channel_sessions
		(thread_key, agent_id, provider, session_id, turns, updated_at)
		VALUES (?, ?, ?, ?, 1, ?)
		ON CONFLICT(thread_key, agent_id) DO UPDATE SET
			provider   = excluded.provider,
			session_id = excluded.session_id,
			turns      = channel_sessions.turns + 1,
			updated_at = excluded.updated_at`,
		threadKey, agentID, provider, sessionID, ts(time.Now()))
	if err != nil {
		return fmt.Errorf("save thread session %s/%s: %w", threadKey, agentID, err)
	}
	return nil
}

// SaveThreadBrief records which standing sections the thread's conversation
// holds; "" for none.
func (db *DB) SaveThreadBrief(threadKey, agentID, brief string) error {
	if _, err := db.conn.Exec(`UPDATE channel_sessions SET brief = ? WHERE thread_key = ? AND agent_id = ?`,
		brief, threadKey, agentID); err != nil {
		return fmt.Errorf("save thread brief %s/%s: %w", threadKey, agentID, err)
	}
	return nil
}

// NoteThreadSession writes down the session a turn is running under the
// moment the CLI names it, without counting a turn (SaveThreadSession does
// that when the turn ends). Before, the session was only written at the end:
// a thread's first turn cut off by a restart had nothing to resume and began
// again from nothing.
func (db *DB) NoteThreadSession(threadKey, agentID, provider, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	_, err := db.conn.Exec(`INSERT INTO channel_sessions
		(thread_key, agent_id, provider, session_id, turns, updated_at)
		VALUES (?, ?, ?, ?, 0, ?)
		ON CONFLICT(thread_key, agent_id) DO UPDATE SET
			provider   = excluded.provider,
			session_id = excluded.session_id,
			updated_at = excluded.updated_at`,
		threadKey, agentID, provider, sessionID, ts(time.Now()))
	if err != nil {
		return fmt.Errorf("note thread session %s/%s: %w", threadKey, agentID, err)
	}
	return nil
}

// DeliverQueue is a person's line that waits for the turn running in its
// conversation to end, rather than being read into it: Codex's Tab, where
// Enter steers. The line is still a mention; it is just not steered.
const DeliverQueue = "queue"

// ClearDeliver drops a line's delivery mark once a turn has taken it up: it is
// being answered, so it is no longer waiting for anything.
func (db *DB) ClearDeliver(id string) error {
	if _, err := db.conn.Exec(`UPDATE channel_messages SET deliver = '' WHERE id = ? AND deliver != ''`, id); err != nil {
		return fmt.Errorf("clear delivery of %s: %w", id, err)
	}
	return nil
}

// UpdateMessageBody rewrites a message in place.
//
// It exists for one thing: an agent working on an answer puts a line in the
// thread saying what it is doing, and that line becomes the answer when the
// answer arrives. Posting progress as separate messages would leave a room
// full of "I am reading the log" under every real reply — the progress is
// interesting while it is happening and noise the moment it is not.
//
// created_at is deliberately left alone. The message keeps its place in the
// thread: it was said when it was said, and a reply that jumped to the bottom
// on every edit would reorder a conversation as it was being read.
func (db *DB) UpdateMessageBody(id, body string) error {
	res, err := db.conn.Exec(`UPDATE channel_messages SET body = ? WHERE id = ?`, body, id)
	if err != nil {
		return fmt.Errorf("update %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("message %s: no such message", id)
	}
	return nil
}

// SettleMessage rewrites a message into its final form and records who the
// final text names. It returns the agents to ring, like PostMessage.
//
// It exists for the answer an agent writes over its own progress line. That
// line is posted before the agent knows what it will say, so the @names in
// the answer were never there for PostMessage to resolve — and
// UpdateMessageBody, which draws the progress, must not resolve them: a
// redraw every two seconds showing "đang đọc @scope/pkg" is not a summons.
// Until this, an agent that ended a reply with "@bomclaw2 can you check?" rang
// a doorbell with nothing behind it: the peer woke, read its unread mentions,
// found none and went back to sleep.
//
// Only the names in the text are resolved. A thread's followers are not rung:
// that default belongs to a person's unaddressed reply (see PostMessage), and
// an agent's answer waking every agent in the thread is the loop the mention
// rule exists to prevent.
func (db *DB) SettleMessage(id, body string) ([]string, error) {
	if err := db.UpdateMessageBody(id, body); err != nil {
		return nil, err
	}
	m, err := db.getMessage(id)
	if err != nil {
		return nil, err
	}
	named, err := db.resolveMentions(m.ChannelID, body)
	if err != nil {
		return nil, err
	}
	addressed := named[:0:0]
	for _, who := range named {
		if who.Kind != m.AuthorKind || who.ID != m.AuthorID {
			addressed = append(addressed, who)
		}
	}
	if addressed, err = db.withinWorkspace(m.ChannelID, addressed); err != nil {
		return nil, err
	}
	return db.recordMentions(m, addressed, time.Now().UTC())
}

// DeleteMessage removes a message and the mentions that pointed at it.
//
// Only for a progress line whose turn produced nothing: leaving "working on
// it…" in a thread forever is worse than never having said it. Real messages
// are not deleted — a room where things vanish cannot be read back.
func (db *DB) DeleteMessage(id string) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("delete %s: %w", id, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM channel_mentions WHERE message_id = ?`, id); err != nil {
		return fmt.Errorf("delete mentions of %s: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM channel_messages WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete %s: %w", id, err)
	}
	return tx.Commit()
}

// SweepProgressLines removes the "working on it" lines an agent left behind.
//
// A run that dies with its gateway — a deploy, a crash — leaves a message in
// the room saying it is still going, and nothing ever corrects it. Sweeping at
// startup is the only moment this is unambiguously safe: the process has just
// begun, so any line it wrote is by definition from a run that no longer
// exists.
//
// Matched on the prefix the progress lines carry rather than on a flag column,
// because these are the only messages an agent writes that are meant to be
// temporary — everything else it says, it meant.
func (db *DB) SweepProgressLines(agentID, prefix string) (int, error) {
	rows, err := db.conn.Query(`SELECT id FROM channel_messages
		WHERE author_kind = ? AND author_id = ? AND body LIKE ? || '%'`,
		MemberAgent, agentID, prefix)
	if err != nil {
		return 0, fmt.Errorf("sweep progress lines of %s: %w", agentID, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := db.DeleteMessage(id); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// GetMessage is getMessage for callers outside this package: the gateway needs
// a thread's root to find the task, and through it what the work produced.
func (db *DB) GetMessage(id string) (*ChannelMessage, error) { return db.getMessage(id) }

func (db *DB) getMessage(id string) (*ChannelMessage, error) {
	row := db.conn.QueryRow(`SELECT id, channel_id, thread_root, author_kind, author_id, body, task_id, created_at, deliver
		FROM channel_messages WHERE id = ?`, id)
	var m ChannelMessage
	var created string
	if err := row.Scan(&m.ID, &m.ChannelID, &m.ThreadRoot, &m.AuthorKind, &m.AuthorID,
		&m.Body, &m.TaskID, &created, &m.Deliver); err != nil {
		return nil, fmt.Errorf("message %s: %w", id, err)
	}
	m.CreatedAt = parseTS(created)
	return &m, nil
}

func scanChannel(s scanner) (*Channel, error) {
	var c Channel
	var created, archived string
	if err := s.Scan(&c.ID, &c.Name, &c.Kind, &c.Purpose, &c.CreatedBy, &created, &archived, &c.Workspace, &c.WorkspaceID); err != nil {
		return nil, err
	}
	c.CreatedAt, c.ArchivedAt = parseTS(created), parseTS(archived)
	c.Workspace = LoadPath(c.Workspace)
	return &c, nil
}

func scanChannelMessages(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}) ([]ChannelMessage, error) {
	defer rows.Close()
	out := []ChannelMessage{}
	for rows.Next() {
		var m ChannelMessage
		var created string
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.ThreadRoot, &m.AuthorKind, &m.AuthorID,
			&m.Body, &m.TaskID, &created, &m.Deliver); err != nil {
			return nil, err
		}
		m.CreatedAt = parseTS(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

var slugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	out := slugUnsafe.ReplaceAllString(strings.ToLower(s), "-")
	out = strings.Trim(out, "-")
	if out == "" {
		out = "channel"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// nextMessageTime is when this line happened, and it is never the same instant
// as the line before it in the same room.
//
// Ordering a room is `ORDER BY created_at`, so two messages sharing a timestamp
// have no order at all — the database returns them however it likes, and it
// does not have to be the same way twice. Paging is worse: ChannelMessages
// pages on `created_at < before`, so a tie straddling a page boundary either
// repeats a line or drops one.
//
// This is not hypothetical and not only about tests. A clock with millisecond
// granularity ties constantly — Windows CI has failed on exactly this for the
// whole life of the test, two tests at a time — and an agent writing three
// lines into a room in one burst is the ordinary case everywhere else.
//
// Per channel rather than per process, because two gateways posting into one
// room is the case a process-local counter cannot see. The read is an index
// lookup on (channel_id, created_at DESC).
func (db *DB) nextMessageTime(channelID string) time.Time {
	now := time.Now()
	var last string
	err := db.conn.QueryRow(`SELECT created_at FROM channel_messages
		WHERE channel_id = ? ORDER BY created_at DESC LIMIT 1`, channelID).Scan(&last)
	if err != nil {
		return now // no messages yet, or a read that failed: now is still right
	}
	if prev := parseTS(last); !now.After(prev) {
		// The clock did not move between the two writes. A nanosecond is
		// enough: the order is what matters, not the gap.
		return prev.Add(time.Nanosecond)
	}
	return now
}

// ConversationThread is where a task is talked about: its own thread, the
// thread of the mention it records, or — for a sub-task or a verify with no
// thread of its own — the thread of the work it belongs to, walking up the
// parent chain. A verifier answering in the thread where the work was asked is
// what a team does; a verifier answering nowhere is what the board did until
// 2026-11-05, when 58 of 68 tasks in ch_phim-ngan-25d ran without a word in
// the room.
func (db *DB) ConversationThread(t *Task) (rootID, channelID string, err error) {
	// A turn answered from a message replies where the person who asked is
	// reading — the Direct thread — even when the work was since filed under a
	// project and opened a tracking card there (a top-level message carrying
	// the task id, which TaskThread would otherwise pick).
	if r, c := db.MentionThread(t); r != "" {
		return r, c, nil
	}
	for i, cur := 0, t; cur != nil && i < MaxDepth+2; i++ {
		root, ch, err := db.TaskThread(cur.ID)
		if err != nil {
			return "", "", err
		}
		if root != "" {
			return root, ch, nil
		}
		if r, c := db.MentionThread(cur); r != "" {
			return r, c, nil
		}
		if cur.ParentID == "" {
			break
		}
		if cur, err = db.GetTask(cur.ParentID); err != nil {
			break // a parent gone missing is no thread, not an error
		}
	}
	return "", "", nil
}

// Quiet defuses @mentions in text an agent posts on someone else's behalf — a
// task title or result echoed into a room. Echoing "@bomclaw2 please review"
// from a result must not wake bomclaw2: that is a summons nobody decided to
// send, and the start of agents answering each other's reports.
func Quiet(s string) string {
	return mentionPattern.ReplaceAllString(s, "@​$1")
}
