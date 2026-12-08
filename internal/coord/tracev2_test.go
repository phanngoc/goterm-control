package coord

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func rootRun(t *testing.T, db *DB, agent, name, runType string, start time.Time) string {
	t.Helper()
	id := uuid.NewString()
	if err := db.InsertRun(&Run{ID: id, TraceID: id, DottedOrder: DottedOrderSegment(start, id),
		AgentID: agent, Name: name, RunType: runType, StartedAt: start}); err != nil {
		t.Fatal(err)
	}
	return id
}

func childRun(t *testing.T, db *DB, traceID, parentID, parentOrder, name, runType string, start time.Time, inputs string) (string, string) {
	t.Helper()
	id := uuid.NewString()
	order := parentOrder + "." + DottedOrderSegment(start, id)
	if err := db.InsertRun(&Run{ID: id, TraceID: traceID, ParentRunID: parentID, DottedOrder: order,
		AgentID: "a1", Name: name, RunType: runType, StartedAt: start, Inputs: inputs}); err != nil {
		t.Fatal(err)
	}
	return id, order
}

// A tool that printed a megabyte used to sit inline in runs, so every list
// and tree read dragged it through. Payloads live in run_io, capped; the
// tree carries a preview and the full length.
func TestPayloadsLiveOutsideTheTree(t *testing.T) {
	db := testDB(t)
	start := time.Now()
	root := rootRun(t, db, "a1", "turn", RunTypeChain, start)
	order := DottedOrderSegment(start, root)
	big := strings.Repeat("x", IOCap+1000)
	tool, _ := childRun(t, db, root, root, order, "Bash", RunTypeTool, start.Add(time.Millisecond), big)
	if err := db.EndRun(tool, start.Add(2*time.Millisecond), "short out", "", 0, 0); err != nil {
		t.Fatal(err)
	}

	tree, err := db.GetTraceTree(root)
	if err != nil {
		t.Fatal(err)
	}
	var got Run
	for _, r := range tree {
		if r.ID == tool {
			got = r
		}
	}
	if got.Inputs != "" {
		t.Error("the tree carries the payload; it should carry only a preview")
	}
	if len(got.InputPreview) != PreviewChars || got.InputLen != len(big) {
		t.Errorf("preview %d chars, len %d; want %d and %d", len(got.InputPreview), got.InputLen, PreviewChars, len(big))
	}

	io, err := db.GetRunIO([]string{tool})
	if err != nil {
		t.Fatal(err)
	}
	if len(io[tool].Inputs) != IOCap || !io[tool].Truncated {
		t.Errorf("stored %d bytes truncated=%v, want the cap and the flag", len(io[tool].Inputs), io[tool].Truncated)
	}
	if io[tool].Outputs != "short out" {
		t.Errorf("outputs = %q", io[tool].Outputs)
	}
}

// Billing reads llm and memory runs. A generation is a breakdown of its llm
// run's numbers; counting both would double every trace's tokens and cost.
func TestRollupDoesNotCountGenerationsTwice(t *testing.T) {
	db := testDB(t)
	start := time.Now()
	root := rootRun(t, db, "a1", "turn", RunTypeChain, start)
	order := DottedOrderSegment(start, root)
	llm, llmOrder := childRun(t, db, root, root, order, "claude", RunTypeLLM, start, "")
	gen, _ := childRun(t, db, root, llm, llmOrder, "opus #1", RunTypeGeneration, start, "")
	if err := SetRunDetailEx(db.conn, gen, RunDetail{HasTokens: true, In: 900, Out: 100, CacheRead: 5000, CostUSD: 0.5,
		FirstTokenAt: start.Add(400 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	EndRunEx(db.conn, RunEnd{ID: gen, End: start.Add(time.Second), KeepTokens: true, Level: LevelWarning})
	db.EndRun(llm, start.Add(time.Second), "", "", 900, 100)
	db.SetRunUsage(llm, Usage{CostUSD: 0.5, CacheRead: 5000})
	if err := EndRunEx(db.conn, RunEnd{ID: root, End: start.Add(2 * time.Second), Root: true}); err != nil {
		t.Fatal(err)
	}

	list, err := db.ListTraces(TraceFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %d", err, len(list))
	}
	tr := list[0]
	if tr.Tokens != 6000 || tr.CostUSD != 0.5 {
		t.Errorf("tokens %d cost %.2f, want 6000 (cache reads included) and 0.50: the llm run's, once", tr.Tokens, tr.CostUSD)
	}
	if tr.Spans != 3 || tr.WorstLevel != LevelWarning {
		t.Errorf("spans %d worst %s, want 3 and WARNING", tr.Spans, tr.WorstLevel)
	}
	if tr.TTFTMS < 390 || tr.TTFTMS > 410 {
		t.Errorf("ttft = %dms, want ~400", tr.TTFTMS)
	}
}

// Schedules fire every few minutes; listed by default they buried the turns.
func TestSchedulesAreHiddenUnlessAskedFor(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	turn := rootRun(t, db, "a1", "turn", RunTypeChain, now)
	cmd := rootRun(t, db, "a1", "schedule", RunTypeCommand, now.Add(time.Second))

	def, _ := db.ListTraces(TraceFilter{})
	if len(def) != 1 || def[0].TraceID != turn {
		t.Errorf("default list = %d rows, want only the turn", len(def))
	}
	sch, _ := db.ListTraces(TraceFilter{Kind: TraceKindSchedule})
	if len(sch) != 1 || sch[0].TraceID != cmd {
		t.Errorf("schedule list = %d rows, want only the command", len(sch))
	}
}

// A page ends with a cursor that resumes exactly after it, newest first.
func TestCursorPagesWithoutGapsOrRepeats(t *testing.T) {
	db := testDB(t)
	base := time.Now()
	var want []string
	for i := 0; i < 5; i++ {
		want = append([]string{rootRun(t, db, "a1", "turn", RunTypeChain, base.Add(time.Duration(i)*time.Second))}, want...)
	}
	var got []string
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		before, off := ParseCursor(cursor)
		page, err := db.ListTraces(TraceFilter{Limit: 2, Before: before, Offset: off})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range page {
			got = append(got, p.TraceID)
		}
		cursor = NextCursor("", page, off, 2)
		if cursor == "" {
			break
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("paged %d traces, want all %d newest first, once each", len(got), len(want))
	}
}

// What a gateway left running when it died is closed at the next start, for
// that agent only: another agent's pending run may be live.
func TestLostRunsAreClosedForTheirAgentOnly(t *testing.T) {
	db := testDB(t)
	start := time.Now().Add(-time.Minute)
	mine := rootRun(t, db, "a1", "turn", RunTypeChain, start)
	theirs := rootRun(t, db, "a2", "turn", RunTypeChain, start)

	n, err := db.MarkLostRuns("a1", time.Now())
	if err != nil || n != 1 {
		t.Fatalf("marked %d (%v), want 1", n, err)
	}
	a, _ := db.TraceRoot(mine)
	b, _ := db.TraceRoot(theirs)
	if a.Status != StatusError || a.WorstLevel == LevelDefault {
		t.Errorf("lost run: status %s level %s", a.Status, a.WorstLevel)
	}
	if b.Status != StatusPending {
		t.Errorf("another agent's run was closed: %s", b.Status)
	}
}

// Old traces go; a bookmarked one stays whatever its age, and the payloads of
// what went go with it.
func TestBookmarkedTracesSurviveThePurge(t *testing.T) {
	db := testDB(t)
	old := time.Now().Add(-100 * 24 * time.Hour)
	keep := rootRun(t, db, "a1", "turn", RunTypeChain, old)
	drop := rootRun(t, db, "a1", "turn", RunTypeChain, old.Add(time.Second))
	dropTool, _ := childRun(t, db, drop, drop, DottedOrderSegment(old.Add(time.Second), drop),
		"Bash", RunTypeTool, old.Add(2*time.Second), "ls")
	if err := db.SetTraceBookmark(keep, true, "the bug"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetTraceBookmark(dropTool, true, ""); err == nil {
		t.Error("a span that is not a root was bookmarked")
	}

	if _, err := db.PurgeRunsBefore(time.Now().Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	left, _ := db.ListTraces(TraceFilter{})
	if len(left) != 1 || left[0].TraceID != keep || left[0].Note != "the bug" {
		t.Fatalf("left %+v, want only the bookmarked trace with its note", left)
	}
	if io, _ := db.GetRunIO([]string{dropTool}); io[dropTool].Inputs != "" {
		t.Error("the purged run's payload is still stored")
	}
	if bm, _ := db.ListTraces(TraceFilter{Bookmarked: true}); len(bm) != 1 {
		t.Errorf("bookmarked filter = %d rows", len(bm))
	}
}

// A task created during a turn leads to that task's own trace.
func TestATaskLinksBackToTheTraceThatCreatedIt(t *testing.T) {
	db := testDB(t)
	origin := rootRun(t, db, "a1", "turn", RunTypeChain, time.Now())
	task, err := db.CreateTask(NewTask{CreatedBy: "a1", Title: "follow up", OriginTrace: origin})
	if err != nil {
		t.Fatal(err)
	}
	runTrace := rootRun(t, db, "a2", "task", RunTypeChain, time.Now())
	if _, err := db.StartRun(task.ID, "a2", 1, runTrace); err != nil {
		t.Fatal(err)
	}

	links, err := db.LinkedTraces(origin)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].TraceID != runTrace || links[0].Title != "follow up" {
		t.Fatalf("links = %+v, want the task's run", links)
	}
	if none, _ := db.LinkedTraces(runTrace); len(none) != 0 {
		t.Errorf("the task's own trace links to %d traces", len(none))
	}
}

// The insights a trace page shows come from rules over its spans.
func TestInsightsFindTheUsualProblems(t *testing.T) {
	db := testDB(t)
	start := time.Now().Add(-time.Minute)
	root := rootRun(t, db, "a1", "turn", RunTypeChain, start)
	order := DottedOrderSegment(start, root)
	llm, llmOrder := childRun(t, db, root, root, order, "claude", RunTypeLLM, start, "")
	// The same failing command three times, one of them slow.
	for i := 0; i < 3; i++ {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		id, _ := childRun(t, db, root, llm, llmOrder, "Bash", RunTypeTool, at, `{"command":"make"}`)
		d := time.Second
		if i == 0 {
			d = 8 * time.Second
		}
		db.EndRun(id, at.Add(d), "boom", "exit 2", 0, 0)
	}
	db.EndRun(llm, start.Add(30*time.Second), "", "", 100, 10)
	EndRunEx(db.conn, RunEnd{ID: root, End: start.Add(30 * time.Second), Root: true})

	res, err := db.TraceInsights(root)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range res.Findings {
		found[f.Rule] = true
	}
	for _, rule := range []string{"tool_errors", "repeated_tool"} {
		if !found[rule] {
			t.Errorf("rule %s did not fire; findings: %+v", rule, res.Findings)
		}
	}
}
