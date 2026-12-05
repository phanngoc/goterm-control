package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// AI credit on the wire (coord/credits.go): a workspace's balance and what
// spent it, a room's router mode, and the superadmin recording a pack bought.

// handleWorkspaceCredits is the caller's workspace balance, its recent turns
// by cost and what was added to it.
func handleWorkspaceCredits(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string `json:"workspace_id"`
		Limit       int    `json:"limit"`
	}
	_ = decodeParams(params, &p)
	ws, _, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	bal, err := deps.Coord.CreditBalanceOf(ws)
	if err != nil {
		return nil, err
	}
	turns, grants, err := deps.Coord.CreditActivity(ws, p.Limit)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for i := range turns {
		if c := turns[i].ChannelID; c != "" {
			if _, ok := labels[c]; !ok {
				labels[c] = c
				if ch, err := deps.Coord.GetChannel(c); err == nil {
					labels[c] = "#" + ch.Name
				}
			}
		}
	}
	return json.Marshal(map[string]any{
		"workspace_id": ws, "balance": bal, "turns": turns, "grants": grants, "channels": labels,
		"credit_vnd": coord.CreditVND, "sandbox_per_minute": coord.SandboxCreditsPerMinute,
	})
}

// handleChannelSetAIMode sets a room's default router mode: "" (automatic),
// "nhanh" or "ky". Its managers' call (Authorize: requireManage).
func handleChannelSetAIMode(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ChannelID string `json:"channel_id"`
		Mode      string `json:"mode"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	mode := strings.TrimSpace(strings.ToLower(p.Mode))
	if mode == "auto" || mode == "tự động" {
		mode = ""
	}
	if err := deps.Coord.SetChannelAIMode(p.ChannelID, mode); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "mode": mode})
}

// handleAdminGrantCredits records credit added to a workspace: a pack bought
// (kind purchase) or a correction (kind adjust, either sign). Superadmin only.
func handleAdminGrantCredits(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		WorkspaceID string  `json:"workspace_id"`
		Credits     float64 `json:"credits"`
		Kind        string  `json:"kind"`
		Note        string  `json:"note"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.Kind == "" {
		p.Kind = coord.CreditPurchase
	}
	by := "operator"
	if me := auth.IdentityFrom(ctx); me != nil {
		by = me.AccountID
	}
	note := strings.TrimSpace(p.Note)
	if note == "" && p.Kind == coord.CreditPurchase {
		note = fmt.Sprintf("gói %.0f credit", p.Credits)
	}
	if err := deps.Coord.GrantCredits(p.WorkspaceID, p.Kind, p.Credits, note, by); err != nil {
		return nil, err
	}
	bal, err := deps.Coord.CreditBalanceOf(p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "balance": bal})
}
