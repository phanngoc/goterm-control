package bot

import (
	"context"
	"fmt"
	"testing"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/memory"
	"github.com/ngocp/goterm-control/internal/session"
)

type compactingClient struct {
	funcClient
	got   *session.Session
	model string
}

func (c *compactingClient) Compact(_ context.Context, s *session.Session, model, _ string, _ chat.StreamCallbacks) (chat.Compaction, error) {
	c.got, c.model = s, model
	s.AddUsage(0, 0, 0.13)
	return chat.Compaction{Before: 250_000, After: 4_000}, nil
}

// A compaction runs beside the live session, never on it: a turn starting at
// the same moment counts its own usage and answers its own steering.
func TestCompactSessionLeavesTheLiveSessionItsOwn(t *testing.T) {
	llm := &compactingClient{}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)
	sess.SetSessionID("cli-1")
	sess.SetAccount("acct")
	sess.SetWorkspace("/w")
	got, err := f.h.CompactSession(context.Background(), sess, "m", "")
	if err != nil || got.After != 4_000 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if llm.got == sess || llm.got.ID == sess.ID {
		t.Error("compacted on the live session")
	}
	if llm.got.GetSessionID() != "cli-1" || llm.got.GetAccount() != "acct" || llm.got.GetWorkspace() != "/w" || llm.model != "m" {
		t.Errorf("ran on %s/%s in %s with %s", llm.got.GetSessionID(), llm.got.GetAccount(), llm.got.GetWorkspace(), llm.model)
	}
	if _, _, cost := sess.Usage(); cost != 0 {
		t.Errorf("its cost was booked on the live session: %v", cost)
	}
	if sess.LastContextTokens() != 4_000 {
		t.Errorf("live context = %d", sess.LastContextTokens())
	}
}

// A room prompt leaves out what the conversation already holds. When that
// conversation is gone, the new one gets the prompt that leaves nothing out.
func TestANewConversationGetsTheFullPrompt(t *testing.T) {
	var asked []string
	llm := &funcClient{}
	llm.send = func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		if sess.GetSessionID() == "gone" {
			return fmt.Errorf("%w: gone", chat.ErrSessionNotFound)
		}
		cb.OnText("ok")
		return nil
	}
	f := newEngineFixture(t, promptSpy{llm, &asked}, memory.Config{})
	sess := f.sess.Get(1)
	sess.SetSessionID("gone")
	sess.SetFreshPrompt("question + everything")
	if _, err := f.h.RunTurn(context.Background(), sess, 1, "m", "question", &recordingSink{}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || asked[0] != "question" || asked[1] != "question + everything" {
		t.Errorf("asked %q", asked)
	}
}

type promptSpy struct {
	*funcClient
	asked *[]string
}

func (p promptSpy) SendMessage(ctx context.Context, s *session.Session, m, text, mem string, cb chat.StreamCallbacks) error {
	*p.asked = append(*p.asked, text)
	return p.funcClient.SendMessage(ctx, s, m, text, mem, cb)
}
