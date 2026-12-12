package coord

import (
	"fmt"
	"testing"
	"time"
)

func TestQuerySchedulesFiltersAndPages(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	for i := range 25 {
		newSchedule(t, db, fmt.Sprintf("disk-%02d", i), now.Add(time.Duration(i+1)*time.Minute))
	}
	if _, err := db.CreateSchedule(NewSchedule{
		Name: "morning", CreatedBy: "test", Kind: ScheduleCron, Spec: "0 8 * * *", TZ: "UTC",
		PayloadKind: PayloadAgent, Payload: AgentPayload{Title: "Read the 100%_news"},
		NextRunAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	off := newSchedule(t, db, "paused", now.Add(time.Minute))
	if err := db.SetScheduleEnabled(off.ID, false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	bad := newSchedule(t, db, "flaky", now.Add(time.Minute))
	if _, _, err := db.ScheduleFailed(bad.ID, now); err != nil {
		t.Fatal(err)
	}

	page, err := db.QuerySchedules(ScheduleQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 28 || len(page.Schedules) != 10 {
		t.Fatalf("first page: total=%d len=%d", page.Total, len(page.Schedules))
	}
	last, err := db.QuerySchedules(ScheduleQuery{Limit: 10, Offset: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Schedules) != 8 {
		t.Fatalf("last page has %d", len(last.Schedules))
	}
	if got := last.Schedules[len(last.Schedules)-1].Name; got != "paused" {
		t.Errorf("disabled ones sort last, got %q", got)
	}

	check := func(q ScheduleQuery, want int) {
		t.Helper()
		p, err := db.QuerySchedules(q)
		if err != nil {
			t.Fatal(err)
		}
		if p.Total != want || len(p.Schedules) != min(want, 20) {
			t.Errorf("%+v: total=%d len=%d, want %d", q, p.Total, len(p.Schedules), want)
		}
	}
	check(ScheduleQuery{Search: "DISK-1"}, 10)         // case-insensitive, by name
	check(ScheduleQuery{Search: "100%_news"}, 1)       // payload, % and _ taken literally
	check(ScheduleQuery{Search: "%"}, 1)               // not a wildcard
	check(ScheduleQuery{PayloadKind: PayloadAgent}, 1) //
	check(ScheduleQuery{State: ScheduleStateDisabled}, 1)
	check(ScheduleQuery{State: ScheduleStateEnabled}, 27)
	check(ScheduleQuery{State: ScheduleStateFailing}, 1)
	check(ScheduleQuery{State: ScheduleStateEnabled, Search: "flaky"}, 1)

	if _, err := db.QuerySchedules(ScheduleQuery{State: "nope"}); err == nil {
		t.Error("an unknown state should be refused, not ignored")
	}
}

func TestScheduleRunsPageCountsAndPages(t *testing.T) {
	db := testDB(t)
	s := newSchedule(t, db, "disk", time.Now())
	other := newSchedule(t, db, "other", time.Now())
	base := time.Now().Add(-time.Hour)
	for i := range 30 {
		st := ScheduleRunOK
		if i%3 == 0 {
			st = ScheduleRunFailed
		}
		if _, err := db.RecordScheduleRun(ScheduleRun{
			ScheduleID: s.ID, Status: st, StartedAt: base.Add(time.Duration(i) * time.Minute),
			Output: fmt.Sprintf("run %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RecordScheduleRun(ScheduleRun{ScheduleID: other.ID, Status: ScheduleRunOK}); err != nil {
		t.Fatal(err)
	}

	p, err := db.ScheduleRunsPage(s.ID, "", 12, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 30 || len(p.Runs) != 12 || p.Counts[ScheduleRunFailed] != 10 || p.Counts[ScheduleRunOK] != 20 {
		t.Fatalf("page: total=%d len=%d counts=%v", p.Total, len(p.Runs), p.Counts)
	}
	if p.Runs[0].Output != "run 29" {
		t.Errorf("newest first, got %q", p.Runs[0].Output)
	}
	p2, err := db.ScheduleRunsPage(s.ID, "", 12, 24)
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.Runs) != 6 || p2.Runs[5].Output != "run 0" {
		t.Fatalf("last page: %d runs", len(p2.Runs))
	}
	f, err := db.ScheduleRunsPage(s.ID, ScheduleRunFailed, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if f.Total != 10 || len(f.Runs) != 10 {
		t.Fatalf("failed filter: total=%d len=%d", f.Total, len(f.Runs))
	}
	for _, r := range f.Runs {
		if r.Status != ScheduleRunFailed {
			t.Fatalf("filter leaked %s", r.Status)
		}
	}
	if _, err := db.ScheduleRunsPage(s.ID, "weird", 10, 0); err == nil {
		t.Error("an unknown run status should be refused")
	}
}
