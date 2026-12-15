package gateway

import (
	"errors"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

func TestResendAndEditAnswerTheSameLineAgain(t *testing.T) {
	f := newWSFixture(t)
	db := f.deps.Coord
	m, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: coord.GeneralChannelID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw check the build"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.MarkMentionsRead(coord.MemberAgent, "bomclaw", []string{m.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(nil, "channels.resend", map[string]any{"id": m.ID}); err != nil {
		t.Fatal(err)
	}
	if un, _ := db.UnreadMentions(coord.MemberAgent, "bomclaw", 10); len(un) != 1 || un[0].ID != m.ID {
		t.Fatalf("resend did not put the line back in front of the agent: %v", un)
	}
	_, _ = db.MarkMentionsRead(coord.MemberAgent, "bomclaw", []string{m.ID})
	if _, err := f.as(nil, "channels.edit", map[string]any{"id": m.ID, "body": "@bomclaw check the deploy", "resend": true}); err != nil {
		t.Fatal(err)
	}
	un, _ := db.UnreadMentions(coord.MemberAgent, "bomclaw", 10)
	if len(un) != 1 || un[0].Body != "@bomclaw check the deploy" {
		t.Fatalf("the agent would not answer the edited words: %+v", un)
	}

	// Somebody else's line is not yours to change or re-ask.
	mine, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: f.acmeGe,
		AuthorKind: coord.MemberUser, AuthorID: f.binh.AccountID, Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"channels.edit", "channels.resend"} {
		if _, err := f.as(f.an, method, map[string]any{"id": mine.ID, "body": "changed"}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s of another person's line: %v, want forbidden", method, err)
		}
	}
	if _, err := f.as(f.binh, "channels.edit", map[string]any{"id": mine.ID, "body": "hello again"}); err != nil {
		t.Errorf("the author could not edit: %v", err)
	}
}

func TestStopReachesTheTurnBeforeAndAfterItIsATask(t *testing.T) {
	f := newWSFixture(t)
	db := f.deps.Coord
	m, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: coord.GeneralChannelID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw audit the game"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(nil, "threads.stop", map[string]any{"root_id": m.ID}); err == nil {
		t.Fatal("stopped a thread where nothing runs")
	}

	// A turn that has only started talking: it logs under the line.
	w := coord.NewTurnLogWriter(db, m.ID, "bomclaw")
	w.Status("start", "trả lời")
	w.Close()
	if _, err := f.as(nil, "threads.stop", map[string]any{"root_id": m.ID}); err != nil {
		t.Fatal(err)
	}
	if !db.TakeStop("", coord.TurnLogKey(m.ID)) {
		t.Fatal("the turn's watcher would not see the stop")
	}

	// Once it is a task, the stop goes under the task.
	task, err := db.OpenMentionTask(*m, "bomclaw", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(nil, "threads.stop", map[string]any{"root_id": m.ID}); err != nil {
		t.Fatal(err)
	}
	if !db.TakeStop(task.ID, coord.TurnLogKey(m.ID)) {
		t.Fatal("the task's stop was not recorded")
	}
	if got, _ := db.GetTask(task.ID); got.State != coord.TaskWorking {
		t.Fatalf("a room turn's task was canceled by hand (%s); its own watcher closes it", got.State)
	}
}
