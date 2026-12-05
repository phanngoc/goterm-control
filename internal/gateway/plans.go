package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Plans on the wire (coord/plans.go): the public price list, a workspace's
// own plan and usage, and the superadmin's view and manual assignment.

// HandlePlans answers GET /api/plans: the plans anyone may pick, for the
// landing page's pricing table. Public.
func HandlePlans(w http.ResponseWriter, r *http.Request) {
	var out []coord.Plan
	for _, p := range coord.Plans {
		if p.Public {
			out = append(out, p)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(out)
}

// handleWorkspacePlan is a workspace's plan and what it uses, for its members.
func handleWorkspacePlan(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string `json:"workspace_id"`
	}
	_ = decodeParams(params, &p)
	ws, _, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	u, err := deps.Coord.WorkspaceUsage(ws)
	if err != nil {
		return nil, err
	}
	return json.Marshal(u)
}

// AdminWorkspace is one workspace on the superadmin's page.
type AdminWorkspace struct {
	coord.WorkspaceInfo
	Usage *coord.WorkspaceUsageInfo `json:"usage"`
}

func handleAdminWorkspaces(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	wss, err := deps.Coord.ListWorkspaces()
	if err != nil {
		return nil, err
	}
	out := make([]AdminWorkspace, 0, len(wss))
	for _, w := range wss {
		u, err := deps.Coord.WorkspaceUsage(w.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, AdminWorkspace{WorkspaceInfo: w, Usage: u})
	}
	return json.Marshal(out)
}

func handleAdminSetPlan(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string `json:"workspace_id"`
		Plan        string `json:"plan"`
		PeriodEnd   string `json:"period_end,omitempty"` // YYYY-MM-DD, empty = no end
		Note        string `json:"note,omitempty"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	var end time.Time
	if p.PeriodEnd != "" {
		d, err := time.ParseInLocation("2006-01-02", p.PeriodEnd, time.Local)
		if err != nil {
			return nil, fmt.Errorf("period_end must be YYYY-MM-DD")
		}
		end = d.AddDate(0, 0, 1) // through the end of that day
	}
	by := "operator"
	if me := auth.IdentityFrom(ctx); me != nil {
		by = me.AccountID
	}
	if err := deps.Coord.SetWorkspacePlan(p.WorkspaceID, p.Plan, end, p.Note, by); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}

// handleAdminWorkspaceDelete removes a workspace and its rooms
// (coord.DeleteWorkspace). Superadmin only.
func handleAdminWorkspaceDelete(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if err := deps.Coord.DeleteWorkspace(p.WorkspaceID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}
