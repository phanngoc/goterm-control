package coord

import (
	"testing"
	"time"
)

func TestAlertsOpenResolveReopen(t *testing.T) {
	db := testDB(t)
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	down := Alert{ID: "prod:ch_a", Source: "prod", Severity: AlertBad, Title: "PROD a down"}
	warn := Alert{ID: "credit:w_x", Source: "credit", Severity: AlertWarn, Title: "low"}

	if err := db.SyncAlerts([]string{"prod", "credit"}, []Alert{down, warn}, t0); err != nil {
		t.Fatal(err)
	}
	open, _ := db.OpenAlerts()
	if len(open) != 2 || open[0].ID != "prod:ch_a" {
		t.Fatalf("open: %+v", open)
	}

	// Too young to announce; then announced once.
	if n, _ := db.ClaimAlertNotices(3*time.Minute, t0.Add(time.Minute)); len(n) != 0 {
		t.Fatalf("a one-minute-old alert was announced: %+v", n)
	}
	// Five minutes of wall clock with no evaluation in between (the
	// machine slept): not announced.
	if n, _ := db.ClaimAlertNotices(3*time.Minute, t0.Add(5*time.Minute)); len(n) != 0 {
		t.Fatalf("an alert seen by one evaluation was announced: %+v", n)
	}
	if err := db.SyncAlerts([]string{"prod", "credit"}, []Alert{down, warn}, t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	n, _ := db.ClaimAlertNotices(3*time.Minute, t0.Add(5*time.Minute))
	if len(n) != 1 || n[0].ID != "prod:ch_a" || n[0].Cleared {
		t.Fatalf("notices: %+v", n)
	}
	if n, _ := db.ClaimAlertNotices(3*time.Minute, t0.Add(6*time.Minute)); len(n) != 0 {
		t.Fatalf("announced twice: %+v", n)
	}

	// The credit source could not be evaluated: its alert stays open. Prod
	// was evaluated and is fine: resolved, and the clearance announced.
	if err := db.SyncAlerts([]string{"prod"}, nil, t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	open, _ = db.OpenAlerts()
	if len(open) != 1 || open[0].ID != "credit:w_x" {
		t.Fatalf("after clearing prod: %+v", open)
	}
	n, _ = db.ClaimAlertNotices(3*time.Minute, t0.Add(11*time.Minute))
	if len(n) != 1 || !n[0].Cleared || n[0].ID != "prod:ch_a" {
		t.Fatalf("clearance: %+v", n)
	}
	if res, _ := db.RecentlyResolved(10); len(res) != 1 {
		t.Fatalf("resolved: %+v", res)
	}

	// It goes down again: a new episode, announced again.
	if err := db.SyncAlerts([]string{"prod"}, []Alert{down}, t0.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.SyncAlerts([]string{"prod"}, []Alert{down}, t0.Add(24*time.Minute)); err != nil {
		t.Fatal(err)
	}
	n, _ = db.ClaimAlertNotices(3*time.Minute, t0.Add(25*time.Minute))
	if len(n) != 1 || n[0].Cleared {
		t.Fatalf("reopened alert not announced: %+v", n)
	}

	if err := db.AckAlert("credit:w_x", "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := db.AckAlert("nope", "owner", t0); err == nil {
		t.Fatal("acked an alert that is not open")
	}
}
