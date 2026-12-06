package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/projectvars"
)

// Project variables on the ship engine: what the Ship tab shows, the line
// between what an agent does alone and what waits for a person, and pushing
// changed server-side values to PROD without a rebuild.

// VarsView is env.vars: everything the variables screen needs.
type VarsView struct {
	Vars []projectvars.Var `json:"vars"`
	// Missing are required secrets with no value, per environment a publish
	// would refuse.
	Missing map[string][]projectvars.Var `json:"missing"`
	// Staged is what changed since PROD's last deployment; empty when PROD
	// runs what is stored, or when nothing was published yet.
	Staged []projectvars.Change `json:"staged"`
	// StagedSince is the deployment Staged compares with.
	StagedSince string `json:"staged_since,omitempty"`
	// Proposals are agents' changes to production values waiting for a yes.
	Proposals []projectvars.Proposal `json:"proposals"`
	Policy    PolicyView             `json:"policy"`
}

// PolicyView is a workspace's agent production policy.
type PolicyView struct {
	WorkspaceID string `json:"workspace_id"`
	// Mode as stored: "" (default), "required", "off".
	Mode string `json:"mode"`
	// Required is what it comes to: does an agent's PROD publish wait?
	Required bool `json:"required"`
	// Default is what "" means for this workspace.
	Default bool `json:"default_required"`
}

func (m *EnvManager) policyView(workspaceID string) PolicyView {
	if workspaceID == "" {
		workspaceID = coord.DefaultWorkspaceID
	}
	mode, _ := m.coord.AgentProdPolicy(workspaceID)
	return PolicyView{WorkspaceID: workspaceID, Mode: mode,
		Required: m.coord.AgentProdApprovalRequired(workspaceID),
		Default:  workspaceID != coord.DefaultWorkspaceID}
}

func (m *EnvManager) varsView(channelID string) (json.RawMessage, error) {
	c, err := m.coord.GetChannel(channelID)
	if err != nil {
		return nil, err
	}
	vars, err := m.Vars.List(channelID)
	if err != nil {
		return nil, err
	}
	v := VarsView{Vars: nonNilVars(vars), Missing: map[string][]projectvars.Var{}, Staged: []projectvars.Change{},
		Policy: m.policyView(c.WorkspaceID)}
	for _, scope := range []string{deploy.ScopeProd, deploy.ScopePreview} {
		if miss, err := m.Vars.Missing(channelID, scope); err == nil && len(miss) > 0 {
			v.Missing[scope] = miss
		}
	}
	if changes, since, err := m.stagedChanges(channelID); err == nil {
		v.Staged, v.StagedSince = changes, since
	}
	if props, err := m.Vars.Proposals(channelID); err == nil {
		v.Proposals = props
	}
	if v.Proposals == nil {
		v.Proposals = []projectvars.Proposal{}
	}
	return json.Marshal(v)
}

func nonNilVars(v []projectvars.Var) []projectvars.Var {
	if v == nil {
		return []projectvars.Var{}
	}
	return v
}

// stagedChanges compares PROD's last good deployment's variables with what
// is stored now.
func (m *EnvManager) stagedChanges(channelID string) ([]projectvars.Change, string, error) {
	live, err := m.coord.LastGoodDeployment(channelID, "", "")
	if err != nil || live == nil {
		return []projectvars.Change{}, "", err
	}
	raw, err := m.coord.DeploymentManifest(live.ID)
	if err != nil || raw == "" {
		return []projectvars.Change{}, "", err
	}
	var deployed map[string]projectvars.ManifestEntry
	if err := json.Unmarshal([]byte(raw), &deployed); err != nil {
		return nil, "", err
	}
	now, err := m.Vars.Manifest(channelID, deploy.ScopeProd)
	if err != nil {
		return nil, "", err
	}
	changes := projectvars.Diff(deployed, now)
	if changes == nil {
		changes = []projectvars.Change{}
	}
	return changes, live.ID, nil
}

// prodGate is the server-side line an agent does not cross alone: in a
// workspace whose policy says so, an agent's PROD publish or rollback waits
// for a person's yes. The yes is the approval gate's (#337): one request,
// for that exact action, announced in the room, good for one run.
func (m *EnvManager) prodGate(c *coord.Channel, req ShipRequest) error {
	if req.By.Kind != coord.MemberAgent || req.Slot != "" || req.DryRun {
		return nil
	}
	if req.Kind != coord.DeployKindDeploy && req.Kind != coord.DeployKindRollback {
		return nil
	}
	if !m.coord.AgentProdApprovalRequired(c.WorkspaceID) {
		return nil
	}
	what := "publish"
	if req.Kind == coord.DeployKindRollback {
		what = "rollback"
	}
	target := firstNonEmptyStr(req.Commit, req.TargetID, "HEAD")
	command := fmt.Sprintf("bomclaw env %s %s --prod %s", what, c.ID, target)
	a, allowed, fresh, err := m.coord.CheckApprovalIn(req.By.ID, "prod-publish", command, req.TaskID, req.Thread,
		time.Now(), coord.DefaultApprovalTTL)
	if err != nil {
		return err
	}
	if allowed {
		return nil
	}
	if fresh {
		NotifyAgents(m.coord, req.By.ID, "", "about an approval request")
	}
	if a.State == coord.ApprovalDenied {
		return fmt.Errorf("the person refused this %s to PROD (%s): %s — do not try another way", what, a.ID, firstNonEmptyStr(a.Reason, "no reason given"))
	}
	next := "Say in your reply what you want to publish and why, then stop: the person will answer."
	if req.TaskID != "" {
		next = fmt.Sprintf("Park the task: `bomclaw task block --on human --ask \"Duyệt %s PROD %s?\"`; when it comes back approved, run the same command again.", what, c.ID)
	}
	return fmt.Errorf("publishing to PROD in this workspace needs a person's approval (request %s, they are being told). %s", a.ID, next)
}

// noteVarDrift logs the secrets that changed since target went out.
func (m *EnvManager) noteVarDrift(channelID, slot, targetID string, step func(string, ...any)) {
	raw, err := m.coord.DeploymentManifest(targetID)
	if err != nil || raw == "" {
		return
	}
	var then map[string]projectvars.ManifestEntry
	if json.Unmarshal([]byte(raw), &then) != nil {
		return
	}
	scope := deploy.ScopeProd
	if slot != "" {
		scope = deploy.ScopePreview
	}
	now, err := m.Vars.Manifest(channelID, scope)
	if err != nil {
		return
	}
	var names []string
	for _, ch := range projectvars.Diff(then, now) {
		if ch.Kind == projectvars.KindSecret {
			names = append(names, ch.Name+" ("+ch.What+")")
		}
	}
	if len(names) > 0 {
		step("variables: %s went out with different secrets than are stored now: %s — publish again to use the current ones",
			targetID, strings.Join(names, ", "))
	}
}

// ApplyResult is env.applyvars.
type ApplyResult struct {
	Applied []string `json:"applied"`
	// NeedsBuild are changes only a rebuild applies (build variables).
	NeedsBuild []string `json:"needs_build,omitempty"`
	Logs       string   `json:"logs,omitempty"`
}

// ApplyVars pushes PROD's server-side variables to the running app without
// building it again — Fly's `secrets deploy`, Laravel's staged changes. A
// changed build variable still needs a publish, and is named.
func (m *EnvManager) ApplyVars(ctx context.Context, channelID string, by coord.Member, log io.Writer) (*ApplyResult, error) {
	c, spec, err := m.resolve(channelID)
	if err != nil {
		return nil, err
	}
	if spec == nil {
		return nil, fmt.Errorf("%s declares no PROD environment", channelID)
	}
	if by.Kind == coord.MemberAgent && m.coord.AgentProdApprovalRequired(c.WorkspaceID) {
		return nil, fmt.Errorf("applying variables to PROD in this workspace is a person's call — ask them to press Áp ngay on the Ship tab")
	}
	if c.WorkspaceID != "" && c.WorkspaceID != coord.DefaultWorkspaceID {
		// A customer's Worker gets its app key and the gateway's address,
		// never project secrets directly (isolation.go): a publish is how
		// its variables change.
		return nil, fmt.Errorf("a customer project's variables reach PROD on its next publish")
	}
	prov, err := m.Provider(spec.Target)
	if err != nil {
		return nil, err
	}
	ap, ok := prov.(deploy.SecretApplier)
	if !ok {
		return nil, fmt.Errorf("%s cannot change a running app's variables without a deploy — publish instead", prov.Title())
	}
	changes, _, err := m.stagedChanges(channelID)
	if err != nil {
		return nil, err
	}
	res := &ApplyResult{Applied: []string{}}
	for _, ch := range changes {
		if ch.NeedsBuild {
			res.NeedsBuild = append(res.NeedsBuild, ch.Name)
		}
	}
	missing, err := m.Vars.Missing(channelID, deploy.ScopeProd)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, &deploy.MissingError{Scope: deploy.ScopeProd, Vars: missing}
	}
	vars, err := m.Vars.For(channelID, deploy.ScopeProd)
	if err != nil {
		return nil, err
	}
	r := spec.Resolve(c.Workspace, c.ID)
	var runtime []connectors.Var
	for _, v := range vars {
		if v.Runtime {
			runtime = append(runtime, connectors.Var{Name: v.Name, Value: v.Value, Connector: "project"})
			res.Applied = append(res.Applied, v.Name)
		}
	}
	if len(runtime) == 0 {
		return res, nil
	}
	if err := ap.ApplySecrets(ctx, r, runtime, log); err != nil {
		return nil, err
	}
	// The running app now has the stored values: record them against the
	// live deployment, so the screen stops calling them staged.
	if live, _ := m.coord.LastGoodDeployment(channelID, "", ""); live != nil {
		_ = m.coord.SetDeploymentManifest(live.ID, mergeRuntimeManifest(m, live.ID, channelID))
	}
	return res, nil
}

// mergeRuntimeManifest is the live deployment's manifest with its runtime
// entries replaced by what is stored now; build entries stay as built.
func mergeRuntimeManifest(m *EnvManager, liveID, channelID string) string {
	raw, _ := m.coord.DeploymentManifest(liveID)
	var then map[string]projectvars.ManifestEntry
	_ = json.Unmarshal([]byte(raw), &then)
	if then == nil {
		then = map[string]projectvars.ManifestEntry{}
	}
	now, err := m.Vars.Manifest(channelID, deploy.ScopeProd)
	if err != nil {
		return raw
	}
	for name, e := range then {
		if !e.Build {
			delete(then, name)
		}
	}
	for name, e := range now {
		if !e.Build {
			then[name] = e
		}
	}
	b, _ := json.Marshal(then)
	return string(b)
}
