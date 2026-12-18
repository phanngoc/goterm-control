package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/ngocp/goterm-control/internal/coord"
)

// tasks.pause / tasks.paused: the queue's pause switch on the Tasks page.
// Operator only — it holds every workspace's work — so neither is in
// memberMethods. Pausing cancels nothing: runs in flight are handed back to
// the queue by their runners within a couple of seconds, and a room's chat
// replies, which are not queue runs, carry on.

type tasksPauseParams struct {
	On bool `json:"on"`
}

func handleTasksPause(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tasksPauseParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	by := personOf(ctx)
	state, err := deps.Coord.SetTasksPaused(p.On, by)
	if err != nil {
		return nil, err
	}
	stopping := 0
	if p.On {
		stopping = queueRunsInFlight(deps.Coord)
		log.Printf("gateway: tasks paused by %s (%d runs going back to the queue)", by, stopping)
	} else {
		log.Printf("gateway: tasks resumed by %s", by)
		// Ring everyone so the queue starts now, not at the next tick.
		deps.later(func() { NotifyAgents(deps.Coord, "", "", "queue resumed") })
	}
	return json.Marshal(map[string]any{
		"paused": state.Paused, "by": state.By, "at": state.At, "stopping": stopping,
	})
}

func handleTasksPaused(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	return json.Marshal(deps.Coord.TasksPaused())
}

// queueRunsInFlight counts the working tasks a pause stops: every one but a
// room turn that has not been handed off to the queue.
func queueRunsInFlight(cdb *coord.DB) int {
	tasks, err := cdb.ListTasks(coord.TaskFilter{State: coord.TaskWorking, Limit: 1000})
	if err != nil {
		return 0
	}
	n := 0
	for i := range tasks {
		if !(tasks[i].Kind == coord.KindMention && !tasks[i].HandedOff()) {
			n++
		}
	}
	return n
}

// tasks.restart reopens a task a person cancelled, and what that cancel took
// down with it; see coord.RestartTask. Operator only, like tasks.resume.
func handleTaskRestart(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskIDParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	ids, err := deps.Coord.RestartTask(p.ID, personOf(ctx))
	if err != nil {
		return nil, err
	}
	if t, err := deps.Coord.GetTask(p.ID); err == nil {
		deps.later(func() { NotifyTaskCreated(deps.Coord, t) })
	}
	return json.Marshal(map[string]any{"reopened": len(ids), "ids": ids})
}
