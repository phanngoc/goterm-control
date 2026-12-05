package coord

import (
	"errors"
	"testing"
	"time"
)

func TestPlansCapMembersRoomsAndWorkspaces(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	w, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := db.WorkspacePlan(w.ID); p.ID != PlanFree {
		t.Fatalf("a new workspace is on %s, want free", p.ID)
	}
	if p, _ := db.WorkspacePlan(DefaultWorkspaceID); p.ID != PlanInternal {
		t.Fatalf("the default workspace is on %s, want internal", p.ID)
	}

	// Free: 5 members (an is one).
	for i := 0; i < 4; i++ {
		u := mustAccount(t, db, "user"+string(rune('a'+i)), "")
		if err := db.AddWorkspaceMember(w.ID, MemberUser, u.ID, RoleMember); err != nil {
			t.Fatalf("member %d: %v", i+2, err)
		}
	}
	sixth := mustAccount(t, db, "sixth", "")
	if err := db.AddWorkspaceMember(w.ID, MemberUser, sixth.ID, RoleMember); !errors.Is(err, ErrPlanLimit) {
		t.Fatalf("a sixth member on Free: %v, want a plan limit", err)
	}

	// Free: 3 rooms (#general is one).
	for _, n := range []string{"a", "b"} {
		if _, err := db.CreateChannelIn(w.ID, n, ChannelPublic, "", an.ID, nil); err != nil {
			t.Fatalf("room %s: %v", n, err)
		}
	}
	if _, err := db.CreateChannelIn(w.ID, "c", ChannelPublic, "", an.ID, nil); !errors.Is(err, ErrPlanLimit) {
		t.Fatalf("a fourth room on Free: %v", err)
	}

	// One workspace on Free.
	if err := db.CanCreateWorkspace(an.ID); !errors.Is(err, ErrPlanLimit) {
		t.Fatalf("a second workspace on Free: %v", err)
	}

	// Pro lifts them; a lapsed Pro falls back to Free.
	if err := db.SetWorkspacePlan(w.ID, PlanPro, time.Time{}, "", "test"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddWorkspaceMember(w.ID, MemberUser, sixth.ID, RoleMember); err != nil {
		t.Fatalf("a sixth member on Pro: %v", err)
	}
	if err := db.CanCreateWorkspace(an.ID); err != nil {
		t.Fatalf("a second workspace on Pro: %v", err)
	}
	if err := db.SetWorkspacePlan(w.ID, PlanPro, time.Now().Add(-time.Hour), "", "test"); err != nil {
		t.Fatal(err)
	}
	if p, _ := db.WorkspacePlan(w.ID); p.ID != PlanFree {
		t.Errorf("a lapsed plan is %s, want free", p.ID)
	}

	// Free has only its trial credit; the default workspace is unlimited.
	if err := db.CheckCredits(w.ID, 50); !errors.Is(err, ErrPlanLimit) {
		t.Errorf("a 50-credit turn on Free: %v, want refused", err)
	}
	if err := db.CheckCredits(w.ID, 2); err != nil {
		t.Errorf("a 2-credit turn on Free's trial: %v", err)
	}
	if err := db.CheckCredits(DefaultWorkspaceID, 1e6); err != nil {
		t.Errorf("a bot turn in the default workspace: %v", err)
	}
}

func TestDeletingAWorkspaceTakesItsRoomsAndKeepsTheAccounts(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	w, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateChannelIn(w.ID, "x", ChannelPublic, "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PostMessage(NewChannelMessage{ChannelID: room.ID, AuthorKind: MemberUser, AuthorID: an.ID, Body: "@bomclaw hi"}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWorkspace(DefaultWorkspaceID); err == nil {
		t.Error("the default workspace was deleted")
	}
	if err := db.DeleteWorkspace(w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WorkspaceByID(w.ID); err == nil {
		t.Error("the workspace is still there")
	}
	if _, err := db.GetChannel(room.ID); err == nil {
		t.Error("its room is still there")
	}
	if _, err := db.AccountByID(an.ID); err != nil {
		t.Error("the account went with the workspace")
	}
	if err := db.DeleteAccount(an.ID); err != nil {
		t.Errorf("the former owner could not be deleted afterwards: %v", err)
	}
}

func TestAWorkspaceWithWorkIsNotDeleted(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	w, _ := db.CreateWorkspace("Acme", "", an.ID)
	room, _ := db.CreateChannelIn(w.ID, "x", ChannelPublic, "", an.ID, nil)
	if _, err := db.CreateTask(NewTask{CreatedBy: an.ID, Title: "t", ChannelID: room.ID}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWorkspace(w.ID); err == nil {
		t.Error("a workspace whose room holds a task was deleted")
	}
}
