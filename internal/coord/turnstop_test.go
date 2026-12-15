package coord

import "testing"

func TestStopIsTakenOnceAndInvisibleToFollowUps(t *testing.T) {
	db := testDB(t)
	key := TurnLogKey("msg_1")
	if db.TakeStop(key) {
		t.Fatal("a stop nobody asked for")
	}
	if err := db.AddStop(key, "owner"); err != nil {
		t.Fatal(err)
	}
	if db.WantsInterrupt(key) {
		t.Fatal("a stop read as an interrupt")
	}
	if !db.TakeStop("", "task_x", key) {
		t.Fatal("the stop was not seen")
	}
	if db.TakeStop(key) {
		t.Fatal("one press stopped two turns")
	}
}

func TestRearmMakesTheLineUnreadAgain(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	m, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw check the build",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.MarkMentionsRead(MemberAgent, "bomclaw", []string{m.ID}); err != nil {
		t.Fatal(err)
	}
	if un, _ := db.UnreadMentions(MemberAgent, "bomclaw", 10); len(un) != 0 {
		t.Fatalf("still unread: %v", un)
	}
	agents, err := db.RearmMentions(m.ID)
	if err != nil || len(agents) != 1 || agents[0] != "bomclaw" {
		t.Fatalf("rearm: %v %v", agents, err)
	}
	if un, _ := db.UnreadMentions(MemberAgent, "bomclaw", 10); len(un) != 1 || un[0].ID != m.ID {
		t.Fatalf("not answerable again: %v", un)
	}
}
