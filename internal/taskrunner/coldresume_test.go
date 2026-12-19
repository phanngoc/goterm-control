package taskrunner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

func TestColdResumeNeedsAllThreeBars(t *testing.T) {
	now := time.Now()
	big := coord.SessionRef{Provider: "claude", SessionID: "s", ContextTokens: 250_000}
	cases := []struct {
		name       string
		ref        coord.SessionRef
		ended      time.Time
		checkpoint string
		want       bool
	}{
		{"big, cold, checkpoint", big, now.Add(-2 * time.Hour), "where I stopped", true},
		{"exactly at the TTL", big, now.Add(-coldAfter), "note", true},
		{"cache still warm", big, now.Add(-50 * time.Minute), "note", false},
		{"small conversation", coord.SessionRef{SessionID: "s", ContextTokens: 60_000}, now.Add(-5 * time.Hour), "note", false},
		{"no checkpoint to carry it", big, now.Add(-5 * time.Hour), "  \n", false},
		{"ref from before sizes were recorded", coord.SessionRef{SessionID: "s"}, now.Add(-5 * time.Hour), "note", false},
		{"no finished run", big, time.Time{}, "note", false},
	}
	for _, c := range cases {
		if got := coldResume(c.ref, c.ended, c.checkpoint, now); got != c.want {
			t.Errorf("%s: coldResume = %v, want %v", c.name, got, c.want)
		}
	}
}

// A task that stopped with a big conversation and a checkpoint, and comes
// back hours later, starts a fresh session from the checkpoint; the same task
// coming back within the hour resumes.
func TestBigConversationComingBackColdStartsFresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		age       time.Duration
		wantFresh bool
	}{
		{"cold", 3 * time.Hour, true},
		{"warm", 10 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "Ship the PR"})

			llm := &stubLLM{
				reply: "waiting on CI…",
				delay: 2 * time.Second, // longer than the run cap below
				hook: func(_ context.Context, sess *session.Session, _ chat.StreamCallbacks) {
					tk, _ := db.GetTask(created.ID)
					_ = db.SetCheckpoint(created.ID, "a2", tk.Attempts, "PR #9 open, CI running")
					sess.SetLastContextTokens(240_000)
				},
			}
			r := New(db, llm, nil, Config{AgentID: "a2", Model: "m", Interval: 10 * time.Millisecond, Timeout: 150 * time.Millisecond})
			r.claimAndRun(context.Background())

			task, _ := db.GetTask(created.ID)
			if ref := coord.ParseSessionRef(task.SessionRef); ref.ContextTokens != 240_000 {
				t.Fatalf("session ref = %+v, want the conversation's size recorded", ref)
			}
			past := time.Now().Add(-tc.age).UTC().Format(time.RFC3339Nano)
			if _, err := db.Conn().Exec(`UPDATE task_runs SET started_at = ?, ended_at = ? WHERE task_id = ?`,
				past, past, created.ID); err != nil {
				t.Fatal(err)
			}

			llm.mu.Lock()
			llm.delay, llm.hook, llm.reply = 0, nil, "merged"
			llm.mu.Unlock()
			r.claimAndRun(context.Background())

			sessions := llm.seenSessions()
			if len(sessions) != 2 {
				t.Fatalf("sessions = %v, want two runs", sessions)
			}
			p := llm.seen()[1]
			if tc.wantFresh {
				if sessions[1] != "" {
					t.Errorf("run 2 resumed %q; a big cold conversation must start fresh", sessions[1])
				}
				for _, want := range []string{"PR #9 open, CI running", "not available", "starts without the previous conversation"} {
					if !strings.Contains(p, want) {
						t.Errorf("run 2 prompt missing %q:\n%s", want, p)
					}
				}
			} else {
				if sessions[1] != "stub-session" {
					t.Errorf("run 2 got session %q; a warm one must be resumed", sessions[1])
				}
				if strings.Contains(p, "starts without the previous conversation") {
					t.Errorf("a resumed run was told its conversation was set aside:\n%s", p)
				}
			}
		})
	}
}
