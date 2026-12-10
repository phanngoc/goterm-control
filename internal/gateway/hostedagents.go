package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// The workspace's own agents, from its Agents page (coord/hostedagents.go).
//
// Anyone in the workspace sees who its agents are; only its owners and admins
// add, change, delete or restore one, and only they read an agent's
// instructions (owner decision 4, 2026-12-10). Each call names the workspace
// it acts on the way every workspace.* call does (currentWorkspace), so an
// admin of one workspace reaches no other's agents.

// hostedAgentMethods are the calls of the Agents page. init puts them in
// memberMethods and DetachedMethods: a workspace's members reach them, from
// the relay as from the dashboard.
var hostedAgentMethods = []string{
	"workspace.agents", "workspace.agent_save", "workspace.agent_delete",
	"workspace.agent_restore", "workspace.agent_purge", "workspace.cores",
}

func init() {
	for _, m := range hostedAgentMethods {
		memberMethods[m] = true
		DetachedMethods[m] = true
	}
}

// hostedAgentsView is the Agents page.
type hostedAgentsView struct {
	Agents    []*coord.HostedAgent `json:"agents"`
	Cores     []coord.Core         `json:"cores"`
	CanManage bool                 `json:"can_manage"`
	// Runner is the gateway carrying them now ("" = none: they answer
	// nothing until one takes the lease).
	Runner string `json:"runner"`
	// Used and Max are the counted agents (all but the default) and what
	// the plan allows; Max -1 = no cap.
	Used int    `json:"used"`
	Max  int    `json:"max"`
	Plan string `json:"plan"`
}

func handleWorkspaceAgents(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p workspaceParams
	_ = decodeParams(params, &p)
	ws, id, err := currentWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return hostedAgentsResponse(deps, ws, id == nil || id.CanManageWorkspace())
}

func hostedAgentsResponse(deps Deps, ws string, canManage bool) (json.RawMessage, error) {
	agents, err := deps.Coord.HostedAgents(ws, canManage)
	if err != nil {
		return nil, err
	}
	if !canManage {
		for _, a := range agents {
			a.SystemPrompt = ""
			a.CreatedBy = ""
		}
	}
	u, err := deps.Coord.WorkspaceUsage(ws)
	if err != nil {
		return nil, err
	}
	if agents == nil {
		agents = []*coord.HostedAgent{}
	}
	return json.Marshal(hostedAgentsView{Agents: agents, Cores: coord.Cores(), CanManage: canManage,
		Runner: deps.Coord.HostedRunner(), Used: u.Bots, Max: u.Plan.Bots, Plan: u.Plan.ID})
}

type agentSaveParams struct {
	WorkspaceID  string `json:"workspace_id,omitempty"`
	ID           string `json:"id,omitempty"` // "" = a new agent
	Name         string `json:"name"`
	Core         string `json:"core"`
	Model        string `json:"model"`
	SystemPrompt string `json:"system_prompt"`
}

func handleWorkspaceAgentSave(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p agentSaveParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	ws, id, err := manageHostedIn(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	core, ok := coord.CoreByID(p.Core)
	if !ok {
		return nil, fmt.Errorf("không có lõi %q", p.Core)
	}
	if !core.Ready {
		return nil, fmt.Errorf("lõi %s chưa dùng được: %s", core.Name, core.Reason)
	}
	model := strings.TrimSpace(p.Model)
	if !coord.CoreAllows(core, model) {
		return nil, fmt.Errorf("lõi %s không có model %q", core.Name, model)
	}
	in := coord.HostedAgentInput{Name: p.Name, Core: core.ID, Model: model, SystemPrompt: p.SystemPrompt}
	var a *coord.HostedAgent
	if p.ID == "" {
		by := coord.OwnerUserID
		if id != nil {
			by = id.AccountID
		}
		a, err = deps.Coord.CreateHostedAgent(ws, in, by, false)
	} else {
		a, err = deps.Coord.UpdateHostedAgent(ws, p.ID, in)
	}
	if err != nil {
		return nil, err
	}
	NotifyAgents(deps.Coord, a.ID, "", "about its settings")
	return json.Marshal(a)
}

type agentIDParams struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	ID          string `json:"id"`
}

func handleWorkspaceAgentLifecycle(ctx context.Context, deps Deps, params json.RawMessage, op string) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p agentIDParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	ws, _, err := manageHostedIn(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	// The carrier is told before a delete, while the agent is still hosted
	// in a room; it drops the agent on its next look either way.
	switch op {
	case "delete":
		_, err = deps.Coord.DeleteHostedAgent(ws, p.ID)
	case "restore":
		_, err = deps.Coord.RestoreHostedAgent(ws, p.ID)
	case "purge":
		if err = deps.Coord.PurgeHostedAgentNow(ws, p.ID); err == nil {
			// Now rather than at the carrier's next sweep: an admin who
			// asked for it gone should not find it in the bin a minute on.
			var a *coord.HostedAgent
			if a, err = deps.Coord.HostedAgentIn(ws, p.ID); err == nil {
				err = PurgeHostedAgent(deps.Coord, a)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	NotifyAgents(deps.Coord, p.ID, "", "about its "+op)
	return hostedAgentsResponse(deps, ws, true)
}

// manageHostedIn is the workspace the caller manages agents of: their own,
// as an owner or admin, never the operator's (its agents are gateways).
func manageHostedIn(ctx context.Context, asked string) (string, *auth.Identity, error) {
	ws, id, err := currentWorkspace(ctx, asked)
	if err != nil {
		return "", nil, err
	}
	if err := requireManager(id); err != nil {
		return "", nil, err
	}
	if ws == coord.DefaultWorkspaceID {
		return "", nil, fmt.Errorf("agent của workspace mặc định là các gateway của máy — thêm bằng `bomclaw` (docs/adding-an-agent.md)")
	}
	return ws, id, nil
}

func handleWorkspaceCores(deps Deps) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"cores": coord.Cores(), "runner": runnerOf(deps)})
}

func runnerOf(deps Deps) string {
	if deps.Coord == nil {
		return ""
	}
	return deps.Coord.HostedRunner()
}
