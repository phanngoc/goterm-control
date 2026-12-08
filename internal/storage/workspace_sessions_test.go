package storage

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ngocp/goterm-control/internal/agent"
	"github.com/ngocp/goterm-control/internal/session"
)

// One agent's store holds every workspace's conversations. Each session
// records whose it is, keeps it, and one workspace's can be erased without
// touching another's or the operator's (docs/design/byo-agents.md, N1).
func TestSessionsRecordAndEraseTheirWorkspace(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "goterm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewSessionStore(db)
	msgs := NewMessageStore(db)

	mk := func(chat int64, ws string) *session.Session {
		s := session.New(chat)
		s.ID = s.ID + "_" + ws
		if ws != "" {
			s.SetSandboxScope(session.SandboxScope{Workspace: ws})
		}
		return s
	}
	a, b, op := mk(1, "w_a"), mk(2, "w_b"), mk(3, "")
	save := func(ss ...*session.Session) {
		chats := map[int64]*session.ChatState{}
		for _, s := range ss {
			chats[s.ChatID] = &session.ChatState{ActiveSessionID: s.ID, Sessions: map[string]*session.Session{s.ID: s}}
		}
		if err := store.Save(chats); err != nil {
			t.Fatal(err)
		}
	}
	save(a, b, op)
	for _, s := range []*session.Session{a, b, op} {
		if err := msgs.Append(s.ID, agent.Message{Role: "user", Content: "hi " + s.ID}); err != nil {
			t.Fatal(err)
		}
	}
	// A later save without a scope (a reload, a turn not yet planned) keeps it.
	a.SetSandboxScope(session.SandboxScope{})
	save(a)
	if ids, _ := store.WorkspaceSessions("w_a"); len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("w_a sessions: %v", ids)
	}

	ids, err := store.PurgeWorkspace("w_a")
	if err != nil || len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("purge: %v %v", ids, err)
	}
	count := func(q string, args ...any) int {
		var n int
		if err := db.conn.QueryRow(q, args...).Scan(&n); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM messages WHERE session_id = ?`, a.ID); n != 0 {
		t.Errorf("w_a's messages left: %d", n)
	}
	for _, s := range []*session.Session{b, op} {
		if n := count(`SELECT count(*) FROM messages WHERE session_id = ?`, s.ID); n != 1 {
			t.Errorf("%s lost its messages: %d", s.ID, n)
		}
	}
	if _, err := store.PurgeWorkspace(""); err == nil {
		t.Error("an empty workspace id purged the operator's sessions")
	}
}

// The dashboard and agent 1's gateway open the same store and migrate it at
// the same moment on a deploy. The one that finds the column already added
// must carry on, not die (2026-12-08).
func TestV8MigrationSurvivesTheColumnAlreadyThere(t *testing.T) {
	path := filepath.Join(t.TempDir(), "goterm.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// The column exists (a fresh store has it); pretend the version did
	// not get written yet, as for the process that lost the race.
	if err := db.setVersion(7); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer db.Close()
	if v, _ := db.currentVersion(); v != schemaVersion {
		t.Fatalf("version %d, want %d", v, schemaVersion)
	}
}
