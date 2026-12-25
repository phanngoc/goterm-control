package session

import "testing"

// A run hands its CLI a few facts about itself. Per session rather than
// os.Setenv, because a gateway runs several turns at once and a process-wide
// variable would give one turn's task id to another turn's CLI.
func TestSessionEnvIsPerConversation(t *testing.T) {
	a, b := New(1), New(2)
	if got := a.GetEnv(); got != nil {
		t.Fatalf("a fresh session already carries %v", got)
	}
	a.SetEnv("BOMCLAW_TASK_ID", "t_1")
	a.SetEnv("BOMCLAW_TASK_CHANNEL", "ch_bds")
	b.SetEnv("BOMCLAW_TASK_ID", "t_2")

	want := []string{"BOMCLAW_TASK_CHANNEL=ch_bds", "BOMCLAW_TASK_ID=t_1"}
	got := a.GetEnv()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("GetEnv() = %v, want %v (sorted, KEY=VALUE)", got, want)
	}
	if other := b.GetEnv(); len(other) != 1 || other[0] != "BOMCLAW_TASK_ID=t_2" {
		t.Fatalf("one conversation saw another's environment: %v", other)
	}
	// A nil receiver is the "no session" case the clients hit on a bare call.
	var none *Session
	if got := none.GetEnv(); got != nil {
		t.Errorf("nil session returned %v", got)
	}
}

// A room thread is its own lane; anything else is its chat's, so the owner's
// Direct room and Telegram — one conversation — stay one lane.
func TestLaneKeyIsTheConversation(t *testing.T) {
	a := New(ChannelChatID)
	a.ID = "ch_m_1"
	b := New(ChannelChatID)
	b.ID = "ch_m_2"
	if a.LaneKey() == b.LaneKey() {
		t.Fatalf("two room threads share lane %q", a.LaneKey())
	}
	if got := a.LaneKey(); got != "th:ch_m_1" {
		t.Errorf("thread lane = %q", got)
	}
	tg, retired := NewWithSeq(42, 1), NewWithSeq(42, 2)
	if tg.LaneKey() != "tg:42" || retired.LaneKey() != tg.LaneKey() {
		t.Errorf("a chat's sessions are not one lane: %q, %q", tg.LaneKey(), retired.LaneKey())
	}
	if g := New(-1001234); g.LaneKey() != "tg:-1001234" {
		t.Errorf("a Telegram group chat (negative id) got lane %q", g.LaneKey())
	}
}

// A turn hears about its CLI session the moment the CLI names it, once, and
// stops hearing when it lets go.
func TestOnSessionIDHearsANewSession(t *testing.T) {
	s := New(ChannelChatID)
	var heard []string
	s.OnSessionID(func(id string) { heard = append(heard, id) })
	s.SetSessionID("cli-1")
	s.SetSessionID("cli-1") // the same id again is not news
	s.SetSessionID("")
	s.OnSessionID(nil)
	s.SetSessionID("cli-2")
	if len(heard) != 1 || heard[0] != "cli-1" {
		t.Fatalf("heard %v, want [cli-1]", heard)
	}
}
