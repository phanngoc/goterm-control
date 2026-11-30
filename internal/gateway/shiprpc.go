package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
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
}

// EnvMethods are the env.* RPCs; the dispatcher and the relay both list them.
var EnvMethods = []string{
	"env.status", "env.deploy", "env.logs", "env.history", "env.rollback", "env.cancel",
	"env.vars", "env.setvar", "env.unsetvar", "env.backups", "env.backup", "env.github",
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
		d, err := m.Enqueue(ShipRequest{ChannelID: p.ChannelID, By: caller(ctx), Trigger: "button",
			WithDB: p.WithDB, DryRun: p.DryRun, AllowDirty: p.AllowDirty, Commit: strings.TrimSpace(p.Commit)})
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
		vars, err := m.Vars.List(p.ChannelID)
		if err != nil {
			return nil, err
		}
		out := make([]deploy.EnvVar, 0, len(vars))
		for _, v := range vars {
			out = append(out, v.Masked())
		}
		return json.Marshal(map[string]any{"vars": out})
	case "env.setvar":
		if _, _, err := m.resolve(p.ChannelID); err != nil {
			return nil, err
		}
		v := deploy.EnvVar{Name: strings.TrimSpace(p.Name), Value: p.Value, Scope: p.Scope,
			Build: p.Build, Runtime: p.Runtime, Secret: p.Secret, UpdatedBy: caller(ctx).ID}
		if err := m.Vars.Set(p.ChannelID, v, true); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})
	case "env.unsetvar":
		if err := m.Vars.Unset(p.ChannelID, p.Name, p.Scope); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})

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
