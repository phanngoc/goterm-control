package coord

import (
	"strings"
	"testing"
	"time"
)

// The case this exists for: a deploy restarts the gateway while a task is
// mid-run. Before this the task sat untouched for the rest of its ten-minute
// lease, and the reclaim that followed charged it an attempt it never used.
func TestARestartGivesTheWorkBackWithItsAttempt(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")

	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw2", AssignedTo: "bomclaw", Title: "visualize"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartRun(claimed.ID, "bomclaw", claimed.Attempts, ""); err != nil {
		t.Fatal(err)
	}
	if claimed.Attempts != 1 {
		t.Fatalf("attempts = %d after one claim", claimed.Attempts)
	}

	freed, err := db.ReleaseInterruptedRuns("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if len(freed) != 1 || freed[0] != task.ID {
		t.Fatalf("freed %v, want the task that was in flight", freed)
	}

	back, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if back.State != TaskSubmitted {
		t.Errorf("state = %q, want it back in the queue", back.State)
	}
	if back.Attempts != 0 {
		t.Errorf("attempts = %d — an interrupted claim never got to fail on its own terms,\n"+
			"and three deploys during one long task would kill it", back.Attempts)
	}
	if !back.LeaseUntil.Before(time.Now()) {
		t.Error("lease still held, so nothing can pick it up until it lapses — the whole problem")
	}

	// Claimable right now, not in ten minutes.
	again, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatalf("could not reclaim at once: %v", err)
	}
	if again.ID != task.ID {
		t.Fatalf("reclaimed %s", again.ID)
	}

	// And the run says what happened, rather than claiming to still be running.
	runs, err := db.TaskRuns(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if runs[0].Liveness != RunInterrupted {
		t.Errorf("first run liveness = %q, want %q", runs[0].Liveness, RunInterrupted)
	}
	if runs[0].EndedAt.IsZero() {
		t.Error("an interrupted run was left open")
	}
}

// The history is where "why did this stop for ten minutes" gets answered.
func TestARestartSaysSoInTheHistory(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "việc dài"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, _ := db.ClaimTask("bomclaw")
	if _, err := db.StartRun(claimed.ID, "bomclaw", claimed.Attempts, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReleaseInterruptedRuns("bomclaw"); err != nil {
		t.Fatal(err)
	}
	events, err := db.TaskEvents(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.ToState != TaskSubmitted || last.Note == "" {
		t.Fatalf("the board still cannot say why it stopped: %+v", last)
	}
}

// Another agent's run is not this one's to release. Three gateways share the
// database, and each only knows its own process just started.
func TestARestartLeavesOtherAgentsWorkAlone(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw3")
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", AssignedTo: "bomclaw3", Title: "của agent 3"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimTask("bomclaw3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartRun(claimed.ID, "bomclaw3", claimed.Attempts, ""); err != nil {
		t.Fatal(err)
	}

	freed, err := db.ReleaseInterruptedRuns("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if len(freed) != 0 {
		t.Fatalf("agent 1 restarting pulled agent 3's running task out from under it: %v", freed)
	}
	still, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if still.State != TaskWorking || still.ClaimedBy != "bomclaw3" {
		t.Fatalf("task disturbed: %+v", still)
	}
}

func TestFilingATaskUnderAProject(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "chưa xếp vào đâu"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetTaskChannel(task.ID, GeneralChannelID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ChannelID != GeneralChannelID {
		t.Fatalf("channel = %q", got.ChannelID)
	}
	// A project that does not exist would send the next run into a folder that
	// does not either.
	if err := db.SetTaskChannel(task.ID, "ch_khong_co"); err == nil {
		t.Error("filed under a project that does not exist")
	}
	// Clearing is allowed: a task can be taken back out of a project.
	if err := db.SetTaskChannel(task.ID, ""); err != nil {
		t.Fatal(err)
	}
}

// "Where did that work go" gets asked after the run ends, so a finished task
// has to be fileable; the history stays honest through the event log instead.
func TestAFinishedTaskCanStillBeFiled(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "xong rồi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTask("bomclaw"); err != nil {
		t.Fatal(err)
	}
	if err := db.CancelTask(task.ID, "bomclaw"); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := db.SetTaskChannel(task.ID, GeneralChannelID); err != nil {
		t.Fatalf("a finished task could not be filed, so nobody can find it again: %v", err)
	}
	after, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ChannelID != GeneralChannelID {
		t.Fatalf("channel = %q after filing", after.ChannelID)
	}
	// Finished work stops moving, and other code reads updated_at as when it
	// stopped — the dashboard closes a task's side-talk window with it.
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Error("filing a finished task moved its updated_at, which other code reads as when it stopped")
	}
	// The honesty is kept in the log rather than by refusing: the history still
	// says the run happened somewhere else.
	events, err := db.TaskEvents(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var filed bool
	for _, e := range events {
		if strings.Contains(e.Note, "filed") || strings.Contains(e.Note, GeneralChannelID) {
			filed = true
		}
	}
	if !filed {
		t.Error("the move was not written into the event log, so the record now reads as if the\n" +
			"work had always been in this project")
	}
}

// A task can carry several open run rows: one from a restart two deploys ago
// that the orphan reaper has not swept yet, and the live one. Refunding once
// per row would hand back attempts nobody lost — and this is not theoretical,
// the task that prompted this fix had exactly two.
func TestOnlyTheLiveClaimGetsItsAttemptBack(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "việc dài, hai lần deploy"})
	if err != nil {
		t.Fatal(err)
	}

	// Claim 1 is killed by a restart, and its run row is left open.
	first, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartRun(first.ID, "bomclaw", first.Attempts, ""); err != nil {
		t.Fatal(err)
	}
	// The lease lapses and the reaper reclaims it, charging attempt 2, without
	// anything having closed run 1.
	if _, err := db.conn.Exec(`UPDATE tasks SET state = ?, lease_until = ? WHERE id = ?`,
		TaskSubmitted, ts(time.Now().Add(-time.Minute)), task.ID); err != nil {
		t.Fatal(err)
	}
	second, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartRun(second.ID, "bomclaw", second.Attempts, ""); err != nil {
		t.Fatal(err)
	}
	if second.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", second.Attempts)
	}

	if _, err := db.ReleaseInterruptedRuns("bomclaw"); err != nil {
		t.Fatal(err)
	}
	back, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if back.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1: one open run is the live claim and the other is\n"+
			"a leftover — refunding for both hands back an attempt nobody lost", back.Attempts)
	}
	// Both rows are still closed out: a run that says "running" forever is its
	// own lie, whichever claim it belonged to.
	runs, err := db.TaskRuns(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.Liveness == RunRunning {
			t.Errorf("run %s (attempt %d) still claims to be running", r.ID, r.Attempt)
		}
	}
}

// openTurn is a room turn that became a card: a mention answered with a tool,
// its run open under the agent's name.
func openTurn(t *testing.T, db *DB, agent string) *Task {
	t.Helper()
	p, err := db.CreateProject("phim", "phim ngắn", OwnerUserID, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: p.ID, AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@" + agent + " đăng video lên",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.OpenMentionTask(*m, agent, "trace-1")
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// A room turn a restart cuts off is resumed in its thread, not queued: the
// queue is one task at a time, and a turn sent there could wait hours behind
// another for the few minutes it still needed. Its record stays working, its
// lease fresh, its session kept, and its line unread for the next watcher.
func TestARestartKeepsACutOffTurnForItsThread(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw2")
	task := openTurn(t, db, "bomclaw2")
	if err := db.SetSessionRef(task.ID, "bomclaw2", task.Attempts, SessionRef{Provider: "claude", SessionID: "cli-1"}); err != nil {
		t.Fatal(err)
	}
	// The gateway was down for longer than a lease.
	if _, err := db.conn.Exec(`UPDATE tasks SET lease_until = ? WHERE id = ?`, ts(time.Now().Add(-time.Hour)), task.ID); err != nil {
		t.Fatal(err)
	}

	freed, err := db.ReleaseInterruptedRuns("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	if len(freed) != 1 || freed[0] != task.ID {
		t.Fatalf("freed %v, want the turn that was in flight", freed)
	}
	got, _ := db.GetTask(task.ID)
	if got.State != TaskWorking || got.HandedOff() || got.ClaimedBy != "bomclaw2" {
		t.Fatalf("the record is %s (continuations %d, held by %q), want working, still the turn's", got.State, got.Continuations, got.ClaimedBy)
	}
	if !got.LeaseUntil.After(time.Now()) {
		t.Errorf("lease %v is not fresh: something could reap the record before the watcher resumes it", got.LeaseUntil)
	}
	if ref := ParseSessionRef(got.SessionRef); ref.SessionID != "cli-1" {
		t.Errorf("session ref %+v lost: the resumed turn would start over", ref)
	}
	if c, err := db.ClaimTask("bomclaw2"); err == nil {
		t.Fatalf("the task queue claimed %s; the thread resumes it", c.ID)
	}
	if unread, _ := db.UnreadMentions(MemberAgent, "bomclaw2", 10); len(unread) != 1 {
		t.Fatalf("%d unread mention(s), want the line the watcher resumes", len(unread))
	}
	if open := db.OpenMentionRecord(strings.TrimPrefix(task.ContextID, "mention_"), "bomclaw2"); open == nil || open.ID != task.ID {
		t.Fatalf("OpenMentionRecord = %+v, want %s", open, task.ID)
	}
	// Its run is closed as interrupted; the resumed turn opens the next.
	runs, _ := db.TaskRuns(task.ID)
	if len(runs) != 1 || runs[0].Liveness != RunInterrupted {
		t.Fatalf("runs = %+v, want the one interrupted", runs)
	}
}

// A record whose line nobody will look at again — a turn the Telegram bot
// started, whose line is not a mention — still goes to the queue, or nothing
// would ever finish it.
func TestARestartHandsAnUnwatchedTurnToTheQueue(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw2")
	task := openTurn(t, db, "bomclaw2")
	if _, err := db.MarkMentionsRead(MemberAgent, "bomclaw2", []string{strings.TrimPrefix(task.ContextID, "mention_")}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReleaseInterruptedRuns("bomclaw2"); err != nil {
		t.Fatal(err)
	}
	got, err := db.ClaimTask("bomclaw2")
	if err != nil || got.ID != task.ID {
		t.Fatalf("claim = %v, %v; want the turn, handed to the queue", got, err)
	}
	if !got.HandedOff() || !strings.Contains(got.Checkpoint, "restarted") {
		t.Errorf("handed off = %v, checkpoint %q", got.HandedOff(), got.Checkpoint)
	}
}

// Rows an earlier version left behind, and turns whose gateway was killed
// before it could say anything: fresh ones run, old ones are closed.
func TestStrandedTurnsAreQueuedWhileFreshAndClosedWhenOld(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw2")
	fresh := openTurn(t, db, "bomclaw2")
	old := openTurn(t, db, "bomclaw2")
	dead := openTurn(t, db, "bomclaw2")

	// The shape the old requeue left: submitted, never handed off.
	for _, id := range []string{fresh.ID, old.ID} {
		if _, err := db.conn.Exec(`UPDATE tasks SET state = ?, attempts = 0, lease_until = ? WHERE id = ?`,
			TaskSubmitted, ts(time.Now().Add(-time.Minute)), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.conn.Exec(`UPDATE tasks SET updated_at = ? WHERE id = ?`,
		ts(time.Now().Add(-14*24*time.Hour)), old.ID); err != nil {
		t.Fatal(err)
	}
	// And one still "working" a day after its turn last renewed its lease.
	if _, err := db.conn.Exec(`UPDATE tasks SET lease_until = ? WHERE id = ?`,
		ts(time.Now().Add(-25*time.Hour)), dead.ID); err != nil {
		t.Fatal(err)
	}
	// One whose lease lapsed an hour ago is a restart or a Mac asleep with
	// the turn in it, not a dead turn: it is left alone.
	asleep := openTurn(t, db, "bomclaw2")
	if _, err := db.conn.Exec(`UPDATE tasks SET lease_until = ? WHERE id = ?`,
		ts(time.Now().Add(-time.Hour)), asleep.ID); err != nil {
		t.Fatal(err)
	}

	queued, closed, err := db.ReapStrandedMentions(MentionStaleAfter)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 || queued[0] != fresh.ID {
		t.Errorf("queued %v, want only the fresh one", queued)
	}
	if len(closed) != 2 {
		t.Errorf("closed %v, want the two-week-old one and the dead one", closed)
	}
	got, err := db.ClaimTask("bomclaw2")
	if err != nil || got.ID != fresh.ID {
		t.Fatalf("claim = %v, %v; want the fresh turn", got, err)
	}
	for _, id := range []string{old.ID, dead.ID} {
		c, _ := db.GetTask(id)
		if c.State != TaskFailed || c.FailReason != FailInterrupted {
			t.Errorf("%s is %s/%s, want failed/interrupted", id, c.State, c.FailReason)
		}
	}
	if c, _ := db.GetTask(asleep.ID); c.State != TaskWorking {
		t.Errorf("a record an hour behind on its lease was reaped (%s)", c.State)
	}

	// A turn that is simply running is nobody's to reap.
	live := openTurn(t, db, "bomclaw2")
	if q, c, _ := db.ReapStrandedMentions(MentionStaleAfter); len(q)+len(c) != 0 {
		t.Errorf("reaped a running turn (%s): queued %v closed %v", live.ID, q, c)
	}

	// Brought back by a person, a closed one runs from the queue.
	if err := db.ResumeTask(old.ID, "owner", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(got.ID, "bomclaw2", TaskCompleted, "xong", got.Attempts); err != nil {
		t.Fatal(err)
	}
	again, err := db.ClaimTask("bomclaw2")
	if err != nil || again.ID != old.ID {
		t.Fatalf("after resume, claim = %v, %v; want the resumed turn", again, err)
	}
}

// The session a turn runs under is written down as soon as the CLI names it,
// without counting a turn: the cap counts turns that ended.
func TestNoteThreadSessionDoesNotCountATurn(t *testing.T) {
	db := testDB(t)
	if err := db.NoteThreadSession("m_1", "bomclaw2", "claude", "cli-1"); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetThreadSession("m_1", "bomclaw2")
	if got.SessionID != "cli-1" || got.Turns != 0 {
		t.Fatalf("after the CLI named it: %+v, want cli-1 and no turn counted", got)
	}
	if err := db.SaveThreadSession("m_1", "bomclaw2", "claude", "cli-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteThreadSession("m_1", "bomclaw2", "claude", "cli-2"); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetThreadSession("m_1", "bomclaw2")
	if got.SessionID != "cli-2" || got.Turns != 1 {
		t.Fatalf("after a turn and a new session: %+v, want cli-2 and one turn", got)
	}
}

// A room turn's run is not "lost" because its record's lease lapsed for a
// while — a Mac asleep with the turn in it. Only the mention reaper decides a
// record is dead.
func TestAnOrphanRunReapDoesNotTakeARoomTurn(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw2")
	task := openTurn(t, db, "bomclaw2")
	if _, err := db.conn.Exec(`UPDATE tasks SET lease_until = ? WHERE id = ?`, ts(time.Now().Add(-time.Hour)), task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`UPDATE task_runs SET started_at = ? WHERE task_id = ?`, ts(time.Now().Add(-2*time.Hour)), task.ID); err != nil {
		t.Fatal(err)
	}
	ids, err := db.ReapOrphanRuns(10 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("reaped %v: the turn's run was called lost while its record is working", ids)
	}
}

// A task anyone could take, cut off by a deploy, goes back to the agent whose
// CLI holds its conversation. All three gateways come back together; a peer
// claiming it first could not resume that session and would start over.
func TestARestartPinsUnassignedWorkToTheAgentHoldingItsSession(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	task, err := db.CreateTask(NewTask{CreatedBy: "owner", Title: "việc dài cho ai cũng được"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimTask("bomclaw2")
	if err != nil || claimed.ID != task.ID {
		t.Fatalf("claim: %v", err)
	}
	if _, err := db.StartRun(claimed.ID, "bomclaw2", claimed.Attempts, ""); err != nil {
		t.Fatal(err)
	}
	// The CLI named its session mid-run; a run cut off never reaches FinishRun.
	if err := db.NoteTaskSession(task.ID, "bomclaw2", SessionRef{Provider: "claude", SessionID: "cli-T"}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.ReleaseInterruptedRuns("bomclaw2"); err != nil {
		t.Fatal(err)
	}
	back, _ := db.GetTask(task.ID)
	if back.AssignedTo != "bomclaw2" {
		t.Errorf("assigned_to = %q, want the agent whose session it is", back.AssignedTo)
	}
	if ref := ParseSessionRef(back.SessionRef); ref.SessionID != "cli-T" {
		t.Errorf("session ref = %+v, want the one noted mid-run", ref)
	}
	if c, err := db.ClaimTask("bomclaw"); err == nil {
		t.Errorf("a peer claimed %s and would start the work over", c.ID)
	}
	if c, err := db.ClaimTask("bomclaw2"); err != nil || c.ID != task.ID {
		t.Errorf("its own agent could not take it back: %v", err)
	}
}

// The same when the run is canceled by the shutdown itself and gets to say
// so before the process exits.
func TestACanceledRunGoesBackToItsAgent(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	task, err := db.CreateTask(NewTask{CreatedBy: "owner", Title: "việc dài"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimTask("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	run, err := db.StartRun(claimed.ID, "bomclaw2", claimed.Attempts, "")
	if err != nil {
		t.Fatal(err)
	}
	back, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCanceled, Note: "run canceled",
		SessionRef: SessionRef{Provider: "claude", SessionID: "cli-T"}})
	if err != nil {
		t.Fatal(err)
	}
	if back.State != TaskSubmitted || back.AssignedTo != "bomclaw2" || back.Attempts != 0 {
		t.Errorf("after a canceled run: state %s, assigned %q, attempts %d", back.State, back.AssignedTo, back.Attempts)
	}
	_ = task
}

// Noting the session is fenced: a run that lost its task does not write over
// the session of whoever holds it now.
func TestNoteTaskSessionOnlyForTheHolder(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	task, err := db.CreateTask(NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTask("bomclaw"); err != nil {
		t.Fatal(err)
	}
	_ = db.NoteTaskSession(task.ID, "bomclaw2", SessionRef{Provider: "claude", SessionID: "not-mine"})
	_ = db.NoteTaskSession(task.ID, "bomclaw", SessionRef{Provider: "claude", SessionID: "mine"})
	got, _ := db.GetTask(task.ID)
	if ref := ParseSessionRef(got.SessionRef); ref.SessionID != "mine" {
		t.Errorf("session ref = %+v", ref)
	}
}
