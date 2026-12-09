package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/infra"
)

// The Business Object Platform's road to infrastructure: the runners its
// pipelines call. They live here, not in bop, because they use what only the
// dashboard process has — the EnvManager that publishes projects and the
// infra hub that restarts them — and bop must not import the gateway.
//
// Both runners act on a project room, and only on a room of the pipeline's
// own workspace: a pipeline is metadata a workspace admin wrote, and that
// must never reach another company's projects or the machine at large.

// RegisterBOPRunners makes deploy and infra available to pipelines.
func RegisterBOPRunners(deps Deps) {
	if deps.Envs != nil {
		bop.RegisterRunner("deploy", func(ctx context.Context, c bop.RunnerCall) (map[string]any, error) {
			return runDeploy(ctx, deps, c)
		})
	}
	bop.RegisterRunner("infra", func(ctx context.Context, c bop.RunnerCall) (map[string]any, error) {
		return runInfra(ctx, deps, c)
	})
	registerBOPCoord(deps)
}

// projectRoom resolves with.project to a project room of the run's
// workspace: a room (see workspaceRoom) with a folder behind it.
func projectRoom(cdb *coord.DB, workspace string, ref any) (*coord.Channel, error) {
	if s, _ := ref.(string); strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("with.project is required (a project room)")
	}
	c, err := workspaceRoom(cdb, workspace, ref)
	if err != nil {
		return nil, fmt.Errorf("no project room %q", strings.TrimPrefix(strings.TrimSpace(fmt.Sprint(ref)), "#"))
	}
	if c.Workspace == "" {
		return nil, fmt.Errorf("%s is a room without a project folder", c.ID)
	}
	return c, nil
}

// member turns a run's actor ("user:u1", "agent:bomclaw", "system:…") into
// who the publish is announced as.
func member(actor string) coord.Member {
	kind, id, _ := strings.Cut(actor, ":")
	if kind == coord.MemberUser {
		return coord.Member{Kind: coord.MemberUser, ID: id}
	}
	if kind == coord.MemberAgent {
		return coord.Member{Kind: coord.MemberAgent, ID: id}
	}
	return coord.Member{Kind: coord.MemberAgent, ID: "bop"}
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1" || x == "yes"
	case float64:
		return x != 0
	}
	return false
}

// runDeploy publishes a project to PROD through the same EnvManager the
// Publish button uses — same providers, same credentials, same announcement
// in the project's room — and the same queue, so a pipeline and a person
// cannot publish one project at once. with: project, with_db, dry_run,
// commit, include_uncommitted, rollback. Outputs: deployment, url, commit,
// version, health.
func runDeploy(ctx context.Context, deps Deps, c bop.RunnerCall) (map[string]any, error) {
	room, err := projectRoom(deps.Coord, c.Workspace, c.With["project"])
	if err != nil {
		return nil, err
	}
	req := ShipRequest{ChannelID: room.ID, Trigger: "pipeline", By: member(c.Actor),
		WithDB: truthy(c.With["with_db"]), DryRun: truthy(c.With["dry_run"]),
		AllowDirty: truthy(c.With["include_uncommitted"])}
	if s, _ := c.With["commit"].(string); strings.TrimSpace(s) != "" {
		req.Commit = strings.TrimSpace(s)
	}
	if truthy(c.With["rollback"]) {
		req.Kind = coord.DeployKindRollback
	}
	fmt.Fprintf(c.Log, "publishing %s (%s)%s\n", room.Name, room.ID, map[bool]string{true: " — dry run"}[req.DryRun])
	d, err := deps.Envs.Enqueue(req)
	if err != nil {
		return nil, err
	}
	d, err = deps.Envs.Await(ctx, d.ID)
	if log := deps.Envs.LogOf(d.ID); log != "" {
		fmt.Fprint(c.Log, log)
	}
	if err != nil {
		return nil, err
	}
	if d.Status != coord.DeploySucceeded {
		return nil, fmt.Errorf("%s", firstNonEmptyStr(d.Error, d.Status))
	}
	// The ledger is the record of what shipped; a pipeline's record (a
	// release) mirrors it through these outputs.
	return map[string]any{"project": room.ID, "deployment": d.ID, "url": d.URL, "commit": d.Commit,
		"version": d.VersionID, "health": d.Health, "dry_run": d.DryRun}, nil
}

// runInfra restarts, stops or starts the apps running inside a project's
// folder: the runtime supervisor's, and any pm2 still runs. with: project,
// verb (restart|stop|start), app (optional: one of them). It cannot name a
// LaunchAgent or a pid: those are the machine's, an operator's business.
// Outputs: apps.
func runInfra(ctx context.Context, deps Deps, c bop.RunnerCall) (map[string]any, error) {
	room, err := projectRoom(deps.Coord, c.Workspace, c.With["project"])
	if err != nil {
		return nil, err
	}
	verb, _ := c.With["verb"].(string)
	switch verb {
	case "restart", "stop", "start":
	default:
		return nil, fmt.Errorf("infra: with.verb must be restart, stop or start")
	}
	in := newInfra(deps)
	snap := in.Snapshot(ctx)
	folder := filepath.Clean(room.Workspace) + string(filepath.Separator)
	inside := func(cwd string) bool {
		return strings.HasPrefix(filepath.Clean(cwd)+string(filepath.Separator), folder)
	}
	want, _ := c.With["app"].(string)
	type target struct{ kind, name string }
	var targets []target
	for _, a := range snap.Apps {
		if inside(a.Cwd) && (want == "" || a.Name == want) {
			targets = append(targets, target{infra.KindApp, a.Name})
		}
	}
	for _, a := range snap.PM2 {
		if inside(a.Cwd) && (want == "" || a.Name == want) {
			targets = append(targets, target{infra.KindPM2, a.Name})
		}
	}
	if len(targets) == 0 {
		if want != "" {
			return nil, fmt.Errorf("infra: no app %q runs in %s", want, room.Name)
		}
		return nil, fmt.Errorf("infra: no app runs in %s (folder %s)", room.Name, room.Workspace)
	}
	names := make([]string, 0, len(targets))
	for _, t := range targets {
		r, err := in.Do(ctx, infra.Action{Kind: t.kind, Target: t.name, Verb: verb})
		if err != nil {
			return nil, fmt.Errorf("infra: %s %s: %w", verb, t.name, err)
		}
		fmt.Fprintf(c.Log, "%s\n%s\n", r.Ran, r.Output)
		names = append(names, t.name)
	}
	return map[string]any{"apps": strings.Join(names, ",")}, nil
}
