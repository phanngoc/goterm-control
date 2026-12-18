package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A handler that rings an agent after answering leaves that ring running
// against coord.db. Until 2026-12-18 nothing could wait for it, so a test that
// closed its database and removed its folder raced the ring: SQLite recreated
// coord.db-shm in the folder being deleted, and the test failed with "TempDir
// RemoveAll cleanup: directory not empty" one run in seven. Deps.Background
// counts those rings, so whoever owns the database can wait for them first.
func TestRingsAfterTheAnswerAreCountedInBackground(t *testing.T) {
	cases := []struct {
		method string
		params func(cdb *coord.DB) map[string]any
	}{
		{"tasks.unblock", func(cdb *coord.DB) map[string]any {
			blockedTask(t, cdb)
			waiting, _ := cdb.WaitingOnPerson(1)
			return map[string]any{"id": waiting[0].Task.ID, "note": "làm đi"}
		}},
		{"tasks.create", func(*coord.DB) map[string]any {
			return map[string]any{"title": "dựng trang", "assigned_to": "bomclaw2"}
		}},
		{"tasks.resume", func(cdb *coord.DB) map[string]any {
			task, _ := cdb.CreateTask(coord.NewTask{Title: "x", CreatedBy: "owner", AssignedTo: "bomclaw2"})
			c, _ := cdb.ClaimTask("bomclaw2")
			_ = cdb.FinishTask(c.ID, "bomclaw2", coord.TaskFailed, "hết lượt", c.Attempts)
			return map[string]any{"id": task.ID}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			rang := make(chan struct{}, 4)
			release := make(chan struct{})
			door := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rang <- struct{}{}
				<-release
				_, _ = w.Write(pokeResult)
			}))
			defer door.Close()
			defer close(release)

			cdb, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer cdb.Close()
			addr := "ws://" + strings.TrimPrefix(door.URL, "http://") + "/ws"
			if err := cdb.RegisterAgent(coord.Agent{ID: "bomclaw2", WSAddr: addr}); err != nil {
				t.Fatal(err)
			}

			bg := new(sync.WaitGroup)
			call := NewMethodHandler(Deps{Coord: cdb, AgentID: "bomclaw", Background: bg})
			raw, _ := json.Marshal(tc.params(cdb))
			if _, err := call(context.Background(), tc.method, raw); err != nil {
				t.Fatalf("%s: %v", tc.method, err)
			}

			select {
			case <-rang:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s rang nobody", tc.method)
			}
			done := make(chan struct{})
			go func() { bg.Wait(); close(done) }()
			select {
			case <-done:
				t.Fatalf("%s: Background.Wait returned while the ring is still running", tc.method)
			case <-time.After(50 * time.Millisecond):
			}
			release <- struct{}{}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: Background.Wait did not return after the ring finished", tc.method)
			}
		})
	}
}

// blockedTask files a task for bomclaw2 and leaves it waiting on a person.
func blockedTask(t *testing.T, cdb *coord.DB) {
	t.Helper()
	if _, err := cdb.CreateTask(coord.NewTask{Title: "deploy", CreatedBy: "owner", AssignedTo: "bomclaw2"}); err != nil {
		t.Fatal(err)
	}
	c, err := cdb.ClaimTask("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	if err := cdb.BlockTaskAsking(c.ID, "bomclaw2", c.Attempts, coord.BlockedOnHuman, "", "staging hay production?"); err != nil {
		t.Fatal(err)
	}
}
