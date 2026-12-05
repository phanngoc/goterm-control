package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Where the tokens go: every model call in the trace store, put down to the
// room it was for and the person who asked for it.
//
// A call is attributed through the root of its trace:
//
//   - a room turn's root carries "channel:<id>" and "message:<id>" tags; the
//     room is the channel and whoever wrote that message asked for it;
//   - a task run's root is found through task_runs.trace_id; the room is the
//     task's and whoever created the task asked for it;
//   - a scheduled run carries "schedule-name:<name>";
//   - anything else — a Telegram or dashboard chat turn, a memory flush — is
//     the operator's own conversation with the agent.
//
// Only what the trace store still holds is counted: runs older than the trace
// retention are gone, and so is their cost.

// BurnUsage is what a set of model calls consumed.
type BurnUsage struct {
	Calls      int     `json:"calls"`
	Input      int     `json:"input_tokens"`
	Output     int     `json:"output_tokens"`
	CacheRead  int     `json:"cache_read_tokens"`
	CacheWrite int     `json:"cache_write_tokens"`
	CostUSD    float64 `json:"cost_usd"`
}

// Tokens is every token the calls moved, cached or not.
func (u BurnUsage) Tokens() int { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

func (u *BurnUsage) add(o BurnUsage) {
	u.Calls += o.Calls
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
	u.CostUSD += o.CostUSD
}

// BurnShare is one slice of a whole: a requester within a room, a room within
// a requester, an agent.
type BurnShare struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	BurnUsage
}

// BurnBucket is one room (or one kind of conversation) and who burnt in it.
type BurnBucket struct {
	Key         string      `json:"key"`  // channel id, or "chat" / "schedule:<name>"
	Kind        string      `json:"kind"` // room | dm | chat | schedule | other
	Label       string      `json:"label"`
	WorkspaceID string      `json:"workspace_id,omitempty"`
	Archived    bool        `json:"archived,omitempty"`
	ByRequester []BurnShare `json:"by_requester"`
	ByAgent     []BurnShare `json:"by_agent"`
	BurnUsage
}

// BurnRequester is one person (or agent, or schedule) and the rooms they
// burnt in.
type BurnRequester struct {
	Key       string      `json:"key"` // user:<id> | agent:<id> | schedule | owner
	Label     string      `json:"label"`
	ByChannel []BurnShare `json:"by_channel"`
	BurnUsage
}

// BurnDay is one day's total.
type BurnDay struct {
	Day string `json:"day"` // YYYY-MM-DD, local time
	BurnUsage
}

// Burn is the whole picture since a moment.
type Burn struct {
	Since      time.Time       `json:"since"`
	Oldest     time.Time       `json:"oldest,omitempty"` // the oldest call still in the store
	Total      BurnUsage       `json:"total"`
	Channels   []BurnBucket    `json:"channels"`
	Requesters []BurnRequester `json:"requesters"`
	Days       []BurnDay       `json:"days"`
}

type burnCall struct {
	agent   string
	usage   BurnUsage
	tags    string
	rootTyp string
	trace   string
	started time.Time
}

// BurnSince adds up every model call since since. channelID, when not empty,
// keeps only that room.
func (db *DB) BurnSince(since time.Time, channelID string) (*Burn, error) {
	rows, err := db.conn.Query(`SELECT r.agent_id, r.input_tokens, r.output_tokens, r.cache_read_tokens,
			r.cache_write_tokens, r.cost_usd, COALESCE(root.tags, ''), COALESCE(root.run_type, ''), r.trace_id, r.started_at
		FROM runs r LEFT JOIN runs root ON root.id = r.trace_id
		WHERE r.run_type IN (?, ?) AND r.started_at >= ?`, RunTypeLLM, RunTypeMemory, ts(since))
	if err != nil {
		return nil, fmt.Errorf("burn: %w", err)
	}
	var calls []burnCall
	for rows.Next() {
		var c burnCall
		var started string
		if err := rows.Scan(&c.agent, &c.usage.Input, &c.usage.Output, &c.usage.CacheRead, &c.usage.CacheWrite,
			&c.usage.CostUSD, &c.tags, &c.rootTyp, &c.trace, &started); err != nil {
			rows.Close()
			return nil, err
		}
		c.usage.Calls = 1
		c.started = parseTS(started)
		calls = append(calls, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := &Burn{Since: since, Channels: []BurnBucket{}, Requesters: []BurnRequester{}, Days: []BurnDay{}}
	var oldest string
	if err := db.conn.QueryRow(`SELECT COALESCE(MIN(started_at), '') FROM runs WHERE run_type IN (?, ?)`,
		RunTypeLLM, RunTypeMemory).Scan(&oldest); err == nil && oldest != "" {
		out.Oldest = parseTS(oldest)
	}

	at := newBurnAttributor(db)
	buckets := map[string]*BurnBucket{}
	bucketReq := map[string]map[string]*BurnShare{}
	bucketAgent := map[string]map[string]*BurnShare{}
	reqs := map[string]*BurnRequester{}
	reqChan := map[string]map[string]*BurnShare{}
	days := map[string]*BurnDay{}

	for _, c := range calls {
		where, who := at.attribute(c)
		if channelID != "" && where.key != channelID {
			continue
		}
		out.Total.add(c.usage)

		b := buckets[where.key]
		if b == nil {
			b = &BurnBucket{Key: where.key, Kind: where.kind, Label: where.label, WorkspaceID: where.workspace, Archived: where.archived}
			buckets[where.key] = b
			bucketReq[where.key] = map[string]*BurnShare{}
			bucketAgent[where.key] = map[string]*BurnShare{}
		}
		b.add(c.usage)
		share(bucketReq[where.key], who.key, who.label).add(c.usage)
		share(bucketAgent[where.key], c.agent, c.agent).add(c.usage)

		r := reqs[who.key]
		if r == nil {
			r = &BurnRequester{Key: who.key, Label: who.label}
			reqs[who.key] = r
			reqChan[who.key] = map[string]*BurnShare{}
		}
		r.add(c.usage)
		share(reqChan[who.key], where.key, where.label).add(c.usage)

		day := c.started.Local().Format("2006-01-02")
		d := days[day]
		if d == nil {
			d = &BurnDay{Day: day}
			days[day] = d
		}
		d.add(c.usage)
	}

	for k, b := range buckets {
		b.ByRequester = sortedShares(bucketReq[k])
		b.ByAgent = sortedShares(bucketAgent[k])
		out.Channels = append(out.Channels, *b)
	}
	sort.Slice(out.Channels, func(i, j int) bool { return out.Channels[i].CostUSD > out.Channels[j].CostUSD })
	for k, r := range reqs {
		r.ByChannel = sortedShares(reqChan[k])
		out.Requesters = append(out.Requesters, *r)
	}
	sort.Slice(out.Requesters, func(i, j int) bool { return out.Requesters[i].CostUSD > out.Requesters[j].CostUSD })
	for _, d := range days {
		out.Days = append(out.Days, *d)
	}
	sort.Slice(out.Days, func(i, j int) bool { return out.Days[i].Day < out.Days[j].Day })
	return out, nil
}

func share(m map[string]*BurnShare, key, label string) *BurnShare {
	s := m[key]
	if s == nil {
		s = &BurnShare{Key: key, Label: label}
		m[key] = s
	}
	return s
}

func sortedShares(m map[string]*BurnShare) []BurnShare {
	out := make([]BurnShare, 0, len(m))
	for _, s := range m {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CostUSD > out[j].CostUSD })
	return out
}

type burnWhere struct {
	key, kind, label, workspace string
	archived                    bool
}

type burnWho struct{ key, label string }

// burnAttributor remembers what it looked up: a room's many calls share one
// channel, one message author, one task.
type burnAttributor struct {
	db       *DB
	channels map[string]burnWhere
	authors  map[string]burnWho
	tasks    map[string]*burnTask
	people   map[string]string
}

type burnTask struct {
	channel, createdBy string
}

func newBurnAttributor(db *DB) *burnAttributor {
	return &burnAttributor{db: db, channels: map[string]burnWhere{}, authors: map[string]burnWho{},
		tasks: map[string]*burnTask{}, people: map[string]string{}}
}

// The operator's own conversations: Telegram, the dashboard chat, flushes.
var (
	burnChat  = burnWhere{key: "chat", kind: "chat", label: "Chat trực tiếp với agent (Telegram, dashboard)"}
	burnOwner = burnWho{key: "user:" + OwnerUserID}
)

func (a *burnAttributor) attribute(c burnCall) (burnWhere, burnWho) {
	var channel, message, schedule string
	for _, t := range splitTags(c.tags) {
		switch {
		case strings.HasPrefix(t, "channel:"):
			channel = strings.TrimPrefix(t, "channel:")
		case strings.HasPrefix(t, "message:"):
			message = strings.TrimPrefix(t, "message:")
		case strings.HasPrefix(t, "schedule-name:"):
			schedule = strings.TrimPrefix(t, "schedule-name:")
		}
	}
	owner := burnWho{key: burnOwner.key, label: a.person(MemberUser, OwnerUserID)}
	switch {
	case channel != "":
		who := owner
		if message != "" {
			who = a.author(message)
		}
		return a.channel(channel), who
	case c.rootTyp == RunTypeTask:
		if t := a.task(c.trace); t != nil {
			where := burnWhere{key: "task", kind: "other", label: "Task không thuộc phòng nào"}
			if t.channel != "" {
				where = a.channel(t.channel)
			}
			return where, a.creator(t.createdBy)
		}
		return burnWhere{key: "task", kind: "other", label: "Task không thuộc phòng nào"}, owner
	case schedule != "":
		return burnWhere{key: "schedule:" + schedule, kind: "schedule", label: "Lịch: " + schedule},
			burnWho{key: "schedule", label: "Lịch tự động"}
	}
	return burnChat, owner
}

func splitTags(raw string) []string {
	raw = strings.Trim(strings.TrimSpace(raw), "[]")
	if raw == "" {
		return nil
	}
	var out []string
	for _, t := range strings.Split(raw, ",") {
		if t = strings.Trim(strings.TrimSpace(t), `"`); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (a *burnAttributor) channel(id string) burnWhere {
	if w, ok := a.channels[id]; ok {
		return w
	}
	w := burnWhere{key: id, kind: "room", label: "#" + id}
	var name, kind, archived, ws string
	if err := a.db.conn.QueryRow(`SELECT name, kind, archived_at, workspace_id FROM channels WHERE id = ?`, id).
		Scan(&name, &kind, &archived, &ws); err == nil {
		w.workspace, w.archived = ws, archived != ""
		if kind == ChannelDM {
			w.kind, w.label = "dm", "DM "+strings.ReplaceAll(strings.TrimPrefix(id, "dm_"), "__", " ↔ ")
		} else {
			w.label = "#" + name
		}
	}
	a.channels[id] = w
	return w
}

func (a *burnAttributor) author(messageID string) burnWho {
	if w, ok := a.authors[messageID]; ok {
		return w
	}
	var kind, id string
	w := burnWho{key: burnOwner.key, label: a.person(MemberUser, OwnerUserID)}
	if err := a.db.conn.QueryRow(`SELECT author_kind, author_id FROM channel_messages WHERE id = ?`, messageID).
		Scan(&kind, &id); err == nil && id != "" {
		w = burnWho{key: kind + ":" + id, label: a.person(kind, id)}
	}
	a.authors[messageID] = w
	return w
}

// creator names whoever created a task: an account, an agent, or a schedule.
func (a *burnAttributor) creator(createdBy string) burnWho {
	switch {
	case createdBy == "" || createdBy == OwnerUserID:
		return burnWho{key: burnOwner.key, label: a.person(MemberUser, OwnerUserID)}
	case strings.HasPrefix(createdBy, "u_"):
		return burnWho{key: "user:" + createdBy, label: a.person(MemberUser, createdBy)}
	case strings.HasPrefix(createdBy, "schedule"):
		return burnWho{key: "schedule", label: "Lịch tự động"}
	}
	if ok, _ := a.db.IsAgent(createdBy); ok {
		return burnWho{key: "agent:" + createdBy, label: createdBy + " (agent)"}
	}
	label := createdBy
	switch createdBy {
	case "system":
		label = "Hệ thống (tự động)"
	case "bench":
		label = "Bench (đo agent)"
	}
	return burnWho{key: "other:" + createdBy, label: label}
}

func (a *burnAttributor) task(traceID string) *burnTask {
	if t, ok := a.tasks[traceID]; ok {
		return t
	}
	var t *burnTask
	var ch, by string
	err := a.db.conn.QueryRow(`SELECT t.channel_id, t.created_by FROM task_runs tr JOIN tasks t ON t.id = tr.task_id
		WHERE tr.trace_id = ? LIMIT 1`, traceID).Scan(&ch, &by)
	if err == nil {
		t = &burnTask{channel: ch, createdBy: by}
	} else if !errors.Is(err, sql.ErrNoRows) {
		t = nil
	}
	a.tasks[traceID] = t
	return t
}

func (a *burnAttributor) person(kind, id string) string {
	key := kind + ":" + id
	if l, ok := a.people[key]; ok {
		return l
	}
	l := id
	if kind == MemberAgent {
		l = id + " (agent)"
	} else if acct, err := a.db.AccountByID(id); err == nil && acct != nil {
		l = acct.Name()
		if acct.PlatformAdmin {
			l += " (superadmin)"
		}
	}
	a.people[key] = l
	return l
}
