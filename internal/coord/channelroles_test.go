package coord

import (
	"errors"
	"testing"
	"time"
)

func TestWhoCanManageARoomAndWhoCanSpeakInAReadOnlyOne(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")     // workspace owner
	binh := mustAccount(t, db, "binh", "") // creates the room
	chi := mustAccount(t, db, "chi", "")   // ordinary member
	out := mustAccount(t, db, "dung", "")  // not in the company
	w, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{binh.ID, chi.ID} {
		if err := db.AddWorkspaceMember(w.ID, MemberUser, id, RoleMember); err != nil {
			t.Fatal(err)
		}
	}
	room, err := db.CreateChannelIn(w.ID, "launch", ChannelPublic, "", binh.ID,
		[]Member{{Kind: MemberUser, ID: binh.ID}, {Kind: MemberUser, ID: chi.ID}})
	if err != nil {
		t.Fatal(err)
	}

	can := func(id string) bool {
		ok, err := db.CanManageChannel(room.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !can(binh.ID) {
		t.Error("the room's creator cannot manage it")
	}
	if !can(an.ID) || !can(OwnerUserID) {
		t.Error("the workspace owner or the superadmin cannot manage the room")
	}
	if can(chi.ID) || can(out.ID) {
		t.Error("an ordinary member or an outsider can manage the room")
	}
	if err := db.SetChannelRole(room.ID, chi.ID, ChannelRoleManager); err != nil {
		t.Fatal(err)
	}
	if !can(chi.ID) {
		t.Error("a member made manager cannot manage the room")
	}
	if err := db.SetChannelRole(room.ID, out.ID, ChannelRoleManager); err == nil {
		t.Error("someone outside the room was made its manager")
	}
	if err := db.SetChannelRole(room.ID, chi.ID, ""); err != nil {
		t.Fatal(err)
	}

	if err := db.SetChannelReadOnly(room.ID, true); err != nil {
		t.Fatal(err)
	}
	post := func(kind, id string) error {
		_, _, err := db.PostMessage(NewChannelMessage{ChannelID: room.ID, AuthorKind: kind, AuthorID: id, Body: "hi"})
		return err
	}
	if err := post(MemberUser, chi.ID); !errors.Is(err, ErrReadOnly) {
		t.Errorf("an ordinary member posted in a read-only room: %v", err)
	}
	if err := post(MemberUser, binh.ID); err != nil {
		t.Errorf("the manager could not post in their read-only room: %v", err)
	}
	if err := post(MemberAgent, "bomclaw"); err != nil {
		t.Errorf("a bot could not answer in a read-only room: %v", err)
	}
	if c, _ := db.GetChannel(room.ID); !c.ReadOnly {
		t.Error("GetChannel does not say the room is read-only")
	}

	if err := db.ArchiveChannel(room.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.UnarchiveChannel(room.ID); err != nil {
		t.Fatal(err)
	}
	all, err := db.AllChannels()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range all {
		if c.ID == room.ID {
			found = true
			for _, m := range c.Members {
				if m.ID == binh.ID && m.Role != ChannelRoleManager {
					t.Error("AllChannels lost the manager role")
				}
			}
		}
	}
	if !found {
		t.Error("AllChannels does not list the room")
	}
}

func TestDisablingAnAccountEndsItsSessions(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	if err := db.CreateAuthSession("hash-1", an.ID, DefaultWorkspaceID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountDisabled(an.ID, true); err != nil {
		t.Fatal(err)
	}
	if s, err := db.AuthSessionByToken("hash-1"); err == nil && s != nil {
		t.Error("a disabled account kept its session")
	}
	if err := db.SetAccountDisabled(OwnerUserID, true); err == nil {
		t.Error("the first account was disabled")
	}
}

// Every call lands in exactly one room and with one requester, and the totals
// add up.
func TestBurnPutsEachCallInItsRoomAndWithWhoAsked(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	room, err := db.CreateChannelIn(DefaultWorkspaceID, "deals", ChannelPublic, "", OwnerUserID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.JoinChannel(room.ID, MemberUser, an.ID); err != nil {
		t.Fatal(err)
	}
	msg, _, err := db.PostMessage(NewChannelMessage{ChannelID: room.ID, AuthorKind: MemberUser, AuthorID: an.ID, Body: "@bomclaw find deals"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterAgent(Agent{ID: "bomclaw2"}); err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateTask(NewTask{CreatedBy: "bomclaw2", Title: "t", ChannelID: room.ID})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	n := 0
	call := func(rootType, tags string, cost float64) string {
		n++
		root := &Run{ID: "root" + string(rune('a'+n)), AgentID: "bomclaw", Name: rootType, RunType: rootType,
			Status: "success", StartedAt: now, Tags: tags}
		root.TraceID = root.ID
		root.DottedOrder = DottedOrderSegment(now, root.ID)
		if err := db.InsertRun(root); err != nil {
			t.Fatal(err)
		}
		llm := &Run{ID: root.ID + "-llm", TraceID: root.ID, ParentRunID: root.ID, AgentID: "bomclaw", Name: "claude",
			RunType: RunTypeLLM, Status: "success", StartedAt: now, InputTokens: 10, OutputTokens: 5}
		llm.DottedOrder = root.DottedOrder + "." + DottedOrderSegment(now, llm.ID)
		if err := db.InsertRun(llm); err != nil {
			t.Fatal(err)
		}
		if _, err := db.conn.Exec(`UPDATE runs SET cost_usd = ? WHERE id = ?`, cost, llm.ID); err != nil {
			t.Fatal(err)
		}
		return root.ID
	}
	call(RunTypeChain, `["channel:`+room.ID+`","message:`+msg.ID+`"]`, 3)
	taskTrace := call(RunTypeTask, "", 2)
	if _, err := db.StartRun(task.ID, "bomclaw2", 1, taskTrace); err != nil {
		t.Fatal(err)
	}
	call(RunTypeChain, `["schedule-name:daily"]`, 1)
	call(RunTypeChain, "", 4)

	b, err := db.BurnSince(now.Add(-time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Total.Calls != 4 || b.Total.CostUSD != 10 {
		t.Fatalf("total = %+v, want 4 calls costing 10", b.Total)
	}
	got := map[string]float64{}
	for _, c := range b.Channels {
		got[c.Key] = c.CostUSD
	}
	if got[room.ID] != 5 || got["schedule:daily"] != 1 || got["chat"] != 4 {
		t.Fatalf("by room = %v", got)
	}
	who := map[string]float64{}
	for _, r := range b.Requesters {
		who[r.Key] = r.CostUSD
	}
	if who["user:"+an.ID] != 3 || who["agent:bomclaw2"] != 2 || who["user:"+OwnerUserID] != 4 || who["schedule"] != 1 {
		t.Fatalf("by requester = %v", who)
	}
	if only, _ := db.BurnSince(now.Add(-time.Hour), room.ID); only.Total.CostUSD != 5 {
		t.Errorf("one room's burn = %v, want 5", only.Total.CostUSD)
	}
}

func TestDeletingAnAccountKeepsWhatItSaid(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "an@acme.vn")
	w, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	binh := mustAccount(t, db, "binh", "")
	if err := db.AddWorkspaceMember(w.ID, MemberUser, binh.ID, RoleMember); err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateChannelIn(w.ID, "x", ChannelPublic, "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}, {Kind: MemberUser, ID: binh.ID}})
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := db.PostMessage(NewChannelMessage{ChannelID: room.ID, AuthorKind: MemberUser, AuthorID: binh.ID, Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteAccount(an.ID); !errors.Is(err, ErrLastOwner) {
		t.Errorf("deleting the only owner of a workspace: %v", err)
	}
	if err := db.DeleteAccount(OwnerUserID); err == nil {
		t.Error("the first account was deleted")
	}
	if err := db.DeleteAccount(binh.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AccountByID(binh.ID); err == nil {
		t.Error("the account is still there")
	}
	if ok, _ := db.IsChannelMember(room.ID, MemberUser, binh.ID); ok {
		t.Error("the deleted account is still in the room")
	}
	if role, _ := db.WorkspaceRole(w.ID, MemberUser, binh.ID); role != "" {
		t.Error("the deleted account is still in the workspace")
	}
	if m, err := db.getMessage(msg.ID); err != nil || m.AuthorID != binh.ID {
		t.Errorf("what the account said was lost: %v", err)
	}
	// Free again: the same username can be taken by someone new.
	mustAccount(t, db, "binh", "")
}
