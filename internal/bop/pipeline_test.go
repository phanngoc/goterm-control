package bop

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// releaseDesk: a Release object whose approval ships to infrastructure.
func releaseDesk(t *testing.T, health string) *Store {
	s := open(t)
	mustObject(t, s, ObjectSpec{Slug: "release", TitleAttr: "version", Attributes: []Attribute{
		{Slug: "version", Type: TypeText, Required: true},
		{Slug: "project", Type: TypeText},
		{Slug: "url", Type: TypeURL},
	}})
	if _, err := s.DefineWorkflow(sys, Workflow{Slug: "release_flow", Object: "release",
		States: []State{{Key: "draft"}, {Key: "deploying", Category: CategoryInProgress},
			{Key: "live", Category: CategoryDone}, {Key: "failed", Category: CategoryDone}},
		Transitions: []Transition{
			{Key: "approve", From: []string{"draft", "failed"}, To: "deploying", Guards: Guards{Roles: []string{"admin", "owner"}}},
			{Key: "mark_live", From: []string{"deploying"}, To: "live", Guards: Guards{Actors: []string{"system"}}},
			{Key: "mark_failed", From: []string{"deploying"}, To: "failed", Guards: Guards{Actors: []string{"system"}}},
		}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DefinePipeline(sys, Pipeline{Slug: "ship", Object: "release",
		On: []Trigger{{Transition: "approve"}},
		Jobs: map[string]Job{
			"deploy": {Uses: "fake_deploy", With: map[string]any{"project": "$record.project", "label": "v${record.version}"}},
			"smoke":  {Needs: []string{"deploy"}, Uses: "http", With: map[string]any{"url": health, "retries": 0}},
			"notify": {Needs: []string{"smoke"}, Uses: "fake_deploy", With: map[string]any{"project": "notify"}},
		},
		Outputs:   map[string]string{"url": "$jobs.deploy.url"},
		OnSuccess: &Then{Transition: "mark_live"},
		OnFailure: &Then{Transition: "mark_failed"},
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

var deploys atomic.Int32

func init() {
	RegisterRunner("fake_deploy", func(ctx context.Context, c RunnerCall) (map[string]any, error) {
		deploys.Add(1)
		p, _ := c.With["project"].(string)
		if p == "broken" {
			return nil, errors.New("build failed: exit 1")
		}
		fmt.Fprintf(c.Log, "deploying %s %v\n", p, c.With["label"])
		return map[string]any{"url": "https://" + p + ".example.com"}, nil
	})
}

func healthy(t *testing.T, code int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPipelineShipsAndMovesRecord(t *testing.T) {
	s := releaseDesk(t, healthy(t, 200))
	r := rec(t, s, "release", map[string]any{"version": "1.4.0", "project": "shop"})
	if _, err := s.Transition(member, TransitionRequest{Record: r.ID, Transition: "approve"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member approving a release: %v", err)
	}
	if _, err := s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"}); err != nil {
		t.Fatal(err)
	}
	runs, _ := s.Runs(member, r.ID, 0)
	if len(runs) != 1 || runs[0].Status != RunQueued || runs[0].Trigger != "transition:approve" {
		t.Fatalf("queued in the same transaction: %+v", runs)
	}
	if n := s.RunPending(context.Background(), "test"); n != 1 {
		t.Fatalf("ran %d", n)
	}
	got, _ := s.GetRecord(member, r.ID)
	if got.Data["status"] != "live" || got.Data["url"] != "https://shop.example.com" {
		t.Fatalf("record after ship: %v", got.Data)
	}
	run, _ := s.Run(member, runs[0].ID)
	if run.Status != RunSuccess || len(run.Jobs) != 3 {
		t.Fatalf("run: %+v", run)
	}
	for _, j := range run.Jobs {
		if j.Status != RunSuccess {
			t.Fatalf("job %s: %s %s", j.Job, j.Status, j.Error)
		}
		if j.Job == "deploy" && (j.Inputs["label"] != "v1.4.0" || j.Log == "") {
			t.Fatalf("deploy job inputs/log: %+v", j)
		}
	}
	ev, _ := s.Events(member, r.ID, 3)
	if ev[0].Kind != "pipeline.succeeded" || ev[1].Kind != "transition" || ev[1].Actor != "system:pipeline:ship" {
		t.Fatalf("timeline: %+v", ev)
	}
}

func TestPipelineFailureSkipsDependents(t *testing.T) {
	s := releaseDesk(t, healthy(t, 503))
	r := rec(t, s, "release", map[string]any{"version": "1.5.0", "project": "shop"})
	s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"})
	s.RunPending(context.Background(), "test")
	got, _ := s.GetRecord(member, r.ID)
	if got.Data["status"] != "failed" || got.Data["url"] != nil {
		t.Fatalf("failed ship: %v", got.Data)
	}
	runs, _ := s.Runs(member, r.ID, 0)
	run, _ := s.Run(member, runs[0].ID)
	st := map[string]string{}
	for _, j := range run.Jobs {
		st[j.Job] = j.Status
	}
	if run.Status != RunFailure || st["deploy"] != RunSuccess || st["smoke"] != RunFailure || st["notify"] != JobSkipped {
		t.Fatalf("statuses %v run %s %q", st, run.Status, run.Error)
	}
	// Retry from failed: approve again ships again.
	if _, err := s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"}); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestPipelineBuildErrorAndUnknownRunner(t *testing.T) {
	s := releaseDesk(t, healthy(t, 200))
	r := rec(t, s, "release", map[string]any{"version": "2", "project": "broken"})
	s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"})
	s.RunPending(context.Background(), "test")
	runs, _ := s.Runs(member, r.ID, 0)
	run, _ := s.Run(member, runs[0].ID)
	if run.Status != RunFailure || run.Jobs[0].Error != "build failed: exit 1" {
		t.Fatalf("build error: %+v", run)
	}
	s.DefinePipeline(sys, Pipeline{Slug: "ghost", Object: "release", On: []Trigger{{Event: "record.created"}},
		Jobs: map[string]Job{"x": {Uses: "nonexistent"}}})
	r2 := rec(t, s, "release", map[string]any{"version": "3"})
	s.RunPending(context.Background(), "test")
	runs, _ = s.Runs(member, r2.ID, 0)
	run, _ = s.Run(member, runs[0].ID)
	if run.Status != RunFailure || run.Jobs[0].Error == "" {
		t.Fatalf("unknown runner: %+v", run)
	}
}

func TestPipelineValidation(t *testing.T) {
	s := releaseDesk(t, "http://x")
	bad := []Pipeline{
		{Slug: "p1", Object: "release", Jobs: map[string]Job{"a": {Uses: "http"}}},
		{Slug: "p2", Object: "release", On: []Trigger{{Transition: "nope"}}, Jobs: map[string]Job{"a": {Uses: "http"}}},
		{Slug: "p3", Object: "release", On: []Trigger{{State: "live"}}, Jobs: map[string]Job{
			"a": {Uses: "http", Needs: []string{"b"}}, "b": {Uses: "http", Needs: []string{"a"}}}},
		{Slug: "p4", Object: "release", On: []Trigger{{State: "live"}}, Jobs: map[string]Job{"a": {Uses: "http", Needs: []string{"z"}}}},
		{Slug: "p5", Object: "release", On: []Trigger{{State: "live"}}, Jobs: map[string]Job{"a": {Uses: "http"}},
			Outputs: map[string]string{"status": "$jobs.a.status"}},
		{Slug: "p6", Object: "release", On: []Trigger{{State: "live", Transition: "approve"}}, Jobs: map[string]Job{"a": {Uses: "http"}}},
		{Slug: "p7", Object: "release", On: []Trigger{{State: "live"}}, Jobs: map[string]Job{"a": {Uses: "http", Timeout: "forever"}}},
	}
	for _, p := range bad {
		if _, err := s.DefinePipeline(sys, p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", p.Slug, err)
		}
	}
	if _, err := s.DefinePipeline(member, Pipeline{Slug: "p8"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member defining pipeline: %v", err)
	}
}

func TestDispatchCancelAndRecovery(t *testing.T) {
	s := releaseDesk(t, healthy(t, 200))
	r := rec(t, s, "release", map[string]any{"version": "1", "project": "shop"})
	if _, err := s.Dispatch(member, "ship", r.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member dispatch: %v", err)
	}
	id, err := s.Dispatch(admin, "ship", r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CancelRun(member, id); err != nil {
		t.Fatal(err)
	}
	if n := s.RunPending(context.Background(), "test"); n != 0 {
		t.Fatalf("cancelled run executed")
	}
	// A run left "running" by a dead worker fails on that worker's restart,
	// while another worker's running run is left alone.
	id2, _ := s.Dispatch(admin, "ship", r.ID)
	id3, _ := s.Dispatch(admin, "ship", r.ID)
	s.claim("dead")
	s.claim("alive")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.Work(ctx, "dead")
	r2, _ := s.Run(member, id2)
	r3, _ := s.Run(member, id3)
	if r2.Status != RunFailure || r3.Status != RunRunning {
		t.Fatalf("recovery: dead=%s alive=%s", r2.Status, r3.Status)
	}
}

func TestStateTriggerAndTransitionRunner(t *testing.T) {
	s := releaseDesk(t, healthy(t, 200))
	// When a release goes live, a follow-up pipeline approves the docs
	// release — which in turn queues the docs' own ship run.
	other := rec(t, s, "release", map[string]any{"version": "docs", "project": "docs"})
	s.DefinePipeline(sys, Pipeline{Slug: "after_live", Object: "release", On: []Trigger{{State: "live"}},
		Jobs: map[string]Job{"ship_docs": {Uses: "transition", With: map[string]any{"record": other.ID, "transition": "approve"}}}})
	r := rec(t, s, "release", map[string]any{"version": "9", "project": "shop"})
	s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"})
	s.RunPending(context.Background(), "test")
	runs, _ := s.Runs(member, r.ID, 0)
	if len(runs) != 2 || runs[0].Pipeline != "after_live" || runs[0].Status != RunSuccess {
		t.Fatalf("chained runs: %+v", runs)
	}
	docs, _ := s.GetRecord(member, other.ID)
	if docs.Data["status"] != "live" || docs.Data["url"] != "https://docs.example.com" {
		t.Fatalf("docs release shipped by the chain: %v", docs.Data)
	}
}

func TestJobIfSkipsWithoutFailing(t *testing.T) {
	s := releaseDesk(t, healthy(t, 200))
	s.DefinePipeline(sys, Pipeline{Slug: "ship", Object: "release", On: []Trigger{{Transition: "approve"}},
		Jobs: map[string]Job{
			"deploy": {Uses: "fake_deploy", With: map[string]any{"project": "$record.project"}},
			"smoke":  {Needs: []string{"deploy"}, Uses: "http", If: "$record.url", With: map[string]any{"url": "$record.url"}},
			"after":  {Needs: []string{"smoke"}, Uses: "fake_deploy", With: map[string]any{"project": "after"}},
		},
		OnSuccess: &Then{Transition: "mark_live"}, OnFailure: &Then{Transition: "mark_failed"}})
	r := rec(t, s, "release", map[string]any{"version": "1", "project": "shop"})
	s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"})
	s.RunPending(context.Background(), "test")
	runs, _ := s.Runs(member, r.ID, 0)
	run, _ := s.Run(member, runs[0].ID)
	st := map[string]string{}
	for _, j := range run.Jobs {
		st[j.Job] = j.Status
	}
	if run.Status != RunSuccess || st["smoke"] != JobSkipped || st["after"] != RunSuccess {
		t.Fatalf("if-skip: run=%s %v", run.Status, st)
	}
}
