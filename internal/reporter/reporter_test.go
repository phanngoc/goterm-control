package reporter

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

func openDB(t *testing.T) *coord.DB {
	t.Helper()
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// delegate creates work "a2" handed to "a1", then finishes it as a1.
func delegate(t *testing.T, db *coord.DB, title, state, result string) *coord.Task {
	t.Helper()
	task, err := db.CreateTask(coord.NewTask{CreatedBy: "a2", AssignedTo: "a1", Title: title})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	c, err := db.ClaimTask("a1")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := db.FinishTask(c.ID, "a1", state, result, c.Attempts); err != nil {
		t.Fatalf("finish: %v", err)
	}
	return task
}

// collector stands in for Bot.Notify.
type collector struct {
	mu    sync.Mutex
	lines []string
	// err, when set, makes every delivery fail — the outage case.
	err error
}

func (c *collector) add(s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.lines = append(c.lines, s)
	return nil
}

func (c *collector) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

func TestTickDeliversAFinishedHandOff(t *testing.T) {
	db := openDB(t)
	delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs found")

	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()

	lines := got.all()
	if len(lines) != 1 {
		t.Fatalf("want one delivery, got %d: %v", len(lines), lines)
	}
	for _, want := range []string{"crawl listings", "62 jobs found", "a1", "Xong"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("delivery missing %q:\n%s", want, lines[0])
		}
	}
}

// The marker is what stops a result being announced on every tick forever.
func TestASecondTickSaysNothingNew(t *testing.T) {
	db := openDB(t)
	delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs")

	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()
	r.Tick()
	r.Tick()

	if n := len(got.all()); n != 1 {
		t.Errorf("reported %d times; the marker should make it exactly once", n)
	}
}

// Two gateways open the same file and run the same query in the same tick. The
// compare-and-set is the only thing standing between that and the user being
// told twice — so it is worth testing with real concurrency rather than by
// inspection.
func TestTwoGatewaysDeliverOnce(t *testing.T) {
	db := openDB(t)
	const n = 12
	for i := range n {
		delegate(t, db, "job "+string(rune('a'+i)), coord.TaskCompleted, "ok")
	}

	var got collector
	a := New(db, Config{AgentID: "a2"})
	a.SetNotify(got.add)
	b := New(db, Config{AgentID: "a2"})
	b.SetNotify(got.add)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.Tick() }()
	go func() { defer wg.Done(); b.Tick() }()
	wg.Wait()

	if len(got.all()) != n {
		t.Errorf("delivered %d lines for %d tasks — a duplicate or a dropped report", len(got.all()), n)
	}
}

// A gateway with no Telegram must not consume the report: nothing was
// delivered, so the marker has to stay unset for a gateway that can deliver.
func TestWithoutADeliveryPathTheReportIsNotConsumed(t *testing.T) {
	db := openDB(t)
	task := delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs")

	silent := New(db, Config{AgentID: "a2"}) // no SetNotify
	silent.Tick()

	var got collector
	loud := New(db, Config{AgentID: "a2"})
	loud.SetNotify(got.add)
	loud.Tick()

	if len(got.all()) != 1 {
		t.Fatalf("a gateway that cannot deliver must leave the report for one that can; got %v", got.all())
	}
	after, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReportedAt == "" {
		t.Error("the delivering gateway should have marked it")
	}
}

func TestStartDeliversAndStopsWithTheContext(t *testing.T) {
	db := openDB(t)
	delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs")

	var got collector
	r := New(db, Config{AgentID: "a2", Tick: time.Hour}) // only the immediate tick fires
	r.SetNotify(got.add)

	ctx, cancel := context.WithCancel(context.Background())
	r.Start(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for len(got.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	r.Wait()

	if len(got.all()) != 1 {
		t.Errorf("the first tick should be immediate, so a result waiting at startup is not held for a full interval; got %v", got.all())
	}
}

// A nil Reporter is what a gateway without a coordination database has. Every
// exported method has to tolerate it, because main.go calls them unconditionally.
func TestNilReporterIsInert(t *testing.T) {
	var r *Reporter
	r.SetNotify(func(string) error { t.Error("nil reporter must not deliver"); return nil })
	r.Poke()
	r.Start(context.Background())
	r.Wait()
	r.Tick()
}

func TestFormatSaysWhatHappenedFirst(t *testing.T) {
	cases := []struct {
		name  string
		task  coord.Task
		want  []string
		avoid string
	}{
		{
			name: "completed",
			task: coord.Task{State: coord.TaskCompleted, Title: "crawl listings", Result: "62 jobs", ClaimedBy: "a1"},
			want: []string{"✅ Xong · a1", "crawl listings", "62 jobs"},
		},
		{
			name: "failed carries the reason the system gave up",
			task: coord.Task{State: coord.TaskFailed, Title: "broken", ClaimedBy: "a1", FailReason: coord.FailExhausted},
			want: []string{"⛔ Thất bại", coord.FailExhausted},
		},
		{
			name: "finished with nothing to say",
			task: coord.Task{State: coord.TaskCompleted, Title: "quiet job", ClaimedBy: "a1"},
			want: []string{"không ghi kết quả"},
		},
		{
			name:  "a verify reads as a verdict on the goal, with a short id",
			task:  coord.Task{ID: "t_46c52741-8f90-4e38", State: coord.TaskCompleted, Title: "Verify: Phim El Niño", ClaimedBy: "a3", Result: "Đạt: ổn"},
			want:  []string{"✅ Kiểm tra: đạt · a3 · `t_46c52741`", "\nPhim El Niño\n"},
			avoid: "8f90",
		},
		// Nobody ever claimed it, so there is no agent to name — and "· " with
		// an empty name reads like a bug.
		{
			name:  "never claimed",
			task:  coord.Task{State: coord.TaskRejected, Title: "nobody took it"},
			want:  []string{"⚠️ Bị từ chối"},
			avoid: "· ",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Format(&c.task)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			if c.avoid != "" && strings.Contains(got, c.avoid) {
				t.Errorf("should not contain %q:\n%s", c.avoid, got)
			}
		})
	}
}

// Telegram rejects a message over 4096 characters outright, so a long result
// has to arrive trimmed rather than not at all.
func TestFormatTrimsALongResult(t *testing.T) {
	long := strings.Repeat("x", maxResultChars*2)
	got := Format(&coord.Task{State: coord.TaskCompleted, Title: "big", Result: long, ClaimedBy: "a1"})

	if len([]rune(got)) > maxResultChars+200 {
		t.Errorf("delivery is %d runes; too close to Telegram's limit", len([]rune(got)))
	}
	if !strings.Contains(got, "…") {
		t.Error("a trimmed result should say so")
	}
}

// TestResultGoesBackToTheThread: someone asked in a room and is waiting in that
// room. Making them watch a board for the answer is how a team stops using the
// room.
func TestResultGoesBackToTheThread(t *testing.T) {
	db := openDB(t)
	for _, id := range []string{"a1", "a2"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id, WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	root, _, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@a1 crawl hộ cái listings",
	})
	if err != nil {
		t.Fatal(err)
	}
	task := delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs found")
	if err := db.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatal(err)
	}

	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()

	thread, err := db.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(thread) != 2 {
		t.Fatalf("want the question and one report in the thread, got %d", len(thread))
	}
	report := thread[1]
	if report.AuthorID != "a1" {
		t.Errorf("the report should come from the agent that ran it, got %q", report.AuthorID)
	}
	for _, want := range []string{"crawl listings", "62 jobs found"} {
		if !strings.Contains(report.Body, want) {
			t.Errorf("thread report missing %q:\n%s", want, report.Body)
		}
	}
	// The owner still gets it on Telegram: the thread is an addition, not a
	// redirection.
	if len(got.all()) != 1 {
		t.Errorf("want one Telegram delivery too, got %v", got.all())
	}
}

// TestNoThreadNoPost: work queued from the CLI or a schedule has no
// conversation, and must not invent one.
func TestNoThreadNoPost(t *testing.T) {
	db := openDB(t)
	delegate(t, db, "nightly sweep", coord.TaskCompleted, "ok")

	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()

	line, err := db.ChannelMessages(coord.GeneralChannelID, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(line) != 0 {
		t.Fatalf("a task with no conversation posted into one: %+v", line)
	}
}

// TestTheReportNamesWhatItProduced: a result that says "the report is done"
// and stops leaves the reader to go and find it. The ids are what make it
// findable from the thread, from Telegram, and by the next agent asked to look.
func TestTheReportNamesWhatItProduced(t *testing.T) {
	db := openDB(t)
	for _, id := range []string{"a1", "a2"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id, WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
			t.Fatal(err)
		}
	}
	root, _, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@a1 làm hộ cái báo cáo",
	})
	if err != nil {
		t.Fatal(err)
	}
	task := delegate(t, db, "làm báo cáo", coord.TaskCompleted, "xong")
	if err := db.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatal(err)
	}
	art, err := db.PutArtifact(coord.NewArtifact{
		TaskID: task.ID, Kind: coord.ArtifactDocument, Title: "index.html",
		Content: []byte("<html>ok</html>"),
	})
	if err != nil {
		t.Fatal(err)
	}

	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()

	thread, err := db.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	report := thread[len(thread)-1].Body
	if !strings.Contains(report, art.ID) {
		t.Errorf("the report does not name the artifact id:\n%s", report)
	}
	if !strings.Contains(report, "index.html") {
		t.Errorf("the report does not name the file:\n%s", report)
	}
}

// Claiming a delivery before sending it is what stops three gateways reporting
// the same result three times. The cost of that order is that a failed send
// leaves the task marked delivered and never delivered — the marker makes the
// silence permanent. So a failure has to give the claim back.
func TestAFailedDeliveryIsReleasedForTheNextTick(t *testing.T) {
	db := openDB(t)
	task := delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs")

	got := &collector{err: errFakeOutage}
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()

	if lines := got.all(); len(lines) != 0 {
		t.Fatalf("a failing delivery reported success: %q", lines)
	}
	after, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReportedAt != "" {
		t.Fatal("a report that never left was marked delivered — the owner will never see it,\n" +
			"and nothing will ever look at it again")
	}

	// And it goes out once Telegram is back.
	got.err = nil
	r.Tick()
	if lines := got.all(); len(lines) != 1 {
		t.Fatalf("the released report never went: %q", lines)
	}
}

// The release must never clear a claim somebody else has since made, or two
// gateways would deliver the same result.
func TestReleasingDoesNotTakeAPeersClaim(t *testing.T) {
	db := openDB(t)
	task := delegate(t, db, "crawl listings", coord.TaskCompleted, "62 jobs")

	mine := time.Now().Add(-time.Minute)
	if won, err := db.MarkReported(task.ID, mine); err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	if err := db.UnmarkReported(task.ID, mine); err != nil {
		t.Fatal(err)
	}
	theirs := time.Now()
	if won, err := db.MarkReported(task.ID, theirs); err != nil || !won {
		t.Fatalf("peer claim: %v %v", won, err)
	}
	// Releasing with the OLD timestamp must do nothing.
	if err := db.UnmarkReported(task.ID, mine); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReportedAt == "" {
		t.Fatal("a stale release cleared a peer's claim; both gateways would now report it")
	}
}

type fakeOutage struct{}

func (fakeOutage) Error() string { return "telegram: bad gateway" }

var errFakeOutage = fakeOutage{}

// A cancel is a person stopping the work. Telling them so costs their
// attention and gives them nothing — but the report must still be marked, or
// the next tick would consider it again forever.
func TestACancelIsNotAnnouncedToWhoeverCanceledIt(t *testing.T) {
	db := openDB(t)
	task, err := db.CreateTask(coord.NewTask{CreatedBy: "a2", AssignedTo: "a1", Title: "crawl listings"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTask("a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CancelTaskTree(task.ID, "a2"); err != nil {
		t.Fatal(err)
	}

	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.Tick()
	if lines := got.all(); len(lines) != 0 {
		t.Fatalf("a cancel was announced: %v", lines)
	}
	pending, err := db.PendingReports("a2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("the cancel is still owed a report: %v", pending)
	}
}

// The return leg. An agent that handed a part of the job to a peer and asked
// to be called back is named in the thread when the peer's task finishes — so
// it picks the result up and carries on, instead of the result landing in a
// thread where an agent's line wakes nobody. Without the ask, that stays true.
func TestAHandOffCanAskToBeCalledBack(t *testing.T) {
	for _, asked := range []bool{false, true} {
		db := openDB(t)
		for _, id := range []string{"a1", "a2"} {
			if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id, WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
				t.Fatalf("register %s: %v", id, err)
			}
		}
		root, _, err := db.PostMessage(coord.NewChannelMessage{
			ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
			Body: "@a2 dựng trang landing, nhờ a1 phần API",
		})
		if err != nil {
			t.Fatal(err)
		}
		// a2 answered that line, then handed the API to a1.
		if _, err := db.MarkMentionsRead(coord.MemberAgent, "a2", []string{root.ID}); err != nil {
			t.Fatal(err)
		}
		task := delegate(t, db, "API cho landing", coord.TaskCompleted, "3 endpoint, test xanh")
		if err := db.BindThreadToTask(root.ID, task.ID); err != nil {
			t.Fatal(err)
		}
		if asked {
			if err := db.SetTaskReturn(task.ID, "a2"); err != nil {
				t.Fatal(err)
			}
		}

		var rung []string
		var got collector
		r := New(db, Config{AgentID: "a2"})
		r.SetNotify(got.add)
		r.SetWake(func(agents []string) { rung = append(rung, agents...) })
		r.Tick()

		waiting, err := db.UnreadMentions(coord.MemberAgent, "a2", 10)
		if err != nil {
			t.Fatal(err)
		}
		if !asked {
			if len(waiting) != 0 || len(rung) != 0 {
				t.Fatalf("nobody asked to be called back, yet a2 was named (%d) and rung (%v)", len(waiting), rung)
			}
			continue
		}
		if len(waiting) != 1 || waiting[0].AuthorID != "a1" || !strings.Contains(waiting[0].Body, "3 endpoint, test xanh") {
			t.Fatalf("a2 asked to be called back and has %+v waiting, want a1's result", waiting)
		}
		if coord.ThreadKey(waiting[0]) != root.ID {
			t.Errorf("the result came back outside the thread it was asked in")
		}
		if len(rung) != 1 || rung[0] != "a2" {
			t.Errorf("rung %v, want a2", rung)
		}
	}
}

// An agent that does its own task is not called back to itself.
func TestTheReturnLegDoesNotWakeTheAgentThatDidTheWork(t *testing.T) {
	db := openDB(t)
	for _, id := range []string{"a1", "a2"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id, WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
			t.Fatal(err)
		}
	}
	root, _, _ := db.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "việc này",
	})
	task := delegate(t, db, "tự làm", coord.TaskCompleted, "xong")
	if err := db.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.SetTaskReturn(task.ID, "a1"); err != nil { // a1 is who ran it
		t.Fatal(err)
	}
	var got collector
	r := New(db, Config{AgentID: "a2"})
	r.SetNotify(got.add)
	r.SetWake(func(agents []string) { t.Errorf("rang %v", agents) })
	r.Tick()
	if waiting, _ := db.UnreadMentions(coord.MemberAgent, "a1", 10); len(waiting) != 0 {
		t.Fatalf("the doer was summoned by its own report: %+v", waiting)
	}
}
