package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// The three controls a person has over a conversation with an agent, under
// the line they wrote and on the turn answering it:
//
//   - threads.stop   ■ Dừng: the turn in flight ends, nothing new is said.
//   - channels.edit  Sửa: the line changes; with resend, the agent answers
//     the new words.
//   - channels.resend Gửi lại: the agents the line addressed answer it again —
//     the same message, no copy in the thread.

type threadStopParams struct {
	RootID string `json:"root_id"`
}

func handleThreadStop(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p threadStopParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.RootID == "" {
		return nil, fmt.Errorf("root_id is required")
	}
	by := "owner"
	if me := auth.IdentityFrom(ctx); me != nil && !me.PlatformAdmin {
		by = me.AccountID
	}
	ids, err := deps.Coord.ThreadTaskIDs(p.RootID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		t, err := deps.Coord.GetTask(id)
		if err != nil || t.State != coord.TaskWorking {
			continue
		}
		if isRoomTurn(t) {
			break // stopRoomTurn below
		}
		// A run in the queue is canceled first — a stopped run is otherwise
		// refunded and queued again — and then cut by the runner's watcher.
		if _, err := deps.Coord.CancelTaskByPerson(t.ID, personOf(ctx)); err != nil {
			return nil, err
		}
		if err := deps.Coord.AddStop(t.ID, by); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"stopped": t.ID})
	}
	key, err := stopRoomTurn(deps, p.RootID, by)
	if err != nil {
		return nil, err
	}
	if key == "" {
		return nil, fmt.Errorf("không có lượt nào đang chạy trong thread này")
	}
	return json.Marshal(map[string]any{"stopped": key})
}

// isRoomTurn says whether a task is the record of a room turn — a mention or
// a direct line being answered in its thread — rather than a run the task
// runner carries. A room turn is stopped by its own watcher and is never
// canceled: there is no task to cancel, only a turn to end.
func isRoomTurn(t *coord.Task) bool {
	return t.Kind == coord.KindMention && !t.HandedOff()
}

// stopRoomTurn asks the room turn running in a thread to end, and returns
// the key the stop was left under ("" when no room turn is running there).
//
// Only room turns: a task run in the thread is left alone, never canceled.
// That is what lets an interrupting line (channels.post deliver=interrupt)
// use this without the risk of throwing a job away — a run is interrupted
// through tasks.followup, which re-runs it from the line.
func stopRoomTurn(deps Deps, rootID, by string) (string, error) {
	ids, err := deps.Coord.ThreadTaskIDs(rootID)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		t, err := deps.Coord.GetTask(id)
		if err != nil || t.State != coord.TaskWorking || !isRoomTurn(t) {
			continue
		}
		if err := deps.Coord.AddStop(t.ID, by); err != nil {
			return "", err
		}
		return t.ID, nil
	}
	// Not a task yet: the turn logs under the line it answers until its
	// first tool call. The newest log line says which line that is.
	keys, err := deps.Coord.ThreadLogKeys(rootID)
	if err != nil {
		return "", err
	}
	if e, err := deps.Coord.LastTaskLogOf(keys); err == nil && e != nil && strings.HasPrefix(e.TaskID, "turn_") &&
		!(e.Kind == coord.LogStatus && strings.HasPrefix(e.Label, "end:")) {
		if err := deps.Coord.AddStop(e.TaskID, by); err != nil {
			return "", err
		}
		return e.TaskID, nil
	}
	return "", nil
}

type messageControlParams struct {
	ID     string `json:"id"`
	Body   string `json:"body"`
	Resend bool   `json:"resend"`
}

// ownMessage is the caller's own line: only who wrote it may change it or
// ask for it to be answered again.
func ownMessage(ctx context.Context, deps Deps, id string) (*coord.ChannelMessage, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	m, err := deps.Coord.GetMessage(id)
	if err != nil {
		return nil, err
	}
	kind, who := author(ctx, deps, "")
	if m.AuthorKind != kind || m.AuthorID != who {
		return nil, fmt.Errorf("%w: chỉ người viết tin mới sửa hoặc gửi lại được", ErrForbidden)
	}
	return m, nil
}

func resend(deps Deps, m *coord.ChannelMessage) ([]string, error) {
	agents, err := deps.Coord.RearmMentions(m.ID)
	if err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		return nil, fmt.Errorf("tin này không gọi agent nào — nhắc @agent trong tin rồi gửi lại")
	}
	for _, a := range agents {
		deps.later(func() { NotifyAgents(deps.Coord, a, "", "about a line sent again in "+m.ChannelID) })
	}
	return agents, nil
}

func handleMessageEdit(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p messageControlParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	body := strings.TrimSpace(p.Body)
	if body == "" {
		return nil, fmt.Errorf("tin không được để trống")
	}
	m, err := ownMessage(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	if err := deps.Coord.UpdateMessageBody(m.ID, body); err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true}
	if p.Resend {
		agents, err := resend(deps, m)
		if err != nil {
			return nil, err
		}
		out["agents"] = agents
	}
	return json.Marshal(out)
}

func handleMessageResend(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p messageControlParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	m, err := ownMessage(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	agents, err := resend(deps, m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "agents": agents})
}
