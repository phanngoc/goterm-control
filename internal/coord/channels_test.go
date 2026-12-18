package coord

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func registerTestAgents(t *testing.T, db *DB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := db.RegisterAgent(Agent{ID: id, DisplayName: id, WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
}

func TestDMChannelIDIsTheSameFromBothSides(t *testing.T) {
	if DMChannelID("bomclaw", "bomclaw3") != DMChannelID("bomclaw3", "bomclaw") {
		t.Fatal("a DM resolved to two different rooms depending on who spoke first")
	}
}

func TestOnlyMentionsWake(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2", "bomclaw3")

	// A plain channel line reaches everyone's eyes and nobody's doorbell.
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw",
		Body: "starting on the landing page",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Errorf("woke %v for an unaddressed line; only a mention may wake an agent", wake)
	}

	// Naming someone does.
	_, wake, err = db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw",
		Body: "@bomclaw3 can you take the copy? @bomclaw is already on markup",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw3" {
		t.Errorf("wake = %v, want [bomclaw3] — naming yourself is not a summons", wake)
	}
}

func TestUnknownMentionIsJustText(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")

	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw",
		Body: "mail ops@example.com about the `@type` tag",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Errorf("wake = %v, want none: prose is full of @ and none of it is a summons", wake)
	}
}

func TestMentionPullsAnAgentIntoTheRoom(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw3")

	ch, err := db.CreateChannel("", "landing", ChannelPublic, "", "bomclaw",
		[]Member{{Kind: MemberAgent, ID: "bomclaw"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: ch.ID, AuthorID: "bomclaw", Body: "@bomclaw3 need you here",
	}); err != nil {
		t.Fatal(err)
	}

	got, err := db.GetChannel(ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsMember(got.Members, MemberAgent, "bomclaw3") {
		t.Fatal("bomclaw3 was named but not added — the summons would go nowhere")
	}
}

func TestThreadsStayOneLevelDeep(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	root, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "the scanner is failing on empty stderr",
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw2", Body: "looking",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Replying to a reply belongs to the same thread, not a thread of its own.
	deep, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: reply.ID, AuthorID: "bomclaw", Body: "thanks",
	})
	if err != nil {
		t.Fatal(err)
	}
	if deep.ThreadRoot != root.ID {
		t.Errorf("thread root = %q, want %q", deep.ThreadRoot, root.ID)
	}

	thread, err := db.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(thread) != 3 {
		t.Fatalf("thread has %d messages, want 3", len(thread))
	}

	// The channel's main line shows the root once, with its reply count —
	// not the replies as separate lines.
	main, err := db.ChannelMessages(GeneralChannelID, 50, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(main) != 1 {
		t.Fatalf("main line has %d messages, want 1", len(main))
	}
	if main[0].Replies != 2 {
		t.Errorf("replies = %d, want 2", main[0].Replies)
	}
}

func TestUnreadAndMentionsAreDifferentQuestions(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	for _, body := range []string{"one", "two", "@bomclaw2 three"} {
		if _, _, err := db.PostMessage(NewChannelMessage{
			ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}

	chans, err := db.ListChannels(MemberAgent, "bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	var general *Channel
	for i := range chans {
		if chans[i].ID == GeneralChannelID {
			general = &chans[i]
		}
	}
	if general == nil {
		t.Fatal("bomclaw2 is not in #general")
	}
	if general.Unread != 3 {
		t.Errorf("unread = %d, want 3", general.Unread)
	}
	if general.Mentions != 1 {
		t.Errorf("mentions = %d, want 1 — only one line named it", general.Mentions)
	}

	// Catching up on the room does not answer the summons.
	if err := db.MarkChannelRead(GeneralChannelID, MemberAgent, "bomclaw2"); err != nil {
		t.Fatal(err)
	}
	pending, err := db.UnreadMentions(MemberAgent, "bomclaw2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Errorf("%d mentions still pending, want 1: reading the channel is not answering", len(pending))
	}
}

func TestOneAgentReadingDoesNotClearAnother(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2", "bomclaw3")

	m, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw",
		Body: "@bomclaw2 @bomclaw3 both of you, please",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.MarkMentionsRead(MemberAgent, "bomclaw2", []string{m.ID}); err != nil {
		t.Fatal(err)
	}

	still, err := db.UnreadMentions(MemberAgent, "bomclaw3", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(still) != 1 {
		t.Fatalf("bomclaw3 has %d pending, want 1 — bomclaw2 answered for itself only", len(still))
	}
}

func TestSendMessageStillWorksAndLandsInTheInbox(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	m, err := db.SendMessage("bomclaw", "bomclaw2", "t_123", "patch is ready")
	if err != nil {
		t.Fatal(err)
	}
	if m.ChannelID != DMChannelID("bomclaw", "bomclaw2") {
		t.Errorf("landed in %q, want the pair's DM", m.ChannelID)
	}
	if strings.Contains(m.Body, "@") {
		t.Errorf("body was rewritten to %q; addressing is not the author's prose", m.Body)
	}

	inbox, err := db.Inbox("bomclaw2", true, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 1 || inbox[0].FromAgent != "bomclaw" || inbox[0].TaskID != "t_123" {
		t.Fatalf("inbox = %+v, want one message from bomclaw about t_123", inbox)
	}
	if _, err := db.MarkRead("bomclaw2", []string{inbox[0].ID}); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.UnreadCount("bomclaw2"); n != 0 {
		t.Errorf("unread = %d after marking read, want 0", n)
	}
}

func TestAgentMessagesAreMigratedIntoChannels(t *testing.T) {
	db := testDB(t)

	// Simulate a database written by the previous version: rows in the old
	// table, and no record of a migration having run.
	if _, err := db.conn.Exec(`INSERT INTO agent_messages
		(id, from_agent, to_agent, task_id, body, read_at, created_at)
		VALUES ('m_old', 'bomclaw2', 'bomclaw', 't_9', 'identity check', '', '2026-09-01T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`DELETE FROM meta WHERE key = 'channels_migrated'`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateMessagesToChannels(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	inbox, err := db.Inbox("bomclaw", false, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 1 || inbox[0].ID != "m_old" {
		t.Fatalf("inbox = %+v, want the old message under its original id", inbox)
	}
	if inbox[0].ChannelID != DMChannelID("bomclaw", "bomclaw2") {
		t.Errorf("old message landed in %q", inbox[0].ChannelID)
	}
	// Running twice must not duplicate it.
	if err := db.migrateMessagesToChannels(); err != nil {
		t.Fatal(err)
	}
	if again, _ := db.Inbox("bomclaw", false, 10); len(again) != 1 {
		t.Errorf("after a second migration the inbox has %d messages, want 1", len(again))
	}
}

func TestAnAgentCanLeaveItselfANote(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")

	// Agents already did this with `msg --to <self>`, and the migrated
	// history contains such rows; it must keep working.
	m, err := db.SendMessage("bomclaw", "bomclaw", "t_7", "lease was lost, redo the review")
	if err != nil {
		t.Fatalf("self-message: %v", err)
	}
	inbox, err := db.Inbox("bomclaw", true, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 1 || inbox[0].ID != m.ID {
		t.Fatalf("inbox = %+v, want the note it left itself", inbox)
	}

	// Writing your own name in a sentence, though, is not a summons.
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "@bomclaw is on markup",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Errorf("wake = %v, want none — nobody rings their own doorbell", wake)
	}
}

// TestMainLineCarriesTheNewestReply: a count on its own reads like silence next
// to a question you asked an agent — which is how the first working reply was
// missed on the dashboard.
func TestMainLineCarriesTheNewestReply(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	root, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID,
		Body: "@bomclaw2 kênh đã thông chưa",
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}

	// No replies yet: no preview, and nothing pretending there is one.
	line, err := db.ChannelMessages(GeneralChannelID, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if line[0].Replies != 0 || line[0].LastReplyBy != "" || line[0].LastReplyText != "" {
		t.Fatalf("unanswered message carries a reply preview: %+v", line[0])
	}

	for _, body := range []string{"đang xem", "rồi nhé, thông rồi"} {
		if _, _, err := db.PostMessage(NewChannelMessage{
			ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw2", Body: body,
		}); err != nil {
			t.Fatalf("reply: %v", err)
		}
	}

	line, err = db.ChannelMessages(GeneralChannelID, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if line[0].Replies != 2 {
		t.Fatalf("replies: got %d, want 2", line[0].Replies)
	}
	// The NEWEST one — an answer two replies old is worse than none.
	if line[0].LastReplyBy != "bomclaw2" || line[0].LastReplyText != "rồi nhé, thông rồi" {
		t.Fatalf("preview should be the newest reply, got %q by %q", line[0].LastReplyText, line[0].LastReplyBy)
	}

	// Replies stay out of the main line: the room is roots, threads are threads.
	if len(line) != 1 {
		t.Fatalf("thread replies leaked into the main line: %d messages", len(line))
	}
}

// TestReplyPreviewIsCut keeps one long reply from pushing the room off screen.
func TestReplyPreviewIsCut(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	root, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw2 báo cáo đi",
	})
	if _, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw2",
		Body: strings.Repeat("báo cáo rất dài ", 100),
	}); err != nil {
		t.Fatal(err)
	}
	line, _ := db.ChannelMessages(GeneralChannelID, 10, time.Time{})
	if n := len([]rune(line[0].LastReplyText)); n > ReplyPreviewRunes {
		t.Fatalf("preview is %d runes, cap is %d", n, ReplyPreviewRunes)
	}
}

// TestHumanReplyWakesTheThread: answering inside a thread is talking to the
// agents already in it. Having to retype @bomclaw2 under its own reply is not
// a conversation.
func TestHumanReplyWakesTheThread(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2", "bomclaw3")

	root, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID,
		Body: "@bomclaw2 xem hộ log",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw2", Body: "xong rồi",
	}); err != nil {
		t.Fatal(err)
	}

	// A follow-up with no @ at all.
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "thế còn dòng cuối?",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw2" {
		t.Fatalf("a person's follow-up should wake the agent in the thread, got %v", wake)
	}
	// And it must be readable as a summons, or the watcher never sees it.
	unread, err := db.UnreadMentions(MemberAgent, "bomclaw2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(unread) != 2 {
		t.Fatalf("bomclaw2 should have the original mention and the follow-up, got %d", len(unread))
	}

	// An agent that never spoke in the thread stays out of it.
	if u, _ := db.UnreadMentions(MemberAgent, "bomclaw3", 10); len(u) != 0 {
		t.Fatalf("bomclaw3 was pulled into a thread it is not in: %v", u)
	}
}

// A notice signed by a system voice ("plugins", "bop") is not an agent in
// the thread: a person answering under it wakes nobody, and the name is not
// pulled into the room with a mention no one will read.
func TestReplyUnderASystemNoticeWakesNobody(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	root, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberAgent, AuthorID: "plugins",
		Body: "game-studio đổi code, cần trust lại", Mirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "đã trust lại",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Fatalf("a reply under a notice woke %v", wake)
	}
	var n int
	db.conn.QueryRow(`SELECT COUNT(*) FROM channel_members WHERE member_id = 'plugins'`).Scan(&n)
	if n != 0 {
		t.Fatal("the notice's signature became a member of the room")
	}
	if u, _ := db.UnreadMentions(MemberAgent, "plugins", 10); len(u) != 0 {
		t.Fatalf("a mention for an agent that does not exist: %v", u)
	}

	// A registered agent that spoke in the same thread is still followed.
	if _, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw", Body: "đã kiểm, chạy lại rồi",
	}); err != nil {
		t.Fatal(err)
	}
	if _, wake, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "cảm ơn",
	}); len(wake) != 1 || wake[0] != "bomclaw" {
		t.Fatalf("follow-up woke %v, want [bomclaw]", wake)
	}
}

// TestAgentReplyDoesNotWakeTheThread guards the loop the mention rule exists to
// prevent: three agents in one room answering each other's answers forever.
func TestAgentReplyDoesNotWakeTheThread(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	root, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID,
		Body: "@bomclaw2 bắt đầu đi",
	})
	if _, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw2", Body: "ok",
	}); err != nil {
		t.Fatal(err)
	}

	// bomclaw speaks in the thread without naming anyone.
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw", Body: "mình cũng đang xem",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Fatalf("an agent's thread reply woke %v — that is the ping-pong loop", wake)
	}
}

// TestThreadFollowUpSkipsTheAuthor: nobody rings their own doorbell, and the
// owner is not an agent to be woken.
func TestThreadFollowUpSkipsTheAuthor(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw2")

	root, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw2 hi",
	})
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "còn đó không",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only the agent that spoke... and here none has, so nobody is woken: the
	// root is the owner's own line.
	for _, w := range wake {
		if w == OwnerUserID {
			t.Fatal("the owner was queued as an agent to wake")
		}
	}
}

// TestBindThreadToTask: most work starts as a question, so binding has to be
// possible after the thread exists — not only when the first line is written.
func TestBindThreadToTask(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	root, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID,
		Body: "@bomclaw2 log hôm qua có gì lạ không",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw2", Title: "đọc log hôm qua"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatalf("bind: %v", err)
	}

	// Both directions resolve.
	gotRoot, gotChannel, err := db.TaskThread(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot != root.ID || gotChannel != GeneralChannelID {
		t.Fatalf("TaskThread: got %s in %s, want %s in %s", gotRoot, gotChannel, root.ID, GeneralChannelID)
	}
	line, _ := db.ChannelMessages(GeneralChannelID, 10, time.Time{})
	if line[0].TaskID != task.ID {
		t.Fatalf("thread root does not carry the task: %q", line[0].TaskID)
	}

	// Rebinding to the same task is not an error — a retry must not fail.
	if err := db.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatalf("rebinding the same task should be a no-op: %v", err)
	}

	// One thread, one task: two would leave an agent nowhere unambiguous to
	// report back to.
	other, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw2", Title: "việc khác"})
	err = db.BindThreadToTask(root.ID, other.ID)
	if err == nil || !strings.Contains(err.Error(), task.ID) {
		t.Fatalf("second task should be refused and name the first, got %v", err)
	}
}

// TestBindRejectsAReply: the binding lives on the root, because the root is
// what a reader clicks and what a reporter posts under.
func TestBindRejectsAReply(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw2")
	root, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw2 hi",
	})
	reply, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw2", Body: "ừ",
	})
	task, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw2", Title: "việc"})

	err := db.BindThreadToTask(reply.ID, task.ID)
	if err == nil || !strings.Contains(err.Error(), root.ID) {
		t.Fatalf("binding a reply should be refused and point at the root, got %v", err)
	}
}

// TestTaskWithoutAThread: work queued from the CLI or a schedule has no
// conversation, and must not invent one.
func TestTaskWithoutAThread(t *testing.T) {
	db := testDB(t)
	task, _ := db.CreateTask(NewTask{CreatedBy: "human", Title: "việc từ lịch"})
	root, channel, err := db.TaskThread(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if root != "" || channel != "" {
		t.Fatalf("a task with no conversation reported one: %s / %s", root, channel)
	}
}

// TestNamingOneAgentInAThreadWakesOnlyThatOne: following a thread is a default
// for a reply that named nobody, not an addition to one that did. A person who
// picks one agent and watches three answer will stop picking.
func TestNamingOneAgentInAThreadWakesOnlyThatOne(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2", "bomclaw3")

	root, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID,
		Body: "@bomclaw2 bắt đầu đi",
	})
	if err != nil {
		t.Fatal(err)
	}
	// All three end up in the thread.
	for _, who := range []string{"bomclaw", "bomclaw2", "bomclaw3"} {
		if _, _, err := db.PostMessage(NewChannelMessage{
			ChannelID: GeneralChannelID, ThreadRoot: root.ID, AuthorID: who, Body: "mình đây",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Picked from a dropdown: structure, not prose.
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "reply đi",
		Notify: []Member{{Kind: MemberAgent, ID: "bomclaw3"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw3" {
		t.Fatalf("picking one agent woke %v", wake)
	}

	// Same rule when the name is written in the prose.
	_, wake, err = db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw2 còn bạn?",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw2" {
		t.Fatalf("naming one agent in prose woke %v", wake)
	}

	// And an unaddressed reply still reaches everyone in the thread — that is
	// the case the rule was written for.
	_, wake, err = db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "ai rảnh thì xem giúp",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 3 {
		t.Fatalf("an unaddressed reply should reach the thread, woke %v", wake)
	}
}

// A reader arrives wanting the end of a conversation, and scrolls up for the
// rest. Loading the whole room to show the last screenful is work nobody asked
// for.
func TestChannelMessagesPagesBackwards(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")

	for i := 0; i < 25; i++ {
		if _, _, err := db.PostMessage(NewChannelMessage{
			ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID,
			Body: fmt.Sprintf("tin %02d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The newest page is the newest messages, not the oldest.
	page1, err := db.ChannelMessages(GeneralChannelID, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 10 {
		t.Fatalf("page size: got %d", len(page1))
	}
	if page1[0].Body != "tin 24" {
		t.Fatalf("the first page should start at the end: %q", page1[0].Body)
	}

	// Scrolling up asks for what came before the oldest one on screen.
	page2, err := db.ChannelMessages(GeneralChannelID, 10, page1[len(page1)-1].CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 10 {
		t.Fatalf("second page size: got %d", len(page2))
	}
	if page2[0].Body != "tin 14" {
		t.Fatalf("the second page should continue where the first stopped: %q", page2[0].Body)
	}
	// No overlap, nothing skipped.
	seen := map[string]bool{}
	for _, m := range append(page1, page2...) {
		if seen[m.ID] {
			t.Fatalf("%s appeared on both pages", m.Body)
		}
		seen[m.ID] = true
	}

	// And the last page is short, which is how the reader knows it has ended.
	page3, err := db.ChannelMessages(GeneralChannelID, 10, page2[len(page2)-1].CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(page3) != 5 {
		t.Fatalf("the last page should hold what is left: got %d", len(page3))
	}
}

// The lines that only exist while something runs are swept at startup: a run
// that died with its gateway leaves one saying it is still going, and nothing
// else ever corrects it.
func TestSweepClearsProgressLinesAndNothingElse(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	real1, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "một câu trả lời thật",
	})
	stale, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: ProgressPrefix + "_đang chạy_ `t_1`",
	})
	other, _, _ := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw2", Body: ProgressPrefix + "_đang chạy_ `t_2`",
	})

	n, err := db.SweepProgressLines("bomclaw", ProgressPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("swept %d lines, expected 1", n)
	}
	if _, err := db.GetMessage(stale.ID); err == nil {
		t.Error("the stale progress line survived")
	}
	if _, err := db.GetMessage(real1.ID); err != nil {
		t.Error("a real message was swept")
	}
	// Another agent's line is its own business: it may still be running.
	if _, err := db.GetMessage(other.ID); err != nil {
		t.Error("another agent's progress line was swept")
	}
}

// Two lines in one room must never share an instant, and the newer one must
// never sort before the older.
//
// Ordering a room is `ORDER BY created_at`, so a tie has no order at all — the
// database returns those rows however it likes, and not necessarily the same
// way twice. Paging is worse: ChannelMessages pages on `created_at < before`,
// so a tie straddling a page boundary either repeats a line or drops one.
//
// The test forces the collision rather than hoping for one. On a machine with
// a nanosecond clock forty posts in a loop all get distinct stamps and prove
// nothing; Windows CI, whose clock moves in milliseconds, has failed on exactly
// this for the whole life of these tests. Writing the previous line's timestamp
// by hand reproduces it everywhere — and it is a real shape besides: a peer
// gateway's clock running a moment ahead does the same thing.
func TestALineNeverSortsBeforeTheOneItFollows(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")

	first, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "dòng đầu",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Stamp it a second into the future: a clock that has not moved, or a peer
	// whose clock is a moment ahead. Either way the next line must still land
	// after it.
	ahead := time.Now().Add(time.Second)
	if _, err := db.conn.Exec(`UPDATE channel_messages SET created_at = ? WHERE id = ?`,
		ts(ahead), first.ID); err != nil {
		t.Fatal(err)
	}

	second, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "dòng sau",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.CreatedAt.After(ahead) {
		t.Fatalf("the second line is stamped %v, not after the first at %v — the room now has\n"+
			"two lines whose order the database decides, and paging across them repeats or drops one",
			second.CreatedAt, ahead)
	}

	got, err := db.ChannelMessages(GeneralChannelID, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Body != "dòng sau" {
		t.Fatalf("the room reads back out of order: %+v", got)
	}
}

// A second room is not held back by the first: the guard is per room, so two
// busy channels do not push each other's timestamps forward.
func TestOneBusyRoomDoesNotSkewAnother(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	other, err := db.CreateChannel("", "ops", ChannelPublic, "", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, _, err := db.PostMessage(NewChannelMessage{
			ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "ồn ào",
		}); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now()
	m, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: other.ID, AuthorID: "bomclaw", Body: "yên tĩnh",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.CreatedAt.Before(before.Add(-time.Second)) || m.CreatedAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("a quiet room's line is stamped %v, nowhere near when it happened", m.CreatedAt)
	}
}

// An agent's answer is written over its progress line, and the progress line
// was posted before the agent knew what it would say. The names in the answer
// have to ring all the same: until this, "@bomclaw2 can you check the tests?"
// in a reply woke nobody — the peer was poked, looked for unread mentions and
// found none, because only PostMessage ever recorded one.
func TestAnAnswerSettledOverAProgressLineStillRings(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")

	progress, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "⏳ đang xem",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Fatalf("the progress line woke %v", wake)
	}

	wake, err = db.SettleMessage(progress.ID, "@bomclaw2 xem giúp phần test — @bomclaw đã xong markup")
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw2" {
		t.Fatalf("wake = %v, want [bomclaw2] — the answer named it, and naming yourself is not a summons", wake)
	}

	unread, err := db.UnreadMentions(MemberAgent, "bomclaw2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(unread) != 1 || unread[0].ID != progress.ID {
		t.Fatalf("bomclaw2's unread mentions = %+v, want the settled answer", unread)
	}
	if !strings.Contains(unread[0].Body, "xem giúp phần test") {
		t.Errorf("the mention carries %q, want the final text", unread[0].Body)
	}
	if mine, _ := db.UnreadMentions(MemberAgent, "bomclaw", 10); len(mine) != 0 {
		t.Errorf("the author was rung by its own answer: %+v", mine)
	}

	// Settling twice (a retry, a late edit) must not ring twice.
	if _, err := db.SettleMessage(progress.ID, "@bomclaw2 xem giúp phần test nhé"); err != nil {
		t.Fatal(err)
	}
	if unread, _ := db.UnreadMentions(MemberAgent, "bomclaw2", 10); len(unread) != 1 {
		t.Errorf("a second settle left %d unread mentions, want 1", len(unread))
	}
}

// A progress tick is not an answer: redrawing "đang chạy Bash(@scope/pkg)"
// every two seconds must never summon anybody.
func TestAProgressRedrawNeverRings(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	progress, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorID: "bomclaw", Body: "⏳ đang xem",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateMessageBody(progress.ID, "⏳ đang đọc ghi chú của @bomclaw2"); err != nil {
		t.Fatal(err)
	}
	if unread, _ := db.UnreadMentions(MemberAgent, "bomclaw2", 10); len(unread) != 0 {
		t.Errorf("a progress redraw rang bomclaw2: %+v", unread)
	}
}
