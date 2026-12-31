package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/projectvars"
)

// The ship engine as the dashboard calls it.

type envParams struct {
	ChannelID string `json:"channel_id"`
	WithDB    bool   `json:"with_db,omitempty"`
	DryRun    bool   `json:"dry_run,omitempty"`
	// AllowDirty publishes the folder as it is, uncommitted files included.
	AllowDirty bool `json:"allow_dirty,omitempty"`
	// Commit publishes that commit instead of HEAD.
	Commit string `json:"commit,omitempty"`
	// Env is "development" for DEV; "" or "production" is PROD. SkipDev
	// publishes a commit DEV has not passed.
	Env     string `json:"env,omitempty"`
	SkipDev bool   `json:"skip_dev,omitempty"`
	// ID names a deployment (env.logs, env.rollback, env.cancel).
	ID    string `json:"id,omitempty"`
	Limit int    `json:"limit,omitempty"`

	// env.setvar / env.unsetvar
	Name    string `json:"name,omitempty"`
	Value   string `json:"value,omitempty"`
	Scope   string `json:"scope,omitempty"`
	Build   bool   `json:"build,omitempty"`
	Runtime bool   `json:"runtime,omitempty"`
	Secret  bool   `json:"secret,omitempty"`
	// Backup is a kept copy's name (env.restore).
	Backup string `json:"backup,omitempty"`

	// env.requestvar / env.generatevar
	Why      string `json:"why,omitempty"`
	Required bool   `json:"required,omitempty"`
	Generate string `json:"generate,omitempty"`
	// env.decideproposal
	Approve bool `json:"approve,omitempty"`
	// env.policy: "" (default), "required" or "off"; Set marks a write.
	Mode string `json:"mode,omitempty"`
	Set  bool   `json:"set,omitempty"`
}

// EnvMethods are the env.* RPCs; the dispatcher and the relay both list them.
var EnvMethods = []string{
	"env.status", "env.deploy", "env.logs", "env.history", "env.rollback", "env.cancel",
	"env.vars", "env.setvar", "env.unsetvar", "env.backups", "env.backup", "env.github",
	"env.requestvar", "env.generatevar", "env.decideproposal", "env.applyvars", "env.policy",
}

// humanActor is the person calling, as the project variables record them.
func humanActor(ctx context.Context) projectvars.Actor {
	return projectvars.Actor{Kind: projectvars.ActorHuman, ID: caller(ctx).ID}
}

// EnvSlot is the ledger's slot for an environment's name.
func EnvSlot(env string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "", "production", "prod":
		return "", nil
	case "development", "dev":
		return coord.DevSlot, nil
	}
	return "", fmt.Errorf("%q is not an environment: development or production", env)
}

func caller(ctx context.Context) coord.Member {
	if id := auth.IdentityFrom(ctx); id != nil && id.AccountID != "" {
		return coord.Member{Kind: coord.MemberUser, ID: id.AccountID}
	}
	return coord.Member{Kind: coord.MemberUser, ID: coord.OwnerUserID}
}

func handleEnv(ctx context.Context, deps Deps, method string, params json.RawMessage) (json.RawMessage, error) {
	if deps.Envs == nil {
		return nil, fmt.Errorf("environments are run by the dashboard process (bomclaw dashboard), not by an agent's gateway")
	}
	var p envParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.ChannelID) == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	m := deps.Envs
	// A deployment named by id has to belong to the project named with it.
	own := func() (*coord.Deployment, error) {
		d, err := m.coord.GetDeployment(p.ID)
		if err != nil {
			return nil, err
		}
		if d.ChannelID != p.ChannelID {
			return nil, fmt.Errorf("%s is not a deployment of %s", p.ID, p.ChannelID)
		}
		return d, nil
	}
	switch method {
	case "env.status":
		return json.Marshal(m.Status(ctx, p.ChannelID))
	case "env.deploy":
		slot, err := EnvSlot(p.Env)
		if err != nil {
			return nil, err
		}
		d, err := m.Enqueue(ShipRequest{ChannelID: p.ChannelID, Slot: slot, By: caller(ctx), Trigger: "button",
			WithDB: p.WithDB, DryRun: p.DryRun, AllowDirty: p.AllowDirty, SkipDev: p.SkipDev, Commit: strings.TrimSpace(p.Commit)})
		if err != nil {
			return nil, err
		}
		return json.Marshal(m.view(d))
	case "env.logs":
		if p.ID == "" {
			return json.Marshal(map[string]string{"logs": m.Logs(p.ChannelID)})
		}
		d, err := own()
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"logs": m.LogOf(d.ID), "deployment": d})
	case "env.history":
		list, err := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: p.ChannelID, Limit: p.Limit})
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"deployments": list})
	case "env.rollback":
		d, err := m.Enqueue(ShipRequest{ChannelID: p.ChannelID, Kind: coord.DeployKindRollback, By: caller(ctx),
			Trigger: "button", TargetID: p.ID})
		if err != nil {
			return nil, err
		}
		return json.Marshal(d)
	case "env.cancel":
		if _, err := own(); err != nil {
			return nil, err
		}
		d, err := m.Cancel(p.ID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(d)

	case "env.vars":
		return m.varsView(p.ChannelID)
	case "env.setvar":
		if _, _, err := m.resolve(p.ChannelID); err != nil {
			return nil, err
		}
		in := projectvars.SetInput{Name: strings.TrimSpace(p.Name), Value: p.Value, Scope: p.Scope,
			Build: p.Build, Runtime: p.Runtime, Secret: p.Secret, Keep: true}
		if err := m.Vars.Set(p.ChannelID, in, humanActor(ctx)); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})
	case "env.unsetvar":
		if err := m.Vars.Unset(p.ChannelID, p.Name, p.Scope); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})
	case "env.requestvar":
		needs, err := m.Vars.Request(p.ChannelID, projectvars.RequestInput{Name: strings.TrimSpace(p.Name), Scope: p.Scope,
			Why: p.Why, Required: p.Required, Generate: p.Generate}, humanActor(ctx))
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true, "needs_value": needs})
	case "env.generatevar":
		if err := m.Vars.Generate(p.ChannelID, p.Name, p.Scope, p.Generate, humanActor(ctx)); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})
	case "env.decideproposal":
		pr, err := m.Vars.Decide(p.ID, p.Approve, humanActor(ctx))
		if err != nil {
			return nil, err
		}
		if pr.ChannelID != p.ChannelID {
			return nil, fmt.Errorf("%s is not a proposal of %s", p.ID, p.ChannelID)
		}
		return json.Marshal(pr)
	case "env.applyvars":
		var buf strings.Builder
		res, err := m.ApplyVars(ctx, p.ChannelID, caller(ctx), &buf)
		if err != nil {
			return nil, err
		}
		res.Logs = buf.String()
		return json.Marshal(res)
	case "env.policy":
		c, err := m.coord.GetChannel(p.ChannelID)
		if err != nil {
			return nil, err
		}
		if p.Set {
			if err := m.coord.SetAgentProdPolicy(c.WorkspaceID, p.Mode); err != nil {
				return nil, err
			}
		}
		return json.Marshal(m.policyView(c.WorkspaceID))

	case "env.backups":
		list := deploy.Backups(m.backupDir(p.ChannelID))
		if list == nil {
			list = []deploy.BackupFile{}
		}
		return json.Marshal(map[string]any{"backups": list})
	case "env.backup":
		var buf strings.Builder
		f, err := m.Backup(ctx, p.ChannelID, &buf)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"backup": f, "logs": buf.String()})
	case "env.github":
		return json.Marshal(m.GitHub(ctx, p.ChannelID))
	}
	return nil, fmt.Errorf("unknown method: %s", method)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = append([]string{"…"}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}
