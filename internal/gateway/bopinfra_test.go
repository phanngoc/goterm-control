package gateway

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/deploy"
)

// A Release approved in the business layer ships the project through the
// real EnvManager (a dry run, so no credentials), and the outcome moves the
// Release on — the whole road from a workflow transition to infrastructure.
func TestBOPPipelineDeploysThroughEnvManager(t *testing.T) {
	m, c := envProject(t)
	if err := deploy.Write(c.Workspace, &deploy.Spec{Target: "cloudflare", Static: "dist"}); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Envs: m, Coord: m.coord}
	RegisterBOPRunners(deps)

	s, err := bop.Open(filepath.Join(t.TempDir(), "bop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ws := c.WorkspaceID
	sys := bop.Actor{Workspace: ws, Kind: "system"}
	if _, err := s.DefineObject(sys, bop.ObjectSpec{Slug: "release", Attributes: []bop.Attribute{
		{Slug: "version", Type: bop.TypeText}, {Slug: "project", Type: bop.TypeText}, {Slug: "deployed", Type: bop.TypeCheckbox},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DefineWorkflow(sys, bop.Workflow{Slug: "rel", Object: "release",
		States: []bop.State{{Key: "draft"}, {Key: "shipping"}, {Key: "live"}, {Key: "failed"}},
		Transitions: []bop.Transition{
			{Key: "ship", To: "shipping"},
			{Key: "ok", From: []string{"shipping"}, To: "live"},
			{Key: "ko", From: []string{"shipping"}, To: "failed"},
		}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DefinePipeline(sys, bop.Pipeline{Slug: "ship", Object: "release",
		On:        []bop.Trigger{{Transition: "ship"}},
		Jobs:      map[string]bop.Job{"publish": {Uses: "deploy", With: map[string]any{"project": "$record.project", "dry_run": true}}},
		Outputs:   map[string]string{"deployed": "$jobs.publish.dry_run"},
		OnSuccess: &bop.Then{Transition: "ok"}, OnFailure: &bop.Then{Transition: "ko"},
	}); err != nil {
		t.Fatal(err)
	}
	user := bop.Actor{Workspace: ws, Kind: "user", ID: "u1", Role: "owner"}
	ship := func(project string) (*bop.Record, *bop.PipelineRun) {
		r, _ := s.CreateRecord(user, "release", map[string]any{"version": "1", "project": project})
		if _, err := s.Transition(user, bop.TransitionRequest{Record: r.ID, Transition: "ship"}); err != nil {
			t.Fatal(err)
		}
		s.RunPending(context.Background(), "test")
		r, _ = s.GetRecord(user, r.ID)
		runs, _ := s.Runs(user, r.ID, 1)
		run, _ := s.Run(user, runs[0].ID)
		return r, run
	}

	r, run := ship(c.Name)
	if r.Data["status"] != "live" || run.Status != bop.RunSuccess || r.Data["deployed"] != true {
		t.Fatalf("shipped: %v run=%s %q jobs=%+v", r.Data, run.Status, run.Error, run.Jobs)
	}
	if !strings.Contains(run.Jobs[0].Log, "wrangler") && !strings.Contains(run.Jobs[0].Log, "done") {
		t.Errorf("deploy log not captured: %q", run.Jobs[0].Log)
	}

	// Another workspace's pipeline cannot reach this project.
	other := bop.Actor{Workspace: "ws_other", Kind: "system"}
	s.DefineObject(other, bop.ObjectSpec{Slug: "release", Attributes: []bop.Attribute{{Slug: "project", Type: bop.TypeText}}})
	s.DefinePipeline(other, bop.Pipeline{Slug: "steal", Object: "release", On: []bop.Trigger{{Event: "record.created"}},
		Jobs: map[string]bop.Job{"publish": {Uses: "deploy", With: map[string]any{"project": c.ID, "dry_run": true}}}})
	x, _ := s.CreateRecord(other, "release", map[string]any{"project": c.ID})
	s.RunPending(context.Background(), "test")
	runs, _ := s.Runs(other, x.ID, 1)
	run, _ = s.Run(other, runs[0].ID)
	if run.Status != bop.RunFailure || !strings.Contains(run.Jobs[0].Error, "no project room") {
		t.Fatalf("cross-workspace deploy: %s %+v", run.Status, run.Jobs)
	}

	// A project with nothing declared fails the run, and the release follows.
	_, run = ship("nope")
	if run.Status != bop.RunFailure {
		t.Fatalf("unknown project: %+v", run)
	}
}
