package gateway

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// The schedules screen pages and filters through schedules.query and reads a
// schedule's history through schedules.runs. Both must be reachable from the
// detached dashboard process too.
func TestSchedulesQueryAndRunsRPC(t *testing.T) {
	cdb := testCoordDB(t)
	deps := Deps{Coord: cdb, AgentID: "a1"}
	for i := range 3 {
		if _, err := cdb.CreateSchedule(coord.NewSchedule{
			Name: fmt.Sprintf("disk-%d", i), CreatedBy: "a1", Kind: coord.ScheduleEvery, Spec: "10m", TZ: "UTC",
			PayloadKind: coord.PayloadCommand, Payload: coord.CommandPayload{Cmd: "df -h"},
			NextRunAt: time.Now().Add(time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	s, err := cdb.FindSchedule("disk-0")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{coord.ScheduleRunOK, coord.ScheduleRunFailed, coord.ScheduleRunOK} {
		if _, err := cdb.RecordScheduleRun(coord.ScheduleRun{ScheduleID: s.ID, Status: st}); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := handleSchedulesQuery(deps, json.RawMessage(`{"search":"disk","limit":2,"offset":0}`))
	if err != nil {
		t.Fatal(err)
	}
	var q struct {
		Schedules []struct {
			Name string `json:"name"`
			When string `json:"when"`
		} `json:"schedules"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatal(err)
	}
	if q.Total != 3 || len(q.Schedules) != 2 || q.Schedules[0].When == "" {
		t.Fatalf("query: %s", raw)
	}

	raw, err = handleScheduleRuns(deps, json.RawMessage(`{"id":"disk-0","status":"ok"}`))
	if err != nil {
		t.Fatal(err)
	}
	var r coord.RunPage
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if r.Total != 2 || len(r.Runs) != 2 || r.Counts["failed"] != 1 {
		t.Fatalf("runs: %s", raw)
	}

	for _, m := range []string{"schedules.query", "schedules.runs"} {
		if !DetachedMethods[m] {
			t.Errorf("%s is not answered by the dashboard process", m)
		}
	}
}
