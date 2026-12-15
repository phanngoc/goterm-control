package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/infra"
)

func TestMachineAlerts(t *testing.T) {
	no := false
	s := infra.Snapshot{
		Host: infra.Host{DiskTotal: 100 << 30, DiskFree: 3 << 30},
		Apps: []infra.AppStatus{
			{Name: "ok", Status: "running"},
			{Name: "loop", Status: "errored", LastExit: "exit 1"},
			{Name: "deaf", Status: "running", Healthy: &no},
		},
		Services: []infra.Service{
			{Label: "com.gone", Loaded: true, Missing: "program /x"},
			{Label: "com.idle", Loaded: true, KeepAlive: true, LastExit: 78},
			{Label: "com.job", Loaded: true, KeepAlive: true, Scheduled: true},
		},
	}
	got := map[string]string{}
	for _, a := range machineAlerts(s) {
		got[a.ID] = a.Severity
	}
	want := map[string]string{
		"machine:app:loop": coord.AlertBad, "machine:app:deaf": coord.AlertWarn,
		"machine:launchd:com.gone": coord.AlertBad, "machine:launchd:com.idle": coord.AlertBad,
		"machine:disk": coord.AlertBad,
	}
	for id, sev := range want {
		if got[id] != sev {
			t.Errorf("%s: %q, want %q (all: %v)", id, got[id], sev, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("extra alerts: %v", got)
	}
}

func TestCloudAlerts(t *testing.T) {
	st := &CloudStatus{Providers: []CloudProvider{
		{Name: "cloudflare", Title: "Cloudflare", Built: true, Connected: true, Metrics: &deploy.Metrics{Requests: 1000, Errors: 300}},
		{Name: "fly", Title: "Fly.io", Built: true, Connected: true, Metrics: &deploy.Metrics{Requests: 1000, Errors: 10}},
		{Name: "aws", Title: "AWS", Built: true, Connected: true, Metrics: &deploy.Metrics{Error: "403"}},
		{Name: "vercel", Title: "Vercel", Built: true, Connected: false},
	}}
	got := cloudAlerts(st)
	if len(got) != 2 || got[0].ID != "cloud:cloudflare" || got[0].Severity != coord.AlertBad || got[1].ID != "cloud:aws" {
		t.Fatalf("cloud alerts: %+v", got)
	}
}

func TestAgentAlertsSkipRetired(t *testing.T) {
	db := testCoordDB(t)
	now := time.Now()
	if err := db.RegisterAgent(coord.Agent{ID: "a1"}); err != nil {
		t.Fatal(err)
	}
	got, err := agentAlerts(db, now)
	if err != nil || len(got) != 0 {
		t.Fatalf("a live agent alerted: %+v %v", got, err)
	}
	got, _ = agentAlerts(db, now.Add(10*time.Minute))
	if len(got) != 1 || !strings.Contains(got[0].Title, "a1") {
		t.Fatalf("a stopped agent did not alert: %+v", got)
	}
	got, _ = agentAlerts(db, now.Add(30*24*time.Hour))
	if len(got) != 0 {
		t.Fatalf("an agent gone for a month still alerts: %+v", got)
	}
}
