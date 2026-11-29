package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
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
}

// projectRoom resolves with.project — a room id, a name without "ch_", or a
// room name — to a project room of the run's workspace.
func projectRoom(cdb *coord.DB, workspace string, ref any) (*coord.Channel, error) {
	id, _ := ref.(string)
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if id == "" {
		return nil, fmt.Errorf("with.project is required (a project room)")
	}
	if cdb == nil {
		return nil, errNoCoord()
	}
	c, err := cdb.GetChannel(id)
	if err != nil && !strings.HasPrefix(id, "ch_") {
		c, err = cdb.GetChannel("ch_" + id)
	}
	if err != nil {
		all, lerr := cdb.ListChannels("", "")
		if lerr != nil {
			return nil, lerr
		}
		for i := range all {
			if strings.EqualFold(all[i].Name, id) && all[i].WorkspaceID == workspace {
				c, err = &all[i], nil
				break
			}
		}
	}
	if err != nil || c == nil {
		return nil, fmt.Errorf("no project room %q", id)
	}
	// Same answer whether the room is elsewhere or absent: a pipeline does not
	// learn what other workspaces hold.
	if c.WorkspaceID != workspace {
		return nil, fmt.Errorf("no project room %q", id)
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
// in the project's room. with: project, with_db, dry_run. Outputs: url.
func runDeploy(ctx context.Context, deps Deps, c bop.RunnerCall) (map[string]any, error) {
	room, err := projectRoom(deps.Coord, c.Workspace, c.With["project"])
	if err != nil {
		return nil, err
	}
	opts := deploy.Options{WithDB: truthy(c.With["with_db"]), DryRun: truthy(c.With["dry_run"])}
	fmt.Fprintf(c.Log, "publishing %s (%s)%s\n", room.Name, room.ID, map[bool]string{true: " — dry run"}[opts.DryRun])
	if _, err := deps.Envs.DeployBy(room.ID, opts, member(c.Actor)); err != nil {
		return nil, err
	}
	job, err := deps.Envs.Wait(ctx, room.ID)
	if log := deps.Envs.Logs(room.ID); log != "" {
		fmt.Fprint(c.Log, log)
	}
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, fmt.Errorf("deploy of %s vanished", room.ID)
	}
	if job.Error != "" {
		return nil, fmt.Errorf("%s", job.Error)
	}
	out := map[string]any{"project": room.ID}
	if job.Result != nil {
		out["url"] = job.Result.URL
		out["dry_run"] = job.Result.DryRun
	}
	return out, nil
}

// runInfra restarts, stops or starts the pm2 apps running inside a project's
// folder. with: project, verb (restart|stop|start), app (optional: one of
// them). It cannot name a LaunchAgent or a pid: those are the machine's, an
// operator's business. Outputs: apps.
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
	if snap.PM2Error != "" {
		return nil, fmt.Errorf("infra: pm2: %s", snap.PM2Error)
	}
	folder := filepath.Clean(room.Workspace) + string(filepath.Separator)
	want, _ := c.With["app"].(string)
	var apps []string
	for _, a := range snap.PM2 {
		inside := strings.HasPrefix(filepath.Clean(a.Cwd)+string(filepath.Separator), folder)
		if inside && (want == "" || a.Name == want) {
			apps = append(apps, a.Name)
		}
	}
	if len(apps) == 0 {
		if want != "" {
			return nil, fmt.Errorf("infra: no pm2 app %q runs in %s", want, room.Name)
		}
		return nil, fmt.Errorf("infra: no pm2 app runs in %s (folder %s)", room.Name, room.Workspace)
	}
	for _, name := range apps {
		r, err := in.Do(ctx, infra.Action{Kind: infra.KindPM2, Target: name, Verb: verb})
		if err != nil {
			return nil, fmt.Errorf("infra: %s %s: %w", verb, name, err)
		}
		fmt.Fprintf(c.Log, "%s\n%s\n", r.Ran, r.Output)
	}
	return map[string]any{"apps": strings.Join(apps, ",")}, nil
}
