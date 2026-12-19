package coord

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A ticket created in the backlog is not work yet: nothing may claim it, not
// even the agent it is addressed to, and no sweeper moves it.
func TestBacklogTaskIsNotClaimable(t *testing.T) {
	db := testDB(t)
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", AssignedTo: "bomclaw3",
		Title: "cấp ticket", Level: "task", Backlog: true})
	if err != nil {
		t.Fatal(err)
	}
	if task.State != TaskBacklog || task.Level != LevelTask || task.Title != "[Task] cấp ticket" {
		t.Fatalf("created: state=%s level=%q title=%q", task.State, task.Level, task.Title)
	}
	got, _ := db.GetTask(task.ID)
	if got.State != TaskBacklog || got.Level != LevelTask {
		t.Fatalf("stored: state=%s level=%q", got.State, got.Level)
	}
	for _, agent := range []string{"bomclaw3", "bomclaw", "bomclaw2"} {
		if c, err := db.ClaimTask(agent); !errors.Is(err, ErrNoTask) {
			t.Fatalf("%s claimed a backlog task: %+v, %v", agent, c, err)
		}
	}
	if ids, err := db.ReapExhausted(); err != nil || len(ids) != 0 {
		t.Fatalf("reap touched the backlog: %v %v", ids, err)
	}
	_ = db.RegisterAgent(Agent{ID: "bomclaw3"})
	if _, err := db.conn.Exec(`UPDATE agents SET last_seen_at = ? WHERE id = 'bomclaw3'`,
		ts(time.Now().Add(-24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if ids, err := db.RelaxDeadAssignments(time.Minute); err != nil || len(ids) != 0 {
		t.Fatalf("relax touched the backlog: %v %v", ids, err)
	}
	if got, _ := db.GetTask(task.ID); got.State != TaskBacklog || got.AssignedTo != "bomclaw3" {
		t.Fatalf("after sweeps: state=%s assigned=%q", got.State, got.AssignedTo)
	}
}

// task start is the gate between Backlog and the queue: a task-level ticket
// needs its plan and its bar, and the refusal names everything missing.
func TestStartRefusesTaskWithoutPlan(t *testing.T) {
	db := testDB(t)
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "x", Level: "task", Backlog: true})
	if err != nil {
		t.Fatal(err)
	}

	_, err = db.StartTask(task.ID, "bomclaw")
	var gate *StartGateError
	if !errors.As(err, &gate) {
		t.Fatalf("start without plan or acceptance: %v, want a StartGateError", err)
	}
	if len(gate.Missing) != 2 || !strings.Contains(err.Error(), "plan") || !strings.Contains(err.Error(), "acceptance") {
		t.Fatalf("refusal should name both the plan and the acceptance: %v", err)
	}
	if !strings.Contains(err.Error(), "bomclaw task plan --id "+task.ID) {
		t.Errorf("refusal should say how to add the plan: %v", err)
	}
	if got, _ := db.GetTask(task.ID); got.State != TaskBacklog {
		t.Fatalf("a refused start moved the task to %s", got.State)
	}

	if err := db.SetAcceptance(task.ID, "1. it works"); err != nil {
		t.Fatal(err)
	}
	_, err = db.StartTask(task.ID, "bomclaw")
	if !errors.As(err, &gate) || len(gate.Missing) != 1 || !strings.Contains(err.Error(), "plan") ||
		strings.Contains(err.Error(), "acceptance") {
		t.Fatalf("with acceptance, only the plan should be missing: %v", err)
	}

	if _, _, err := db.PutPlan(task.ID, "bomclaw", []byte("# Plan\n- do it"), "plan.md"); err != nil {
		t.Fatal(err)
	}
	started, err := db.StartTask(task.ID, "bomclaw")
	if err != nil {
		t.Fatalf("start with plan and acceptance: %v", err)
	}
	if started.State != TaskSubmitted {
		t.Fatalf("started: %s, want submitted", started.State)
	}
	claimed, err := db.ClaimTask("bomclaw3")
	if err != nil || claimed.ID != task.ID {
		t.Fatalf("a started task should be claimable: %+v %v", claimed, err)
	}
	if _, err := db.StartTask(task.ID, "bomclaw"); err == nil || !strings.Contains(err.Error(), "not in the backlog") {
		t.Fatalf("starting a task that is already running: %v", err)
	}
	evs, _ := db.TaskEvents(task.ID)
	var sawStart bool
	for _, e := range evs {
		if e.FromState == TaskBacklog && e.ToState == TaskSubmitted {
			sawStart = true
		}
	}
	if !sawStart {
		t.Errorf("no backlog → submitted event: %+v", evs)
	}
}

// Epic and story are started once they are split: at least one child.
func TestStartEpicNeedsAChild(t *testing.T) {
	db := testDB(t)
	epic, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "board", Level: "epic", Backlog: true})
	if err != nil {
		t.Fatal(err)
	}
	if epic.Title != "[Epic] board" {
		t.Fatalf("title: %q", epic.Title)
	}
	_, err = db.StartTask(epic.ID, "bomclaw")
	var gate *StartGateError
	if !errors.As(err, &gate) || !strings.Contains(err.Error(), "child") {
		t.Fatalf("epic without children: %v", err)
	}
	// A backlog parent can be split: that is how it becomes startable.
	child, err := db.CreateSubTask(epic.ID, "bomclaw", NewTask{Title: "story one", Level: "story", Backlog: true,
		Body: strings.Repeat("enough of a brief to stand alone. ", 3), Acceptance: "1. done"})
	if err != nil {
		t.Fatalf("child of a backlog epic: %v", err)
	}
	if child.State != TaskBacklog || child.Level != LevelStory || child.Title != "[Story] story one" {
		t.Fatalf("child: state=%s level=%s title=%q", child.State, child.Level, child.Title)
	}
	// Split, it left the backlog by itself to wait on its children
	// (parkOnChildren), so starting it is already done — not an error, and
	// it does not put it back in the queue.
	got, err := db.StartTask(epic.ID, "bomclaw")
	if err != nil {
		t.Fatalf("epic with a child: %v", err)
	}
	if got.State != TaskBlocked || got.BlockedOn != BlockedOnChildren {
		t.Fatalf("start of a split epic: %s on %q, want blocked on children", got.State, got.BlockedOn)
	}
	// A canceled child is not a split. A row from before parkOnChildren — a
	// story still in the backlog with a child — is what the gate still sees.
	story, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "s", Level: "story", Backlog: true})
	c2, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "t", Backlog: true, ParentID: story.ID,
		ContextID: story.ContextID, Kind: KindSub, Depth: 1})
	if err := db.CancelTask(c2.ID, "bomclaw"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartTask(story.ID, "bomclaw"); !errors.As(err, &gate) {
		t.Fatalf("story whose only child was canceled: %v, want refused", err)
	}
}

// No level, no gate: a backlog ticket that is not part of the workflow starts
// on request.
func TestStartWithoutLevelHasNoGate(t *testing.T) {
	db := testDB(t)
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "plain", Backlog: true})
	if err != nil {
		t.Fatal(err)
	}
	if task.State != TaskBacklog || task.Level != "" {
		t.Fatalf("created: %s %q", task.State, task.Level)
	}
	if got, err := db.StartTask(task.ID, "human"); err != nil || got.State != TaskSubmitted {
		t.Fatalf("start: %+v %v", got, err)
	}
	if _, err := db.StartTask("t_nope", "human"); err == nil {
		t.Fatal("starting a task that does not exist should fail")
	}
}

// Everything that existed before levels keeps working exactly as it did.
func TestLegacyTaskUnchanged(t *testing.T) {
	db := testDB(t)
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "fix the bug"})
	if err != nil {
		t.Fatal(err)
	}
	if task.State != TaskSubmitted || task.Level != "" || task.Title != "fix the bug" {
		t.Fatalf("created: state=%s level=%q title=%q", task.State, task.Level, task.Title)
	}
	claimed, err := db.ClaimTask("bomclaw2")
	if err != nil || claimed.ID != task.ID || claimed.State != TaskWorking {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	if err := db.FinishTask(task.ID, "bomclaw2", TaskCompleted, "done", claimed.Attempts); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetTask(task.ID)
	if got.State != TaskCompleted || got.Result != "done" || got.Level != "" {
		t.Fatalf("finished: %+v", got)
	}
	evs, _ := db.TaskEvents(task.ID)
	if len(evs) != 3 || evs[0].ToState != TaskSubmitted || evs[1].ToState != TaskWorking || evs[2].ToState != TaskCompleted {
		t.Fatalf("history: %+v", evs)
	}
}

// The migration reads levels out of the old title prefixes, and running it
// again changes nothing and fails nothing.
func TestLevelBackfillIsRerunnable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coord.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Turn it back into a v38 database: no level column at all.
	if _, err := db.conn.Exec(`ALTER TABLE tasks DROP COLUMN level`); err != nil {
		t.Fatalf("drop level: %v", err)
	}
	titles := map[string]string{
		"[Story] x":     LevelStory,
		"[epic] y":      LevelEpic,
		"  [TASK] z":    LevelTask,
		"[Fix] w":       "",
		"plain":         "",
		"story [Story]": "",
	}
	ids := map[string]string{}
	for title := range titles {
		id := "t_" + strings.NewReplacer(" ", "_", "[", "", "]", "").Replace(title)
		ids[title] = id
		if _, err := db.conn.Exec(`INSERT INTO tasks (id, context_id, created_by, title, lease_until, created_at, updated_at)
			VALUES (?, 'ctx', 'bomclaw', ?, ?, ?, ?)`, id, title, ts(time.Now()), ts(time.Now()), ts(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	for round := 1; round <= 2; round++ {
		db, err := Open(path)
		if err != nil {
			t.Fatalf("migration round %d: %v", round, err)
		}
		for title, want := range titles {
			got, err := db.GetTask(ids[title])
			if err != nil {
				t.Fatal(err)
			}
			if got.Level != want {
				t.Errorf("round %d: %q → level %q, want %q", round, title, got.Level, want)
			}
		}
		var v string
		_ = db.conn.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v)
		if v != fmt.Sprint(schemaVersion) {
			t.Errorf("schema_version %s, want %d", v, schemaVersion)
		}
		db.Close()
	}
}

// task plan files a new version each time; the newest is the plan.
func TestPlanIsVersioned(t *testing.T) {
	db := testDB(t)
	task, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "x", Level: "task", Backlog: true})
	a1, v1, err := db.PutPlan(task.ID, "bomclaw", []byte("v1"), "plan.md")
	if err != nil || v1 != 1 {
		t.Fatalf("first plan: %v v%d", err, v1)
	}
	a2, v2, err := db.PutPlan(task.ID, "bomclaw", []byte("v2"), "plan.md")
	if err != nil || v2 != 2 || a2.ID == a1.ID {
		t.Fatalf("second plan: %v v%d", err, v2)
	}
	if a2.Title != PlanTitle || a2.Kind != ArtifactDocument {
		t.Fatalf("plan artifact: title=%q kind=%q", a2.Title, a2.Kind)
	}
	if _, _, err := db.PutPlan(task.ID, "bomclaw", nil, "plan.md"); err == nil {
		t.Fatal("an empty plan should be refused")
	}
	var notes []string
	evs, _ := db.TaskEvents(task.ID)
	for _, e := range evs {
		if strings.HasPrefix(e.Note, "plan updated") {
			notes = append(notes, e.Note)
		}
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "v1") || !strings.Contains(notes[1], "v2") ||
		!strings.Contains(notes[1], a2.ID) {
		t.Fatalf("plan events: %q", notes)
	}
	// An artifact titled "plan" put the ordinary way counts as a plan too.
	other, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "y", Level: "task", Backlog: true, Acceptance: "1. ok"})
	if _, err := db.PutArtifact(NewArtifact{TaskID: other.ID, Title: "Plan", Content: []byte("p"), CreatedBy: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartTask(other.ID, "bomclaw"); err != nil {
		t.Fatalf("plan put with artifact put: %v", err)
	}
}

// --level adds the title prefix, a prefix alone sets the level, and the two
// cannot disagree.
func TestLevelPrefix(t *testing.T) {
	db := testDB(t)
	cases := []struct {
		level, title, wantLevel, wantTitle string
	}{
		{"story", "x", LevelStory, "[Story] x"},
		{"Story", "[story] x", LevelStory, "[story] x"},
		{" TASK ", "x", LevelTask, "[Task] x"},
		{"", "[Epic] board", LevelEpic, "[Epic] board"},
		{"", "  [task] y", LevelTask, "  [task] y"},
		{"", "[Fix] y", "", "[Fix] y"},
		{"", "y", "", "y"},
	}
	for _, c := range cases {
		task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: c.title, Level: c.level})
		if err != nil {
			t.Fatalf("level=%q title=%q: %v", c.level, c.title, err)
		}
		if task.Level != c.wantLevel || task.Title != c.wantTitle {
			t.Errorf("level=%q title=%q → level=%q title=%q, want %q %q",
				c.level, c.title, task.Level, task.Title, c.wantLevel, c.wantTitle)
		}
	}
	if _, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "[Epic] x", Level: "task"}); err == nil {
		t.Error("a title prefix that disagrees with --level should be refused")
	}
	if _, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "x", Level: "bug"}); err == nil ||
		!strings.Contains(err.Error(), "epic, story or task") {
		t.Errorf("an unknown level: %v", err)
	}
}

// Backlog work can be stopped like any other open work, alone or with its
// parent.
func TestCancelReachesBacklog(t *testing.T) {
	db := testDB(t)
	lone, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "x", Backlog: true})
	if err := db.CancelTask(lone.ID, "human"); err != nil {
		t.Fatalf("cancel a backlog task: %v", err)
	}
	parent, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "p", Level: "story", Backlog: true})
	kid, _ := db.CreateSubTask(parent.ID, "bomclaw", NewTask{Title: "k", Backlog: true,
		Body: strings.Repeat("enough of a brief to stand alone. ", 3), Acceptance: "1. done"})
	children, err := db.CloseTask(parent.ID, "bomclaw", "plan changed")
	if err != nil || len(children) != 1 || children[0] != kid.ID {
		t.Fatalf("close a backlog parent: %v %v", children, err)
	}
	if got, _ := db.GetTask(kid.ID); got.State != TaskCanceled {
		t.Fatalf("backlog child after its parent closed: %s", got.State)
	}
}

// A parent waiting on its children keeps waiting while one is still in the
// backlog: unstarted work is open work.
func TestBacklogChildKeepsParentWaiting(t *testing.T) {
	db := testDB(t)
	parent, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "p"})
	held, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSubTask(parent.ID, "bomclaw", NewTask{Title: "k", Backlog: true,
		Body: strings.Repeat("enough of a brief to stand alone. ", 3), Acceptance: "1. done"}); err != nil {
		t.Fatal(err)
	}
	if err := db.BlockTask(parent.ID, "bomclaw", held.Attempts, BlockedOnChildren, "waiting"); err != nil {
		t.Fatal(err)
	}
	woken, _, err := db.WakeParents(time.Now())
	if err != nil || len(woken) != 0 {
		t.Fatalf("woke a parent whose child is still in the backlog: %v %v", woken, err)
	}
	st, err := db.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if st.TaskCounts[TaskBacklog] != 1 || st.OpenTasks != 2 {
		t.Fatalf("stats: counts=%v open=%d, want backlog counted as open", st.TaskCounts, st.OpenTasks)
	}
}

// An artifact called "plan" with nothing in it is not a plan (review M4); a
// link to one is.
func TestEmptyPlanArtifactDoesNotCount(t *testing.T) {
	db := testDB(t)
	task, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "x", Level: "task", Backlog: true, Acceptance: "1. ok"})
	if _, err := db.PutArtifact(NewArtifact{TaskID: task.ID, Title: " Plan ", Content: []byte("  \n\t\n"), CreatedBy: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	var gate *StartGateError
	if _, err := db.StartTask(task.ID, "bomclaw"); !errors.As(err, &gate) {
		t.Fatalf("a whitespace-only plan passed the gate: %v", err)
	}
	if _, err := db.PutArtifact(NewArtifact{TaskID: task.ID, Kind: ArtifactLink, Title: "plan",
		URL: "https://bot.bomclaw.org/app/wiki/ch_x/plans/x", CreatedBy: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartTask(task.ID, "bomclaw"); err != nil {
		t.Fatalf("a link to the plan should count: %v", err)
	}
}

// Rows an older binary writes after the first backfill are still picked up,
// and a watermark left above every rowid (a VACUUM renumbers them) does not
// hide new rows (review M5).
func TestLevelBackfillCatchesLateRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coord.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(id, title string) {
		t.Helper()
		if _, err := db.conn.Exec(`INSERT INTO tasks (id, context_id, created_by, title, lease_until, created_at, updated_at)
			VALUES (?, 'ctx', 'old-binary', ?, ?, ?, ?)`, id, title, ts(time.Now()), ts(time.Now()), ts(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	insert("t_late", "[Story] late")
	if _, err := db.conn.Exec(`UPDATE meta SET value = '999999999' WHERE key = ?`, levelBackfillKey); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	insert("t_later", "[Epic] later")
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, want := range map[string]string{"t_late": LevelStory, "t_later": LevelEpic} {
		if got, _ := db.GetTask(id); got.Level != want {
			t.Errorf("%s: level %q, want %q", id, got.Level, want)
		}
	}
	var mark string
	_ = db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, levelBackfillKey).Scan(&mark)
	var max int64
	_ = db.conn.QueryRow(`SELECT max(rowid) FROM tasks`).Scan(&max)
	if mark != fmt.Sprint(max) {
		t.Errorf("watermark %s, want the last rowid %d", mark, max)
	}
}

// A hosted agent that is deleted hands back its backlog tickets too, not
// only its queued ones (review M7).
func TestDeletingHostedAgentFreesItsBacklogTickets(t *testing.T) {
	db := testDB(t)
	ws, owner := hostedWS(t, db, "delta")
	_ = db.SetWorkspacePlan(ws.ID, PlanTeam, time.Now().Add(720*time.Hour), "", "test")
	dev, err := db.CreateHostedAgent(ws.ID, HostedAgentInput{Name: "Dev", SystemPrompt: "p"}, owner, false)
	if err != nil {
		t.Fatal(err)
	}
	gen, _ := db.generalOf(ws.ID)
	ticket, err := db.CreateTask(NewTask{CreatedBy: owner, AssignedTo: dev.ID, ChannelID: gen, Title: "x", Backlog: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteHostedAgent(ws.ID, dev.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetTask(ticket.ID); got.AssignedTo != "" {
		t.Fatalf("backlog ticket still assigned to the deleted agent %q", got.AssignedTo)
	}
}

// A parent that waits on children which are all still in the backlog would
// wait forever; BacklogChildren is how `task block` sees it coming (M1).
func TestBacklogChildren(t *testing.T) {
	db := testDB(t)
	parent, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "p", Level: "story", Backlog: true})
	brief := strings.Repeat("enough of a brief to stand alone. ", 3)
	a, _ := db.CreateSubTask(parent.ID, "bomclaw", NewTask{Title: "a", Backlog: true, Body: brief, Acceptance: "1"})
	b, _ := db.CreateSubTask(parent.ID, "bomclaw", NewTask{Title: "b", Backlog: true, Body: brief, Acceptance: "1"})
	done, _ := db.CreateSubTask(parent.ID, "bomclaw", NewTask{Title: "c", Body: brief, Acceptance: "1"})
	_ = db.CancelTask(done.ID, "bomclaw")
	ids, open, err := db.BacklogChildren(parent.ID)
	if err != nil || open != 2 || len(ids) != 2 || ids[0] != a.ID || ids[1] != b.ID {
		t.Fatalf("backlog children: %v open=%d %v", ids, open, err)
	}
	if _, err := db.StartTask(a.ID, "bomclaw"); err != nil {
		t.Fatal(err)
	}
	if ids, open, _ := db.BacklogChildren(parent.ID); open != 2 || len(ids) != 1 || ids[0] != b.ID {
		t.Fatalf("after starting one: %v open=%d", ids, open)
	}
}
