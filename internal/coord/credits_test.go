package coord

import (
	"errors"
	"math"
	"testing"
	"time"
)

// flatPrice prices every call at $1 per million tokens of any kind.
func flatPrice(model string, in, out, cr, cw, ctx int) (float64, bool) {
	if model == "unpriced" {
		return 0, false
	}
	return float64(in+out+cr+cw) / 1e6, true
}

// roomTurn writes a finished room turn: its chain root tagged with the room
// and tier, and one model call under it.
func roomTurn(t *testing.T, db *DB, channelID, tier, model string, tokens int, dur time.Duration) string {
	t.Helper()
	start := time.Now().Add(time.Second)
	root := &Run{ID: newTestID("r"), Name: "turn", RunType: RunTypeChain, AgentID: "bomclaw", StartedAt: start,
		Tags: `["channel:` + channelID + `","tier:` + tier + `"]`}
	root.TraceID = root.ID
	root.DottedOrder = DottedOrderSegment(start, root.ID)
	if err := db.InsertRun(root); err != nil {
		t.Fatal(err)
	}
	call := &Run{ID: newTestID("c"), TraceID: root.ID, ParentRunID: root.ID, Name: "claude", RunType: RunTypeLLM,
		AgentID: "bomclaw", StartedAt: start, Model: model}
	call.DottedOrder = root.DottedOrder + "." + DottedOrderSegment(start, call.ID)
	if err := db.InsertRun(call); err != nil {
		t.Fatal(err)
	}
	if err := db.EndRun(call.ID, start.Add(dur), "", "", tokens, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunUsage(call.ID, Usage{CostUSD: 9}); err != nil {
		t.Fatal(err)
	}
	if err := db.EndRun(root.ID, start.Add(dur), "", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	return root.ID
}

var testIDs int

func newTestID(prefix string) string {
	testIDs++
	return prefix + time.Now().Format("150405.000000") + string(rune('a'+testIDs%26)) + itoa(testIDs)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestCreditsSettleChargesTheRoomsWorkspaceOnce(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	w, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetWorkspacePlan(w.ID, PlanPro, time.Time{}, "", "test"); err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateChannelIn(w.ID, "x", ChannelPublic, "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}

	// $1 of tokens over 3 minutes: 42.08 credits of tokens + 0.3 of sandbox.
	trace := roomTurn(t, db, room.ID, "T2", "m", 1_000_000, 3*time.Minute)
	n, err := db.SettleCredits(flatPrice)
	if err != nil || n != 2 {
		t.Fatalf("settle wrote %d lines, %v; want 2", n, err)
	}
	if n, _ := db.SettleCredits(flatPrice); n != 0 {
		t.Fatalf("a second settle wrote %d lines; want 0", n)
	}
	spent, _ := db.TraceCredits(trace)
	if !near(spent, CreditsPerUSD+0.3) {
		t.Fatalf("turn spent %.2f, want %.2f", spent, CreditsPerUSD+0.3)
	}
	b, err := db.CreditBalanceOf(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !near(b.IncludedLeft, 200-spent) || b.PurchasedLeft != 0 || !near(b.SpentThisMonth, spent) {
		t.Fatalf("balance %+v after spending %.2f", b, spent)
	}

	// A model with no list price is charged at the CLI's own figure ($9).
	roomTurn(t, db, room.ID, "T1", "unpriced", 10, time.Second)
	if _, err := db.SettleCredits(flatPrice); err != nil {
		t.Fatal(err)
	}
	b, _ = db.CreditBalanceOf(w.ID)
	// 42.38 + 378.72 + ~0 > 200: the included credit is gone and the rest is
	// owed against bought credit, which goes negative.
	if b.IncludedLeft != 0 || b.PurchasedLeft >= 0 {
		t.Fatalf("balance %+v, want included exhausted and purchased negative", b)
	}
	if err := db.CheckCredits(w.ID, 1); !errors.Is(err, ErrPlanLimit) {
		t.Fatalf("a turn with no credit left: %v, want refused", err)
	}

	// A pack bought brings it back.
	if err := db.GrantCredits(w.ID, CreditPurchase, 500, "gói 500", "owner"); err != nil {
		t.Fatal(err)
	}
	b, _ = db.CreditBalanceOf(w.ID)
	if b.Total <= 0 || b.Total >= 500 {
		t.Fatalf("after a 500 pack: %+v", b)
	}
	if err := db.CheckCredits(w.ID, 10); err != nil {
		t.Fatalf("a turn after buying credit: %v", err)
	}
	turns, grants, err := db.CreditActivity(w.ID, 10)
	if err != nil || len(turns) != 2 || len(grants) != 1 {
		t.Fatalf("activity: %d turns %d grants %v", len(turns), len(grants), err)
	}
}

func TestCreditsOwnerChatGoesToTheDefaultWorkspaceUnrefused(t *testing.T) {
	db := testDB(t)
	start := time.Now().Add(time.Second)
	root := &Run{ID: newTestID("r"), Name: "chat", RunType: RunTypeChain, AgentID: "bomclaw", StartedAt: start}
	root.TraceID, root.DottedOrder = root.ID, DottedOrderSegment(start, root.ID)
	if err := db.InsertRun(root); err != nil {
		t.Fatal(err)
	}
	call := &Run{ID: newTestID("c"), TraceID: root.ID, ParentRunID: root.ID, RunType: RunTypeLLM, AgentID: "bomclaw",
		StartedAt: start, Model: "m", DottedOrder: root.DottedOrder + ".x"}
	if err := db.InsertRun(call); err != nil {
		t.Fatal(err)
	}
	if err := db.EndRun(call.ID, start.Add(time.Second), "", "", 2_000_000, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SettleCredits(flatPrice); err != nil {
		t.Fatal(err)
	}
	b, err := db.CreditBalanceOf(DefaultWorkspaceID)
	if err != nil || !b.Unlimited || !near(b.SpentThisMonth, 2*CreditsPerUSD) {
		t.Fatalf("default workspace %+v %v", b, err)
	}
}

func TestTierEstimateNeedsHistory(t *testing.T) {
	db := testDB(t)
	if got := db.TierEstimate("T2", 50); got != 50 {
		t.Fatalf("no history: %v, want the fallback", got)
	}
}

func TestChannelAIMode(t *testing.T) {
	db := testDB(t)
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	room, err := db.CreateChannelIn(DefaultWorkspaceID, "y", ChannelPublic, "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetChannelAIMode(room.ID, "ky"); err != nil {
		t.Fatal(err)
	}
	if got := db.ChannelAIMode(room.ID); got != "ky" {
		t.Fatalf("mode %q", got)
	}
	if err := db.SetChannelAIMode(room.ID, "turbo"); err == nil {
		t.Fatal("an unknown mode must be refused")
	}
}
