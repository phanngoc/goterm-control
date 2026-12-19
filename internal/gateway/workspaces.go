package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Who may call what, and the workspace RPC.
//
// Every RPC used to come from the one owner, so no method asked who was
// calling. With accounts, a call carries an auth.Identity in its context and
// is checked here before it is answered or relayed to an agent.
//
//   - No identity: the operator — auth is off (a local install) or the caller
//     is an agent's own CLI. Everything is allowed, as it always was.
//   - A platform admin: the operator, signed in. Everything is allowed.
//   - Anyone else: a person in a workspace. They may read and write the rooms
//     of the workspaces they belong to, the tasks and files of those rooms,
//     and manage the workspace as far as their role allows. Nothing that
//     reaches the machine — settings, secrets, tokens, infra, plugins, a chat
//     turn sent straight to an agent — is open to them.

// ErrForbidden is what a refused call answers.
var ErrForbidden = errors.New("forbidden")

// memberMethods are what a workspace member may call. Each is further scoped
// by Authorize (a room they can read) or by its handler (their workspace).
var memberMethods = map[string]bool{
	"channels.list": true, "channels.create": true, "channels.dm": true,
	"channels.messages": true, "channels.post": true, "channels.read": true,
	"channels.wiki": true, "channels.join": true, "channels.leave": true,
	"channels.members": true, "channels.add_member": true,
	// A room's managers run it; Authorize checks CanManageChannel.
	"channels.set_role": true, "channels.set_read_only": true, "channels.archive": true,
	"channels.set_ai_mode": true,

	"tasks.list": true, "tasks.get": true, "tasks.create": true,
	// A task's session as it runs, and speaking into it or stopping it —
	// for tasks of the rooms the caller can read (and post in, to write).
	"tasks.log": true, "tasks.followup": true, "tasks.cancel": true,
	// Taking a ticket of the room out of the backlog (coord/ticket.go): held
	// to posting in the room, like stopping its work.
	"tasks.start": true,
	// Marking a ticket's PR as in review, or taking it out (coord/review.go):
	// a fact about the room's work, held to posting in the room like start.
	"tasks.review": true,
	// A room thread's session: what its agent is doing, for a thread the
	// caller can read.
	"threads.log": true,
	// Stopping the turn in a thread, and changing or re-asking one's own line
	// (threadcontrol.go): held to posting in the room.
	"threads.stop": true, "channels.edit": true, "channels.resend": true,
	// What is waiting on a person, and answering it — for the rooms the
	// caller can read. See handleInboxList.
	"inbox.list": true, "tasks.unblock": true,
	"artifacts.list": true, "artifacts.get": true,

	"workspace.get": true, "workspace.members": true, "workspace.update": true,
	"workspace.invite": true, "workspace.invites": true, "workspace.revoke_invite": true,
	"workspace.set_role": true, "workspace.remove_member": true,
	// Its internet policy (network.go): anyone reads it, the handlers let
	// owners and admins change it.
	"workspace.network": true, "workspace.set_network": true, "workspace.network_dismiss": true,
	// The workspace's own plan and usage (plans.go).
	"workspace.plan": true,
	// Its AI credit: balance and what spent it (credits.go).
	"workspace.credits": true,
	// Its connections (connections.go): each handler checks the role — an
	// admin for the workspace's, anyone for their own personal ones.
	"connections.list": true, "connections.create": true, "connections.share": true,
	"connections.verify": true, "connections.delete": true,
	"connections.rotate": true, "connections.update": true, "connections.bind": true,
	"connections.requests": true, "connections.events": true,
	"email.domain_add": true, "email.domain_check": true, "email.domain_delete": true,
}

// Authorize decides whether id may call method with params.
func Authorize(deps Deps, id *auth.Identity, method string, params json.RawMessage) error {
	if id == nil || id.PlatformAdmin {
		return nil
	}
	if !memberMethods[method] {
		return fmt.Errorf("%w: %s is for the operator", ErrForbidden, method)
	}
	if deps.Coord == nil {
		return errNoCoord()
	}
	var p struct {
		ChannelID  string `json:"channel_id"`
		ThreadRoot string `json:"thread_root"`
		RootID     string `json:"root_id"`
		ID         string `json:"id"`
		TaskID     string `json:"task_id"`
		ContextID  string `json:"context_id"`
		ParentID   string `json:"parent_id"`
		AssignedTo string `json:"assigned_to"`
		Op         string `json:"op"`
	}
	_ = json.Unmarshal(params, &p)

	switch method {
	case "channels.messages":
		if p.ThreadRoot != "" {
			ch, err := deps.Coord.MessageChannel(p.ThreadRoot)
			if err != nil {
				return fmt.Errorf("%w: no such thread", ErrForbidden)
			}
			return requireRoom(deps, id, ch)
		}
		return requireRoom(deps, id, p.ChannelID)
	case "channels.post", "channels.read", "channels.wiki", "channels.leave",
		"channels.members":
		if method == "channels.wiki" && p.Op == "code_gen" {
			// It queues an agent's work over the whole repository: the
			// room's managers decide that, as they decide who is in it.
			return requireManage(deps, id, p.ChannelID)
		}
		return requireRoom(deps, id, p.ChannelID)
	case "channels.add_member", "channels.set_role", "channels.set_read_only", "channels.archive", "channels.set_ai_mode":
		// Who is in a room, whether it can be spoken in, whether it is
		// open at all: its managers' call, like Slack's channel managers.
		return requireManage(deps, id, p.ChannelID)
	case "channels.join":
		// Joining is how a public room becomes yours; reading it first is
		// what CanReadChannel already allows.
		return requireRoom(deps, id, p.ChannelID)
	case "tasks.list":
		// The board of one room, or (no channel_id) of every room the caller
		// can read — handleTasksList draws that line. Never the machine's
		// whole queue, and never the work filed under no room ("-").
		if p.ChannelID == "" {
			return nil
		}
		if p.ChannelID == "-" {
			return fmt.Errorf("%w: work filed under no room is the operator's", ErrForbidden)
		}
		return requireRoom(deps, id, p.ChannelID)
	case "threads.log":
		ch, err := deps.Coord.MessageChannel(p.RootID)
		if err != nil {
			return fmt.Errorf("%w: no such thread", ErrForbidden)
		}
		return requireRoom(deps, id, ch)
	case "threads.stop", "channels.edit", "channels.resend":
		msg := p.RootID
		if msg == "" {
			msg = p.ID
		}
		ch, err := deps.Coord.MessageChannel(msg)
		if err != nil {
			return fmt.Errorf("%w: no such message", ErrForbidden)
		}
		if err := requireRoom(deps, id, ch); err != nil {
			return err
		}
		if ok, err := deps.Coord.CanPost(ch, coord.MemberUser, id.AccountID); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: %s is read-only", ErrForbidden, ch)
		}
		return nil
	case "tasks.get", "tasks.log":
		return requireTask(deps, id, p.ID)
	case "tasks.followup", "tasks.cancel", "tasks.start", "tasks.review":
		// Talking to the agent doing a room's work, or stopping it, is
		// speaking in that room: held to whether the caller may post there.
		if err := requireTask(deps, id, p.ID); err != nil {
			return err
		}
		t, _ := deps.Coord.GetTask(p.ID)
		if ok, err := deps.Coord.CanPost(t.ChannelID, coord.MemberUser, id.AccountID); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: %s is read-only", ErrForbidden, t.ChannelID)
		}
		return nil
	case "tasks.unblock":
		// Answering a task is speaking in its room: whoever can read the
		// room the work belongs to can say what it was waiting to hear. Only
		// that — a task waiting on its own sub-tasks is not a question, and
		// releasing it early is the operator's call.
		if err := requireTask(deps, id, p.ID); err != nil {
			return err
		}
		if t, err := deps.Coord.GetTask(p.ID); err != nil || t.State != coord.TaskBlocked || t.BlockedOn != coord.BlockedOnHuman {
			return fmt.Errorf("%w: that task is not waiting on a person", ErrForbidden)
		}
		return nil
	case "tasks.create":
		if p.ParentID != "" {
			if err := requireTask(deps, id, p.ParentID); err != nil {
				return err
			}
		} else if err := requireRoom(deps, id, p.ChannelID); err != nil {
			return err
		}
		ch := p.ChannelID
		if p.ParentID != "" {
			if t, err := deps.Coord.GetTask(p.ParentID); err == nil {
				ch = t.ChannelID
			}
		}
		// A task in a room puts its title and its agent's work there: in a
		// read-only room that is speaking, and held to the same rule.
		if ch != "" {
			if ok, err := deps.Coord.CanPost(ch, coord.MemberUser, id.AccountID); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("%w: %s is read-only", ErrForbidden, ch)
			}
		}
		return requireAgentIn(deps, ch, p.AssignedTo)
	case "artifacts.list":
		// Checked in the order the handler reads them, so the one it answers
		// with is the one that was checked: a room it can read, or a task.
		// A tree is reached through its task (tree:true), not a bare
		// context_id the member could not be checked against.
		if p.ChannelID != "" {
			return requireRoom(deps, id, p.ChannelID)
		}
		if p.ContextID != "" {
			return fmt.Errorf("%w: artifacts.list by context_id is for the operator", ErrForbidden)
		}
		if p.TaskID == "" {
			return fmt.Errorf("%w: artifacts.list needs a task_id or channel_id", ErrForbidden)
		}
		return requireTask(deps, id, p.TaskID)
	case "projects.plugins.list", "projects.plugins.trust", "projects.plugins.config":
		// Anyone in the room sees its plugins; trusting code and changing
		// what it runs with is checked again by the handler, which lets only
		// the workspace's owners and admins (canTrustIn).
		return requireRoom(deps, id, p.ChannelID)
	case "projects.plugins.set":
		// Which plugins a room's agents load is the room's setting: its
		// managers' call, like its AI mode.
		return requireManage(deps, id, p.ChannelID)
	case "artifacts.get":
		a, err := deps.Coord.GetArtifact(p.ID)
		if err != nil {
			return fmt.Errorf("%w: no such artifact", ErrForbidden)
		}
		return requireTask(deps, id, a.TaskID)
	}
	// channels.list/create/dm and workspace.* scope themselves by identity.
	return nil
}

func requireRoom(deps Deps, id *auth.Identity, channelID string) error {
	if channelID == "" {
		return fmt.Errorf("%w: channel_id is required", ErrForbidden)
	}
	ok, err := deps.Coord.CanReadChannel(channelID, id.AccountID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: you are not in %s", ErrForbidden, channelID)
	}
	return nil
}

func requireTask(deps Deps, id *auth.Identity, taskID string) error {
	t, err := deps.Coord.GetTask(taskID)
	if err != nil || t == nil {
		return fmt.Errorf("%w: no such task", ErrForbidden)
	}
	if t.ChannelID == "" {
		// Work filed under no room belongs to the operator.
		return fmt.Errorf("%w: that task is not in a room you are in", ErrForbidden)
	}
	return requireRoom(deps, id, t.ChannelID)
}

// requireAgentIn: a person may hand work only to a bot their workspace has.
func requireAgentIn(deps Deps, channelID, agentID string) error {
	if agentID == "" {
		return nil
	}
	ws, err := deps.Coord.ChannelWorkspace(channelID)
	if err != nil {
		return fmt.Errorf("%w: no such room", ErrForbidden)
	}
	role, err := deps.Coord.WorkspaceRole(ws, coord.MemberAgent, agentID)
	if err != nil {
		return err
	}
	if role == "" {
		return fmt.Errorf("%w: %s is not a bot in this workspace", ErrForbidden, agentID)
	}
	return nil
}

// --- workspace RPC ----------------------------------------------------------

// currentWorkspace is the workspace a call acts on: the one named in params
// when the caller is the operator, else the caller's session workspace.
func currentWorkspace(ctx context.Context, asked string) (string, *auth.Identity, error) {
	id := auth.IdentityFrom(ctx)
	if id == nil {
		if asked == "" {
			asked = coord.DefaultWorkspaceID
		}
		return asked, nil, nil
	}
	if asked != "" && asked != id.WorkspaceID {
		if !id.PlatformAdmin {
			return "", id, fmt.Errorf("%w: switch to that workspace first", ErrForbidden)
		}
		return asked, id, nil
	}
	if id.WorkspaceID == "" {
		return "", id, fmt.Errorf("you are not in any workspace — accept an invite or create one")
	}
	return id.WorkspaceID, id, nil
}

// requireManager: owners and admins manage people; so does the operator.
func requireManager(id *auth.Identity) error {
	if id == nil || id.CanManageWorkspace() {
		return nil
	}
	return fmt.Errorf("%w: only a workspace owner or admin can do that", ErrForbidden)
}

type workspaceParams struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
}

type workspaceView struct {
	coord.WorkspaceInfo
	Members []coord.WorkspaceMember `json:"members"`
	// Agents the operator could add: only listed for a platform admin.
	AvailableAgents []coord.Agent `json:"available_agents,omitempty"`
	CanManage       bool          `json:"can_manage"`
	CanManageBots   bool          `json:"can_manage_bots"`
}

func handleWorkspaceGet(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p workspaceParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	w, err := deps.Coord.WorkspaceByID(wsID)
	if err != nil {
		return nil, err
	}
	members, err := deps.Coord.WorkspaceMembers(wsID)
	if err != nil {
		return nil, err
	}
	v := workspaceView{WorkspaceInfo: *w, Members: members,
		CanManage: id == nil || id.CanManageWorkspace(), CanManageBots: id == nil || id.PlatformAdmin}
	if id != nil {
		v.Role = id.Role
	}
	if v.CanManageBots {
		in := map[string]bool{}
		for _, m := range members {
			if m.Kind == coord.MemberAgent {
				in[m.ID] = true
			}
		}
		agents, err := deps.Coord.ListAgents()
		if err != nil {
			return nil, err
		}
		for _, a := range agents {
			if !in[a.ID] {
				v.AvailableAgents = append(v.AvailableAgents, a)
			}
		}
	}
	return json.Marshal(v)
}

func handleWorkspaceMembers(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p workspaceParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, _, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	members, err := deps.Coord.WorkspaceMembers(wsID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(members)
}

func handleWorkspaceUpdate(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	var p struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
		Name        string `json:"name"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if id != nil && !id.PlatformAdmin && id.Role != coord.RoleOwner {
		return nil, fmt.Errorf("%w: only an owner can rename the workspace", ErrForbidden)
	}
	if err := deps.Coord.RenameWorkspace(wsID, p.Name); err != nil {
		return nil, err
	}
	return handleWorkspaceGet(ctx, deps, mustJSON(map[string]string{"workspace_id": wsID}))
}

type inviteParams struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	Email       string `json:"email,omitempty"`
	Role        string `json:"role,omitempty"`
	TTLHours    int    `json:"ttl_hours,omitempty"`
	MaxUses     *int   `json:"max_uses,omitempty"` // default 1; 0 = unlimited until expiry
}

// InvitePath is where an invite link lands in the dashboard.
const InvitePath = "/app/invite/"

func handleWorkspaceInvite(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	var p inviteParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := requireManager(id); err != nil {
		return nil, err
	}
	// An admin may invite admins; only an owner (or the operator) may — the
	// invite can be no stronger than the person sending it.
	if p.Role == coord.RoleAdmin && id != nil && !id.PlatformAdmin && id.Role != coord.RoleOwner && id.Role != coord.RoleAdmin {
		return nil, fmt.Errorf("%w: you cannot invite an admin", ErrForbidden)
	}
	uses := 1
	if p.MaxUses != nil {
		uses = *p.MaxUses
	}
	ttl := 7 * 24 * time.Hour
	if p.TTLHours > 0 {
		if p.TTLHours > 30*24 {
			p.TTLHours = 30 * 24
		}
		ttl = time.Duration(p.TTLHours) * time.Hour
	}
	by := coord.OwnerUserID
	if id != nil {
		by = id.AccountID
	}
	inv, token, err := deps.Coord.CreateInvite(wsID, by, p.Email, p.Role, ttl, uses)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"invite": inv, "token": token, "path": InvitePath + token, "emailed": false}
	if inv.Email != "" && deps.InviteMail != nil {
		wsName := wsID
		if w, err := deps.Coord.WorkspaceByID(wsID); err == nil {
			wsName = w.Name
		}
		inviter := deps.Coord.PersonLabel(by)
		if err := deps.InviteMail(inv.Email, wsName, inviter, token); err != nil {
			// The invite exists either way; say why it did not arrive.
			out["mail_error"] = err.Error()
		} else {
			out["emailed"] = true
		}
	}
	return json.Marshal(out)
}

func handleWorkspaceInvites(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	var p workspaceParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := requireManager(id); err != nil {
		return nil, err
	}
	list, err := deps.Coord.ListInvites(wsID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(list)
}

func handleWorkspaceRevokeInvite(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	var p struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
		ID          string `json:"id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := requireManager(id); err != nil {
		return nil, err
	}
	if err := deps.Coord.RevokeInvite(wsID, p.ID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}

func handleWorkspaceSetRole(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	var p struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
		AccountID   string `json:"account_id"`
		Role        string `json:"role"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := requireManager(id); err != nil {
		return nil, err
	}
	if id != nil && !id.PlatformAdmin && id.Role != coord.RoleOwner {
		// An admin manages members, not owners: they cannot make anyone an
		// owner, and cannot change an owner's role.
		cur, err := deps.Coord.WorkspaceRole(wsID, coord.MemberUser, p.AccountID)
		if err != nil {
			return nil, err
		}
		if p.Role == coord.RoleOwner || cur == coord.RoleOwner {
			return nil, fmt.Errorf("%w: only an owner can change ownership", ErrForbidden)
		}
	}
	if err := deps.Coord.SetWorkspaceRole(wsID, p.AccountID, p.Role); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}

func handleWorkspaceRemoveMember(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	var p struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
		AccountID   string `json:"account_id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	// Leaving is always allowed; removing someone else needs a manager, and
	// an admin cannot remove an owner.
	if id == nil || id.AccountID != p.AccountID {
		if err := requireManager(id); err != nil {
			return nil, err
		}
		if id != nil && !id.PlatformAdmin && id.Role != coord.RoleOwner {
			cur, err := deps.Coord.WorkspaceRole(wsID, coord.MemberUser, p.AccountID)
			if err != nil {
				return nil, err
			}
			if cur == coord.RoleOwner {
				return nil, fmt.Errorf("%w: only an owner can remove an owner", ErrForbidden)
			}
		}
	}
	if err := deps.Coord.RemoveWorkspaceMember(wsID, coord.MemberUser, p.AccountID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}

// workspace.add_agent / remove_agent — the operator alone puts bots in a
// workspace: a bot is a process on this machine with a shell.
func handleWorkspaceAgent(ctx context.Context, deps Deps, params json.RawMessage, add bool) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string `json:"workspace_id,omitempty"`
		AgentID     string `json:"agent_id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, _, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if ok, err := deps.Coord.IsAgent(p.AgentID); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("unknown agent %q", p.AgentID)
	}
	if add {
		err = deps.Coord.AddWorkspaceMember(wsID, coord.MemberAgent, p.AgentID, coord.RoleMember)
	} else {
		err = deps.Coord.RemoveWorkspaceMember(wsID, coord.MemberAgent, p.AgentID)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}

func handleWorkspacesList(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	list, err := deps.Coord.ListWorkspaces()
	if err != nil {
		return nil, err
	}
	return json.Marshal(list)
}

// --- room membership --------------------------------------------------------

type channelMemberParams struct {
	ChannelID string `json:"channel_id"`
	// Member, for add_member: an agent id, or a person's account id or
	// username.
	Member string `json:"member,omitempty"`
}

// handleChannelJoin puts the caller in a room; handleChannelLeave takes them
// out. The operator without a login is the owner, as everywhere else.
func handleChannelJoin(ctx context.Context, deps Deps, params json.RawMessage, join bool) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelMemberParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	_, who := author(ctx, deps, "")
	if join {
		err := deps.Coord.JoinChannel(p.ChannelID, coord.MemberUser, who)
		if err != nil {
			return nil, err
		}
	} else if err := deps.Coord.LeaveChannel(p.ChannelID, coord.MemberUser, who); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}

// handleChannelMembers lists a room's members with the names to show.
func handleChannelMembers(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelMemberParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, err := deps.Coord.GetChannel(p.ChannelID)
	if err != nil {
		return nil, err
	}
	people, err := deps.Coord.WorkspaceMembers(c.WorkspaceID)
	if err != nil {
		return nil, err
	}
	byKey := map[string]coord.WorkspaceMember{}
	for _, m := range people {
		byKey[m.Kind+":"+m.ID] = m
	}
	out := make([]coord.WorkspaceMember, 0, len(c.Members))
	for _, m := range c.Members {
		if wm, ok := byKey[m.Kind+":"+m.ID]; ok {
			out = append(out, wm)
			continue
		}
		out = append(out, coord.WorkspaceMember{Kind: m.Kind, ID: m.ID, DisplayName: m.ID, JoinedAt: m.JoinedAt})
	}
	return json.Marshal(out)
}

// handleChannelAddMember adds a person or bot of the room's workspace.
func handleChannelAddMember(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelMemberParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	ws, err := deps.Coord.ChannelWorkspace(p.ChannelID)
	if err != nil {
		return nil, err
	}
	kind, memberID, err := resolveWorkspaceMember(deps, ws, p.Member)
	if err != nil {
		return nil, err
	}
	if err := deps.Coord.JoinChannel(p.ChannelID, kind, memberID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "kind": kind, "id": memberID})
}

// resolveWorkspaceMember turns an agent id, account id or username into a
// member of ws — and refuses anyone outside it.
func resolveWorkspaceMember(deps Deps, ws, who string) (kind, id string, err error) {
	who = strings.TrimPrefix(strings.TrimSpace(who), "@")
	if who == "" {
		return "", "", fmt.Errorf("member is required")
	}
	if role, err := deps.Coord.WorkspaceRole(ws, coord.MemberAgent, who); err != nil {
		return "", "", err
	} else if role != "" {
		return coord.MemberAgent, who, nil
	}
	if role, err := deps.Coord.WorkspaceRole(ws, coord.MemberUser, who); err != nil {
		return "", "", err
	} else if role != "" {
		return coord.MemberUser, who, nil
	}
	if a, err := deps.Coord.AccountByLogin(who); err == nil {
		if role, err := deps.Coord.WorkspaceRole(ws, coord.MemberUser, a.ID); err == nil && role != "" {
			return coord.MemberUser, a.ID, nil
		}
	}
	return "", "", fmt.Errorf("%s is not in this workspace", who)
}

// handleChannelDM opens the caller's private room with a bot of their
// workspace.
func handleChannelDM(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		AgentID     string `json:"agent_id"`
		WorkspaceID string `json:"workspace_id,omitempty"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	wsID, _, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if role, err := deps.Coord.WorkspaceRole(wsID, coord.MemberAgent, p.AgentID); err != nil {
		return nil, err
	} else if role == "" {
		return nil, fmt.Errorf("%w: %s is not a bot in this workspace", ErrForbidden, p.AgentID)
	}
	_, who := author(ctx, deps, "")
	c, err := deps.Coord.EnsureUserDM(wsID, who, p.AgentID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// RoomRoute guards an HTTP route shaped prefix/<channel-id>/…: the operator
// and loopback clients always pass, a signed-in member only for a room they
// can read. The wiki is the case — a room's pages are part of the room.
func RoomRoute(deps Deps, am *auth.Manager, prefix string, h http.HandlerFunc) http.HandlerFunc {
	if !am.Enabled() {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := am.IdentityFromRequest(r)
		if id == nil {
			if auth.IsLocalDirect(r) {
				h(w, r)
				return
			}
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if !id.PlatformAdmin {
			channelID, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, prefix), "/")
			if deps.Coord == nil || requireRoom(deps, id, channelID) != nil {
				http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
				return
			}
		}
		h(w, r.WithContext(auth.WithIdentity(r.Context(), id)))
	}
}
