package gateway

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
)

// A workspace's internet policy, on its own settings page (Workspace → Bảo
// mật Internet; docs/sandbox.md). Every member may read it — knowing why the
// agent could not open a page is half of asking for it — and its owners and
// admins change it. The operator's own workspace is never sandboxed, so the
// page says no policy applies there.

type networkView struct {
	coord.WorkspaceNetwork
	CanManage bool `json:"can_manage"`
	// Sandboxed is false for the operator's workspace: its turns run on the
	// host and no policy applies.
	Sandboxed bool `json:"sandboxed"`
	// Registries are always reachable in allowlist mode (and by builds):
	// egress.DefaultAllow plus the operator's sandbox.allow_domains.
	Registries []string            `json:"registries"`
	Blocked    []coord.EgressBlock `json:"blocked"`
}

func handleWorkspaceNetwork(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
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
	return networkResponse(deps, wsID, id == nil || id.CanManageWorkspace())
}

func networkResponse(deps Deps, wsID string, canManage bool) (json.RawMessage, error) {
	n, err := deps.Coord.WorkspaceNetwork(wsID)
	if err != nil {
		return nil, err
	}
	blocked, err := deps.Coord.EgressBlocks(wsID, 100)
	if err != nil {
		return nil, err
	}
	reg := append(append([]string(nil), egress.DefaultAllow...), deps.EgressAllow...)
	return json.Marshal(networkView{WorkspaceNetwork: n, CanManage: canManage, Sandboxed: !coord.Trusted(wsID),
		Registries: reg, Blocked: blocked})
}

func handleWorkspaceSetNetwork(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string   `json:"workspace_id,omitempty"`
		Mode        string   `json:"mode"`
		Allow       []string `json:"allow"`
		Deny        []string `json:"deny"`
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
	if !egress.ValidMode(p.Mode) {
		return nil, fmt.Errorf("chế độ %q không hợp lệ: open, allowlist hoặc off", p.Mode)
	}
	allow, err := egress.CleanPatterns(p.Allow)
	if err != nil {
		return nil, fmt.Errorf("danh sách cho phép: %w", err)
	}
	deny, err := egress.CleanPatterns(p.Deny)
	if err != nil {
		return nil, fmt.Errorf("danh sách chặn: %w", err)
	}
	by := "owner"
	if id != nil {
		by = id.AccountID
	}
	if err := deps.Coord.SetWorkspaceNetwork(coord.WorkspaceNetwork{WorkspaceID: wsID, Mode: p.Mode, Allow: allow, Deny: deny}, by); err != nil {
		return nil, err
	}
	// What the new policy lets through leaves the "blocked" list; what the
	// floor refuses (ports, private addresses) stays, since no policy lifts it.
	if blocked, err := deps.Coord.EgressBlocks(wsID, 0); err == nil {
		reg := append(append([]string(nil), egress.DefaultAllow...), deps.EgressAllow...)
		var now []string
		for _, b := range blocked {
			if b.Reason == egress.BlockPort || b.Reason == egress.BlockPrivate {
				continue
			}
			if reachable(p.Mode, append(reg, allow...), deny, b.Host) {
				now = append(now, b.Host)
			}
		}
		_ = deps.Coord.ClearEgressBlocks(wsID, now...)
	}
	return networkResponse(deps, wsID, true)
}

// reachable is the proxy's decision for a name, before the floor.
func reachable(mode string, allow, deny []string, host string) bool {
	switch {
	case mode == egress.ModeOff, egress.Allowed(deny, host):
		return false
	case mode == egress.ModeOpen:
		return true
	}
	return egress.Allowed(allow, host)
}

func handleWorkspaceNetworkDismiss(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string   `json:"workspace_id,omitempty"`
		Hosts       []string `json:"hosts"`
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
	if err := deps.Coord.ClearEgressBlocks(wsID, p.Hosts...); err != nil {
		return nil, err
	}
	return networkResponse(deps, wsID, true)
}
