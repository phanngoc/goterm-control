package billing

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// Whether a turn is sandboxed follows whose workspace it is, never its plan:
// a customer comped onto the Internal plan keeps its sandbox
// (docs/design/byo-agents.md, M1).
func TestApplySandboxesEveryCustomerWhateverThePlan(t *testing.T) {
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", PasswordHash: "x"})
	acme, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetWorkspacePlan(acme.ID, coord.PlanInternal, timeZero, "", "t"); err != nil {
		t.Fatal(err)
	}
	for ws, want := range map[string]string{acme.ID: acme.ID, coord.DefaultWorkspaceID: ""} {
		tr := &Turn{db: db, Workspace: ws}
		tr.Plan, _ = db.WorkspacePlan(ws)
		sess := &session.Session{}
		tr.Apply(sess)
		if got := sess.SandboxWorkspace(); got != want {
			t.Errorf("workspace %s (plan %s): sandbox %q, want %q", ws, tr.Plan.ID, got, want)
		}
	}
}

var timeZero time.Time
