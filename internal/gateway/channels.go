package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// RPC for the shared channels and for artifacts.
//
// The dashboard is the human's seat in the room, so unless a call says
// otherwise it acts as the owner — not as this gateway's agent. The old
// Messages tab could only speak as an agent, which is why the human's own
// words never appeared in the agents' history at all.

// --- channels --------------------------------------------------------------

type channelsListParams struct {
	// As selects whose view this is: "user" (the dashboard's own seat, the
	// default), "agent" for this gateway's agent, or "all" for every channel.
	As string `json:"as,omitempty"`
}

func handleChannelsList(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelsListParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	// A signed-in person sees their workspace: the rooms they are in and the
	// public ones they could join. "all" stays the operator's machine-wide
	// view.
	if me := auth.IdentityFrom(ctx); me != nil && !(me.PlatformAdmin && p.As == "all") {
		if me.WorkspaceID == "" {
			return json.Marshal([]coord.Channel{})
		}
		channels, err := deps.Coord.ListWorkspaceChannels(me.WorkspaceID, me.AccountID)
		if err != nil {
			return nil, err
		}
		markManageable(deps, me, channels)
		return json.Marshal(channels)
	}
	kind, id := viewer(ctx, deps, p.As)
	channels, err := deps.Coord.ListChannels(kind, id)
	if err != nil {
		return nil, err
	}
	markManageable(deps, auth.IdentityFrom(ctx), channels)
	return json.Marshal(channels)
}

type channelMessagesParams struct {
	ChannelID  string `json:"channel_id"`
	ThreadRoot string `json:"thread_root,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	// Before pages backwards: the created_at of the oldest message already on
	// screen. Empty asks for the newest page, which is where a reader wants to
	// start — a conversation is read from its end.
	Before string `json:"before,omitempty"`
}

func handleChannelMessages(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelMessagesParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ThreadRoot != "" {
		msgs, err := deps.Coord.ThreadMessages(p.ThreadRoot)
		if err != nil {
			return nil, err
		}
		return json.Marshal(msgs)
	}
	if p.ChannelID == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	var before time.Time
	if p.Before != "" {
		t, err := time.Parse(time.RFC3339Nano, p.Before)
		if err != nil {
			return nil, fmt.Errorf("before must be an RFC3339 timestamp: %w", err)
		}
		before = t
	}
	msgs, err := deps.Coord.ChannelMessages(p.ChannelID, p.Limit, before)
	if err != nil {
		return nil, err
	}
	return json.Marshal(msgs)
}

type channelPostParams struct {
	ChannelID  string `json:"channel_id"`
	ThreadRoot string `json:"thread_root,omitempty"`
	Body       string `json:"body"`
	TaskID     string `json:"task_id,omitempty"`
	// As is who the message is from: "user" (default) or an agent id. The
	// dashboard never sets it — a person at a browser is a person, and the
	// only callers with a reason to speak as an agent are the agents, through
	// their own CLI.
	As string `json:"as,omitempty"`

	// Notify addresses the message at agents without requiring the writer to
	// spell their names into the prose. Picking "bomclaw2" from a dropdown and
	// having to also type "@bomclaw2" is asking the same question twice, and
	// forgetting the second half is silence.
	Notify []string `json:"notify,omitempty"`

	// Deliver is what a person's line does to an agent already answering in
	// the same conversation, the way Codex and Claude Code let you choose
	// while one works:
	//
	//   - "" or "steer": read into the running turn at its next step;
	//   - "queue": wait for that turn to end, then answered as its own turn;
	//   - "interrupt": the room turn running in the thread stops, and this
	//     line is answered next (Esc and type). Thread replies only. A task
	//     run is never stopped from here — tasks.followup interrupts one.
	Deliver string `json:"deliver,omitempty"`
}

func handleChannelPost(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelPostParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	deliver := ""
	switch p.Deliver {
	case "", "steer":
	case coord.DeliverQueue:
		deliver = coord.DeliverQueue
	case "interrupt":
		if p.ThreadRoot == "" {
			return nil, fmt.Errorf("cắt ngang chỉ dùng cho tin trả lời trong thread có agent đang làm")
		}
		// The line waits rather than being steered: the turn sees the stop
		// only at its next poll, and a line steered into it before then
		// would die with it, read and unanswered.
		deliver = coord.DeliverQueue
	default:
		return nil, fmt.Errorf("deliver must be steer, queue or interrupt, not %q", p.Deliver)
	}
	kind, id := author(ctx, deps, p.As)
	if auth.IdentityFrom(ctx) != nil {
		// Speaking in a public room you had not joined joins it, as in Slack.
		if err := deps.Coord.JoinChannel(p.ChannelID, kind, id); err != nil {
			return nil, err
		}
	}
	notify := make([]coord.Member, 0, len(p.Notify))
	for _, who := range p.Notify {
		if who == "" || who == id {
			continue // nobody rings their own doorbell
		}
		notify = append(notify, coord.Member{Kind: coord.MemberAgent, ID: who})
	}
	if p.Deliver == "interrupt" {
		// The stop is addressed by thread, and the room check above was on
		// the channel: the two must be the same room, or posting in one room
		// would stop a turn in another.
		ch, err := deps.Coord.MessageChannel(p.ThreadRoot)
		if err != nil {
			return nil, err
		}
		if ch != p.ChannelID {
			return nil, fmt.Errorf("thread %s is not in %s", p.ThreadRoot, p.ChannelID)
		}
	}
	msg, wake, err := deps.Coord.PostMessage(coord.NewChannelMessage{
		ChannelID: p.ChannelID, ThreadRoot: p.ThreadRoot,
		AuthorKind: kind, AuthorID: id, Body: p.Body, TaskID: p.TaskID,
		Notify: notify, Deliver: deliver,
	})
	if err != nil {
		return nil, err
	}
	if p.Deliver == "interrupt" {
		// Posted first, stopped second: when the turn ends, the sweep that
		// follows finds the line already waiting. Nothing running is not an
		// error — the line is simply answered as any other.
		by := "owner"
		if me := auth.IdentityFrom(ctx); me != nil && !me.PlatformAdmin {
			by = me.AccountID
		}
		if _, err := stopRoomTurn(deps, msg.ThreadRoot, by); err != nil {
			log.Printf("channels.post: interrupt in %s: %v", msg.ThreadRoot, err)
		}
	}
	// Being named is the only thing that wakes an agent; see coord/channels.go.
	for _, who := range wake {
		NotifyAgents(deps.Coord, who, "", "about a mention in "+p.ChannelID)
	}
	return json.Marshal(msg)
}

type channelCreateParams struct {
	Name    string   `json:"name"`
	Purpose string   `json:"purpose,omitempty"`
	Members []string `json:"members,omitempty"` // agent ids; the owner always joins
	// Plain makes a room with no project folder behind it, the way #general
	// is. The default is a project, because that is what people are making
	// when they create a room: somewhere for a piece of work to live.
	Plain bool `json:"plain,omitempty"`
	// Template is a coord.ProjectTemplate id ("game", "webapp", "docs"): the
	// plugins that kind of project uses are written into its bomclaw.json.
	// "" makes the project as before.
	Template string `json:"template,omitempty"`
}

func handleChannelCreate(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelCreateParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.Plain && strings.TrimSpace(p.Template) != "" {
		return nil, fmt.Errorf("a template writes the project folder's bomclaw.json; a plain room has no folder")
	}
	_, creator := author(ctx, deps, "")
	wsID := coord.DefaultWorkspaceID
	if me := auth.IdentityFrom(ctx); me != nil {
		if me.WorkspaceID == "" {
			return nil, fmt.Errorf("you are not in any workspace")
		}
		wsID = me.WorkspaceID
	}
	members := []coord.Member{{Kind: coord.MemberUser, ID: creator}}
	for _, who := range p.Members {
		kind, id := coord.MemberAgent, who
		if wsID != coord.DefaultWorkspaceID || auth.IdentityFrom(ctx) != nil {
			// Only people and bots of this workspace can be put in its rooms.
			var err error
			if kind, id, err = resolveWorkspaceMember(deps, wsID, who); err != nil {
				return nil, err
			}
		}
		members = append(members, coord.Member{Kind: kind, ID: id})
	}
	var c *coord.Channel
	var err error
	if p.Plain {
		c, err = deps.Coord.CreateChannelIn(wsID, p.Name, coord.ChannelPublic, p.Purpose, creator, members)
	} else {
		c, err = deps.Coord.CreateProjectWith(wsID, p.Name, p.Purpose, creator, deps.ProjectsDir, members,
			coord.ProjectOptions{Template: p.Template})
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

type projectBriefParams struct {
	ChannelID string `json:"channel_id"`
	// Body set means write; absent means read. One method rather than two
	// because the screen does both and the permission is the same.
	Body *string `json:"body,omitempty"`
}

// handleProjectBrief reads or replaces a project's AGENTS.md — the file the
// agents read before working, and edit with their own tools.
func handleProjectBrief(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p projectBriefParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ChannelID == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	c, err := deps.Coord.GetChannel(p.ChannelID)
	if err != nil {
		return nil, err
	}
	if p.Body != nil {
		if err := deps.Coord.WriteProjectBrief(p.ChannelID, *p.Body); err != nil {
			return nil, err
		}
	}
	return json.Marshal(map[string]any{
		"channel_id": c.ID,
		"workspace":  c.Workspace,
		"path":       filepath.Join(c.Workspace, coord.AgentsFile),
		"body":       deps.Coord.ProjectBrief(p.ChannelID),
	})
}

type projectFilesParams struct {
	ChannelID string `json:"channel_id"`
	Path      string `json:"path,omitempty"` // relative to the project folder; "" is its root
	// Read asks for one file's contents instead of a directory listing.
	Read bool `json:"read,omitempty"`
	// Body set means write that file. Separate from Read so an empty file is
	// a thing you can save: "" is a legitimate document, and a bare string
	// field could not tell it from "not writing".
	Body *string `json:"body,omitempty"`
	// BaseMtime, with Body, is the mtime the editor opened the file at. The
	// save is refused if the file changed since — an agent works in this
	// folder too, and a blind overwrite loses what it wrote. Empty skips the
	// check (a new file, or the person chose to overwrite).
	BaseMtime string `json:"base_mtime,omitempty"`
	// Op is one of "mkdir", "rename" (Path → To), "delete", "index" (every
	// file by path) or "search" (Query, with the three flags below).
	Op string `json:"op,omitempty"`
	To string `json:"to,omitempty"`

	Query         string `json:"query,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	Regex         bool   `json:"regex,omitempty"`
	WholeWord     bool   `json:"whole_word,omitempty"`
}

// handleProjectFiles browses a project's folder — the place the work actually
// lands, which until now could only be seen from a terminal.
func handleProjectFiles(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p projectFilesParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ChannelID == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	switch p.Op {
	case "":
	case "mkdir":
		if err := deps.Coord.MakeProjectDir(p.ChannelID, p.Path); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.Path, "done": true})
	case "rename":
		if err := deps.Coord.RenameProjectPath(p.ChannelID, p.Path, p.To); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.To, "done": true})
	case "delete":
		if err := deps.Coord.DeleteProjectPath(p.ChannelID, p.Path); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.Path, "done": true})
	case "index":
		paths, truncated, err := deps.Coord.ProjectFileIndex(p.ChannelID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"paths": paths, "truncated": truncated})
	case "search":
		matches, skipped, truncated, err := deps.Coord.SearchProject(p.ChannelID, p.Query, coord.SearchOptions{
			CaseSensitive: p.CaseSensitive, Regex: p.Regex, WholeWord: p.WholeWord,
		})
		if err != nil {
			return nil, err
		}
		if matches == nil {
			matches = []coord.SearchMatch{}
		}
		return json.Marshal(map[string]any{"matches": matches, "skipped": skipped, "truncated": truncated})
	default:
		return nil, fmt.Errorf("unknown op %q", p.Op)
	}
	if p.Body != nil {
		if p.BaseMtime != "" {
			if now, err := deps.Coord.ProjectFileMtime(p.ChannelID, p.Path); err == nil && now != p.BaseMtime {
				return nil, fmt.Errorf("conflict: %s changed on disk since it was opened", p.Path)
			}
		}
		if err := deps.Coord.WriteProjectFile(p.ChannelID, p.Path, *p.Body); err != nil {
			return nil, err
		}
		body, truncated, binary, err := deps.Coord.ReadProjectFile(p.ChannelID, p.Path)
		if err != nil {
			return nil, err
		}
		mtime, _ := deps.Coord.ProjectFileMtime(p.ChannelID, p.Path)
		return json.Marshal(map[string]any{
			"path": p.Path, "body": body, "truncated": truncated, "binary": binary, "saved": true, "mtime": mtime,
		})
	}
	if !p.Read {
		entries, err := deps.Coord.ProjectFiles(p.ChannelID, p.Path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.Path, "entries": entries})
	}
	body, truncated, binary, err := deps.Coord.ReadProjectFile(p.ChannelID, p.Path)
	if err != nil {
		return nil, err
	}
	mtime, _ := deps.Coord.ProjectFileMtime(p.ChannelID, p.Path)
	return json.Marshal(map[string]any{
		"path": p.Path, "body": body, "truncated": truncated, "binary": binary, "mtime": mtime,
	})
}

type channelReadParams struct {
	ChannelID string `json:"channel_id"`
	As        string `json:"as,omitempty"`
	// MessageIDs, when given, clears those mentions too — the dashboard does
	// this when the human reads a line that named an agent it speaks for.
	MessageIDs []string `json:"message_ids,omitempty"`
}

func handleChannelRead(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelReadParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	kind, id := viewer(ctx, deps, p.As)
	if id == "" {
		return nil, fmt.Errorf("channels.read needs a member to mark read for")
	}
	if err := deps.Coord.MarkChannelRead(p.ChannelID, kind, id); err != nil {
		return nil, err
	}
	var cleared int64
	if len(p.MessageIDs) > 0 {
		var err error
		if cleared, err = deps.Coord.MarkMentionsRead(kind, id, p.MessageIDs); err != nil {
			return nil, err
		}
	}
	return json.Marshal(map[string]any{"ok": true, "mentions_cleared": cleared})
}

// --- channel gateways ------------------------------------------------------
//
// Registering a destination was a CLI command and nothing else, so the only
// way to give a room a phone was a terminal. These three put it on the screen
// where the rooms already are.

type channelGatewaysParams struct {
	// ChannelID empty means every room's gateways, which is one small array
	// and saves the sidebar a call per room.
	ChannelID string `json:"channel_id,omitempty"`
}

func handleChannelGateways(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelGatewaysParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	gws, err := deps.Coord.ChannelGateways(p.ChannelID)
	if err != nil {
		return nil, err
	}
	// default_target is what the owner's own chat is, so the screen can offer
	// "your private chat" instead of a box for a number nobody remembers.
	target := ""
	if deps.OwnerChatID != 0 {
		target = strconv.FormatInt(deps.OwnerChatID, 10)
	}
	return json.Marshal(map[string]any{
		"gateways":       gws,
		"kinds":          coord.GatewayKinds,
		"modes":          coord.ForwardModes,
		"default_target": target,
		"default_agent":  deps.AgentID,
	})
}

type channelBindParams struct {
	// ID set means edit that row; the rest of the fields are then optional and
	// an empty one leaves what is stored alone. That is what lets the screen
	// change a mode without resending a secret it was never shown.
	ID        string `json:"id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	Kind      string `json:"kind,omitempty"`   // default telegram
	Target    string `json:"target,omitempty"` // default: the owner's chat, for telegram
	Secret    string `json:"secret,omitempty"`
	Mode      string `json:"mode,omitempty"` // default: whatever the kind starts at
	Label     string `json:"label,omitempty"`
	AgentID   string `json:"agent_id,omitempty"` // default: this gateway's agent
}

func handleChannelBind(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelBindParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID != "" {
		g, err := deps.Coord.UpdateChannelGateway(p.ID, p.Mode, p.Label, p.Target, p.Secret)
		if err != nil {
			return nil, err
		}
		return json.Marshal(g)
	}
	if p.ChannelID == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	if p.Kind == "" {
		p.Kind = coord.GatewayTelegram
	}
	if p.AgentID == "" {
		// The agent whose dashboard this is, which is also the bot the person
		// is already talking to.
		p.AgentID = deps.AgentID
	}
	if p.Target == "" && p.Kind == coord.GatewayTelegram {
		if deps.OwnerChatID == 0 {
			return nil, fmt.Errorf("no Telegram chat id: this gateway has no allowed_user_ids to take one from, " +
				"so the chat has to be given explicitly")
		}
		p.Target = strconv.FormatInt(deps.OwnerChatID, 10)
	}
	g, err := deps.Coord.AddChannelGateway(coord.ChannelGateway{
		ChannelID: p.ChannelID, Kind: p.Kind, AgentID: p.AgentID,
		Target: p.Target, Secret: p.Secret, Mode: p.Mode, Label: p.Label,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(g)
}

type channelUnbindParams struct {
	ID string `json:"id"`
}

func handleChannelUnbind(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelUnbindParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	if err := deps.Coord.RemoveChannelGateway(p.ID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}

// --- artifacts -------------------------------------------------------------

type artifactsListParams struct {
	TaskID    string `json:"task_id,omitempty"`
	ContextID string `json:"context_id,omitempty"`
	Tree      bool   `json:"tree,omitempty"` // with task_id: the whole tree
	// ChannelID lists what the room's tasks produced, newest first: where a
	// report is picked from to keep in the room's wiki.
	ChannelID string `json:"channel_id,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

func handleArtifactsList(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p artifactsListParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	switch {
	case p.ChannelID != "":
		arts, err := deps.Coord.ChannelArtifacts(p.ChannelID, p.Limit)
		if err != nil {
			return nil, err
		}
		return json.Marshal(arts)
	case p.ContextID != "":
		arts, err := deps.Coord.ContextArtifacts(p.ContextID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(arts)
	case p.TaskID != "" && p.Tree:
		t, err := deps.Coord.GetTask(p.TaskID)
		if err != nil {
			return nil, err
		}
		arts, err := deps.Coord.ContextArtifacts(t.ContextID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(arts)
	case p.TaskID != "":
		arts, err := deps.Coord.TaskArtifacts(p.TaskID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(arts)
	}
	return nil, fmt.Errorf("artifacts.list needs task_id, context_id or channel_id")
}

// MaxArtifactInline caps what artifacts.get returns over the socket. The
// dashboard is a viewer, not a delivery channel: anything larger is read from
// disk by whoever needs the whole thing.
const MaxArtifactInline = 256 * 1024

type artifactGetParams struct {
	ID string `json:"id"`
}

func handleArtifactGet(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p artifactGetParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	a, err := deps.Coord.GetArtifact(p.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"artifact": a}
	if a.Kind != coord.ArtifactLink {
		content, err := deps.Coord.ReadArtifact(a.ID)
		switch {
		case err != nil:
			out["error"] = err.Error()
		case len(content) > MaxArtifactInline:
			out["content"] = string(content[:MaxArtifactInline])
			out["truncated"] = true
		default:
			out["content"] = string(content)
		}
	}
	return json.Marshal(out)
}

// --- helpers ---------------------------------------------------------------

// viewer resolves whose unread counts and read cursor a call is about. A
// signed-in person is always themselves: "as" is how an agent's CLI and the
// unauthenticated local dashboard speak for someone, and a login must not be
// able to read another member's view by naming them.
func viewer(ctx context.Context, deps Deps, as string) (kind, id string) {
	if me := auth.IdentityFrom(ctx); me != nil {
		return coord.MemberUser, me.AccountID
	}
	switch as {
	case "all":
		return "", ""
	case "agent":
		return coord.MemberAgent, deps.AgentID
	case "", "user", coord.OwnerUserID:
		return coord.MemberUser, coord.OwnerUserID
	default:
		return coord.MemberAgent, as
	}
}

// author resolves who a posted message is from. Unlike viewer, "all" is not a
// speaker, so it falls through to the human. A signed-in person is always the
// author of what they post — never an agent, never another person.
func author(ctx context.Context, deps Deps, as string) (kind, id string) {
	if me := auth.IdentityFrom(ctx); me != nil {
		return coord.MemberUser, me.AccountID
	}
	if as == "" || as == "user" || as == coord.OwnerUserID || as == "all" {
		return coord.MemberUser, coord.OwnerUserID
	}
	return coord.MemberAgent, as
}

func decodeParams(params json.RawMessage, into any) error {
	if len(params) == 0 {
		return nil
	}
	if err := json.Unmarshal(params, into); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}
