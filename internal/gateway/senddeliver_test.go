package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Codex's Tab: a line the owner queued while the agent works in the thread
// is not read into that turn. It waits, and is answered as a turn of its own
// when that one ends — in the same thread session.
func TestAQueuedReplyWaitsForTheTurnInsteadOfSteeringIt(t *testing.T) {
	turn := &steerableTurn{}
	turn.reply, turn.newID = "đã deploy staging", "sess-1"
	deps, cdb := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 deploy lên staging")
	var queued *coord.ChannelMessage
	turn.duringTurn = func(TurnSink) {
		turn.duringTurn = nil
		p, _ := json.Marshal(map[string]any{"channel_id": coord.GeneralChannelID, "thread_root": ask.ID,
			"body": "xong thì deploy production", "notify": []string{"bomclaw2"}, "deliver": "queue"})
		raw, err := handleChannelPost(context.Background(), deps, p)
		if err != nil {
			t.Errorf("post: %v", err)
			return
		}
		queued = &coord.ChannelMessage{}
		_ = json.Unmarshal(raw, queued)
		w.steerRunning() // the doorbell it rang
	}

	w.sweep(context.Background())
	if len(turn.steered) != 0 {
		t.Fatalf("a queued line was steered into the running turn: %q", turn.steered)
	}
	if queued == nil || queued.Deliver != coord.DeliverQueue {
		t.Fatalf("posted line: %+v", queued)
	}
	if turn.count() != 2 {
		t.Fatalf("turns = %d, want the first and one for the queued line", turn.count())
	}
	if !strings.Contains(turn.prompts[1], "xong thì deploy production") {
		t.Fatalf("the second turn was not about the queued line:\n%s", turn.prompts[1])
	}
	if got, _ := cdb.GetMessage(queued.ID); got.Deliver != "" {
		t.Errorf("the line is still marked queued after a turn took it: %q", got.Deliver)
	}
}

// Esc and type: deliver=interrupt stops the room turn running in the thread,
// and the line is answered next — never folded into the turn it stops, and
// never marked read by the stop.
func TestAnInterruptingReplyStopsTheTurnAndIsAnsweredNext(t *testing.T) {
	old := steerPoll
	steerPoll = 20 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	turn := &interruptibleTurn{}
	deps, cdb := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 deploy lên staging")
	start := time.Now()
	turn.first = func(ctx context.Context, sink TurnSink) {
		sink.NoteTool("Bash(deploy staging)") // work: the turn becomes a task
		p, _ := json.Marshal(map[string]any{"channel_id": coord.GeneralChannelID, "thread_root": ask.ID,
			"body": "DỪNG. production chứ không phải staging", "notify": []string{"bomclaw2"}, "deliver": "interrupt"})
		if _, err := handleChannelPost(context.Background(), deps, p); err != nil {
			t.Errorf("post: %v", err)
			return
		}
		w.steerRunning()
	}

	w.sweep(context.Background())
	if len(turn.steered) != 0 {
		t.Fatalf("the interrupting line was steered into the turn it stops: %q", turn.steered)
	}
	if turn.count() != 2 {
		t.Fatalf("turns = %d, want the stopped one and one answering the line", turn.count())
	}
	if !strings.Contains(turn.prompts[1], "production chứ không phải staging") {
		t.Fatalf("the second turn was not about the owner's line:\n%s", turn.prompts[1])
	}
	// Stopped, not run out: the first turn would otherwise wait 3s.
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Fatalf("the turn was not stopped (took %v)", took)
	}
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 0 {
		t.Fatalf("still unread: %+v", left)
	}
}

// An interrupt from the room composer only ever ends a room turn. A task run
// in the thread is left running — tasks.followup is how one is interrupted,
// and canceling it from here would throw a job away.
func TestAnInterruptingReplyNeverCancelsATaskRun(t *testing.T) {
	f := newWSFixture(t)
	db := f.deps.Coord
	task, err := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "refactor",
		ChannelID: coord.GeneralChannelID})
	if err != nil {
		t.Fatal(err)
	}
	root, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: coord.GeneralChannelID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "📋 refactor", TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTask("bomclaw"); err != nil {
		t.Fatal(err)
	}
	raw, err := f.as(nil, "channels.post", map[string]any{"channel_id": coord.GeneralChannelID,
		"thread_root": root.ID, "body": "dừng lại", "deliver": "interrupt"})
	if err != nil {
		t.Fatal(err)
	}
	var m coord.ChannelMessage
	_ = json.Unmarshal(raw, &m)
	if m.Deliver != coord.DeliverQueue {
		t.Fatalf("an interrupting line is not held back from the turn: %+v", m)
	}
	if got, _ := db.GetTask(task.ID); got.State != coord.TaskWorking {
		t.Fatalf("the task run was %s by a room interrupt", got.State)
	}
	if db.TakeStop(task.ID) {
		t.Fatal("a stop was left for the task run")
	}

	// A room turn in a thread is what it stops.
	ask, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: coord.GeneralChannelID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw audit the game"})
	if err != nil {
		t.Fatal(err)
	}
	lw := coord.NewTurnLogWriter(db, ask.ID, "bomclaw")
	lw.Status("start", "trả lời")
	lw.Close()
	if _, err := f.as(nil, "channels.post", map[string]any{"channel_id": coord.GeneralChannelID,
		"thread_root": ask.ID, "body": "thôi khỏi", "deliver": "interrupt"}); err != nil {
		t.Fatal(err)
	}
	if !db.TakeStop("", coord.TurnLogKey(ask.ID)) {
		t.Fatal("the room turn was not asked to stop")
	}

	// Nothing to interrupt at the top of a room; and only known deliveries.
	if _, err := f.as(nil, "channels.post", map[string]any{"channel_id": coord.GeneralChannelID,
		"body": "x", "deliver": "interrupt"}); err == nil {
		t.Fatal("an interrupt outside a thread was accepted")
	}
	if _, err := f.as(nil, "channels.post", map[string]any{"channel_id": coord.GeneralChannelID,
		"body": "x", "deliver": "later"}); err == nil {
		t.Fatal("an unknown delivery was accepted")
	}
	// A thread of another room cannot be stopped by posting in this one.
	if _, err := f.as(nil, "channels.post", map[string]any{"channel_id": f.acmeGe,
		"thread_root": ask.ID, "body": "x", "deliver": "interrupt"}); err == nil {
		t.Fatal("an interrupt reached a thread of another room")
	}
}

// tasks.followup with queue: the line waits for the next run (mode "later")
// instead of being steered into the run in flight.
func TestAQueuedFollowUpIsNotSteeredIntoTheRun(t *testing.T) {
	f := newWSFixture(t)
	db := f.deps.Coord
	task, err := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "refactor"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTask("bomclaw"); err != nil {
		t.Fatal(err)
	}
	raw, err := f.as(nil, "tasks.followup", map[string]any{"id": task.ID, "message": "xong thì viết test", "queue": true})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		FollowUp coord.FollowUp `json:"followup"`
		Delivery string         `json:"delivery"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.FollowUp.Mode != coord.FollowUpLater || out.Delivery != "next-run" {
		t.Fatalf("queued follow-up: %+v", out)
	}
	if now, _ := db.QueuedFollowUps(task.ID); len(now) != 0 {
		t.Fatalf("the run in flight would take it: %+v", now)
	}
	if next, _ := db.TakeFollowUps(task.ID, "bomclaw"); len(next) != 1 {
		t.Fatalf("the next run would not: %+v", next)
	}
	// Interrupt wins over queue.
	raw, err = f.as(nil, "tasks.followup", map[string]any{"id": task.ID, "message": "dừng", "queue": true, "interrupt": true})
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &out)
	if out.FollowUp.Mode != coord.FollowUpInterrupt || out.Delivery != "interrupt" {
		t.Fatalf("queue+interrupt: %+v", out)
	}
}

// ■ Dừng, then a plain reply before the turn has looked for the stop (it
// polls every couple of seconds): the reply is the start of the next turn.
// Steered in, it was marked read and died with the turn it was typed into.
func TestAReplyRightAfterStopIsNotSteeredIntoTheDyingTurn(t *testing.T) {
	old := steerPoll
	steerPoll = 300 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	turn := &interruptibleTurn{}
	deps, cdb := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 deploy lên staging")
	turn.first = func(ctx context.Context, sink TurnSink) {
		sink.NoteTool("Bash(deploy staging)")
		stop, _ := json.Marshal(map[string]any{"root_id": ask.ID})
		if _, err := handleThreadStop(context.Background(), deps, stop); err != nil {
			t.Errorf("stop: %v", err)
			return
		}
		p, _ := json.Marshal(map[string]any{"channel_id": coord.GeneralChannelID, "thread_root": ask.ID,
			"body": "làm production thay vì staging", "notify": []string{"bomclaw2"}})
		if _, err := handleChannelPost(context.Background(), deps, p); err != nil {
			t.Errorf("post: %v", err)
			return
		}
		w.steerRunning()
	}

	w.sweep(context.Background())
	if len(turn.steered) != 0 {
		t.Fatalf("a reply typed after ■ Dừng was steered into the turn being stopped: %q", turn.steered)
	}
	if turn.count() != 2 || !strings.Contains(turn.prompts[1], "làm production thay vì staging") {
		t.Fatalf("turns = %d, want the stopped one and one answering the reply; prompts: %q", turn.count(), turn.prompts)
	}
}
