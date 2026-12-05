package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Running rooms, and seeing who runs what (coord/channelroles.go, coord/burn.go).
//
// Two audiences:
//   - a room's managers — and the workspace's owner and admins, and the
//     superadmin — add members and bots, archive the room, make it read-only
//     and name other managers: channels.set_role, channels.set_read_only,
//     channels.archive, channels.add_member. Authorize checks
//     CanManageChannel for each.
//   - the superadmin (platform_admin) alone gets the machine-wide pages:
//     admin.accounts, admin.account_update, admin.channels, burn.get. They are
//     not in memberMethods, which is what keeps them the operator's.

type channelManageParams struct {
	ChannelID string `json:"channel_id"`
	Member    string `json:"member,omitempty"`
	Role      string `json:"role,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	Archived  bool   `json:"archived,omitempty"`
}

// requireManage is Authorize's check for the methods that change a room.
func requireManage(deps Deps, id *auth.Identity, channelID string) error {
	if channelID == "" {
		return fmt.Errorf("%w: channel_id is required", ErrForbidden)
	}
	ok, err := deps.Coord.CanManageChannel(channelID, id.AccountID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: only this room's managers (or the workspace's admins) can do that", ErrForbidden)
	}
	return nil
}

func handleChannelSetRole(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelManageParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	ws, err := deps.Coord.ChannelWorkspace(p.ChannelID)
	if err != nil {
		return nil, err
	}
	kind, who, err := resolveWorkspaceMember(deps, ws, p.Member)
	if err != nil {
		return nil, err
	}
	if kind != coord.MemberUser {
		return nil, fmt.Errorf("only a person can manage a room; %s is a bot", who)
	}
	role := strings.TrimSpace(p.Role)
	if err := deps.Coord.SetChannelRole(p.ChannelID, who, role); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "member": who, "role": role})
}

func handleChannelSetReadOnly(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelManageParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if err := deps.Coord.SetChannelReadOnly(p.ChannelID, p.ReadOnly); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "read_only": p.ReadOnly})
}

func handleChannelArchive(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p channelManageParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	var err error
	if p.Archived {
		err = deps.Coord.ArchiveChannel(p.ChannelID)
	} else {
		err = deps.Coord.UnarchiveChannel(p.ChannelID)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "archived": p.Archived})
}

// markManageable fills CanManage on the rooms a person is shown.
func markManageable(deps Deps, me *auth.Identity, chs []coord.Channel) {
	for i := range chs {
		if me == nil || me.PlatformAdmin {
			chs[i].CanManage = true
			continue
		}
		ok, _ := deps.Coord.CanManageChannel(chs[i].ID, me.AccountID)
		chs[i].CanManage = ok
	}
}

// --- superadmin pages --------------------------------------------------------

// AdminAccount is one account as the superadmin's members page shows it.
type AdminAccount struct {
	coord.Account
	Workspaces []AdminAccountWorkspace `json:"workspaces"`
	Manages    []string                `json:"manages"` // rooms this person manages
}

// AdminAccountWorkspace is one company an account is in, and as what.
type AdminAccountWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func handleAdminAccounts(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	accts, err := deps.Coord.ListAccounts()
	if err != nil {
		return nil, err
	}
	chs, err := deps.Coord.AllChannels()
	if err != nil {
		return nil, err
	}
	manages := map[string][]string{}
	for _, c := range chs {
		for _, m := range c.Members {
			if m.Kind == coord.MemberUser && m.Role == coord.ChannelRoleManager {
				manages[m.ID] = append(manages[m.ID], c.ID)
			}
		}
	}
	out := make([]AdminAccount, 0, len(accts))
	for _, a := range accts {
		row := AdminAccount{Account: a, Workspaces: []AdminAccountWorkspace{}, Manages: manages[a.ID]}
		if row.Manages == nil {
			row.Manages = []string{}
		}
		wss, err := deps.Coord.WorkspacesFor(coord.MemberUser, a.ID)
		if err != nil {
			return nil, err
		}
		for _, w := range wss {
			role, _ := deps.Coord.WorkspaceRole(w.ID, coord.MemberUser, a.ID)
			row.Workspaces = append(row.Workspaces, AdminAccountWorkspace{ID: w.ID, Name: w.Name, Role: role})
		}
		out = append(out, row)
	}
	return json.Marshal(out)
}

func handleAdminAccountUpdate(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ID            string `json:"id"`
		PlatformAdmin *bool  `json:"platform_admin,omitempty"`
		Disabled      *bool  `json:"disabled,omitempty"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	me := auth.IdentityFrom(ctx)
	self := me != nil && me.AccountID == p.ID
	if p.PlatformAdmin != nil {
		if !*p.PlatformAdmin && (self || p.ID == coord.OwnerUserID) {
			// The one way to lose the machine: the last superadmin taking it
			// from themselves. The first account keeps it for the same reason.
			return nil, fmt.Errorf("you cannot remove superadmin from yourself or from the first account")
		}
		if err := deps.Coord.SetPlatformAdmin(p.ID, *p.PlatformAdmin); err != nil {
			return nil, err
		}
	}
	if p.Disabled != nil {
		if *p.Disabled && self {
			return nil, fmt.Errorf("you cannot disable your own account")
		}
		if err := deps.Coord.SetAccountDisabled(p.ID, *p.Disabled); err != nil {
			return nil, err
		}
	}
	return json.Marshal(map[string]any{"ok": true})
}

func handleAdminChannels(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	chs, err := deps.Coord.AllChannels()
	if err != nil {
		return nil, err
	}
	markManageable(deps, nil, chs)
	return json.Marshal(chs)
}

func handleBurn(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		Days      int    `json:"days"`
		ChannelID string `json:"channel_id,omitempty"`
	}
	_ = decodeParams(params, &p)
	if p.Days <= 0 || p.Days > 365 {
		p.Days = 7
	}
	b, err := deps.Coord.BurnSince(time.Now().AddDate(0, 0, -p.Days), p.ChannelID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(b)
}

// handleAdminAddToWorkspace puts an account into a workspace — how an account
// that signed up with its email alone is approved.
func handleAdminAddToWorkspace(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		AccountID   string `json:"account_id"`
		WorkspaceID string `json:"workspace_id"`
		Role        string `json:"role"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	switch p.Role {
	case "":
		p.Role = coord.RoleMember
	case coord.RoleMember, coord.RoleAdmin:
	default:
		return nil, fmt.Errorf("role must be member or admin (make an owner from the workspace page)")
	}
	if _, err := deps.Coord.AccountByID(p.AccountID); err != nil {
		return nil, fmt.Errorf("no such account")
	}
	if _, err := deps.Coord.WorkspaceByID(p.WorkspaceID); err != nil {
		return nil, fmt.Errorf("no such workspace")
	}
	if err := deps.Coord.AddWorkspaceMember(p.WorkspaceID, coord.MemberUser, p.AccountID, p.Role); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}

// handleAdminAccountDelete removes an account (coord.DeleteAccount). Not your
// own: the superadmin deleting themselves would leave the page open to nobody.
func handleAdminAccountDelete(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	if me := auth.IdentityFrom(ctx); me != nil && me.AccountID == p.ID {
		return nil, fmt.Errorf("you cannot delete your own account")
	}
	if err := deps.Coord.DeleteAccount(p.ID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}
