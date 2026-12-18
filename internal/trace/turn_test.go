package trace

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

func openDB(t *testing.T) *coord.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetArtifactsDir(filepath.Join(dir, "artifacts"))
	t.Cleanup(func() { db.Close() })
	return db
}

func byName(runs []coord.Run) map[string]coord.Run {
	m := map[string]coord.Run{}
	for _, r := range runs {
		m[r.Name] = r
	}
	return m
}

// The structure a provider reports becomes the tree: a request under the
// call, the tools it asked for under it, closed by id in whatever order they
// finish, and a subagent's request under the tool that started it.
func TestTurnBuildsTheTreeFromProviderEvents(t *testing.T) {
	db := openDB(t)
	rec := New(db, "a1")
	root := rec.StartTrace("turn", coord.RunTypeChain, Meta{Model: "claude-opus-5-5", Provider: "claude"})
	call := root.Child("claude", coord.RunTypeLLM)
	turn := NewTurn(call)

	t0 := time.Now()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	for _, ev := range []chat.TraceEvent{
		{Kind: chat.TraceGenStart, ID: "msg_1", Name: "claude-opus-5-5", At: at(0)},
		{Kind: chat.TraceToolStart, ID: "r1", Name: "Read", Input: `{"file_path":"a"}`, At: at(100)},
		{Kind: chat.TraceToolStart, ID: "r2", Name: "Read", Input: `{"file_path":"b"}`, At: at(110)},
		{Kind: chat.TraceGenEnd, ID: "msg_1", At: at(120), FirstToken: at(50),
			Usage: chat.GenUsage{Input: 10, Output: 20, CacheRead: 1000, Context: 1010}},
		{Kind: chat.TraceToolEnd, ID: "r2", Output: "B", At: at(200)},
		{Kind: chat.TraceToolEnd, ID: "r1", Output: "A", IsError: true, At: at(300)},
		{Kind: chat.TraceGenStart, ID: "msg_2", Name: "claude-opus-5-5", At: at(300)},
		{Kind: chat.TraceToolStart, ID: "task1", Name: "Task", At: at(400)},
		{Kind: chat.TraceGenEnd, ID: "msg_2", At: at(400), StopReason: "max_tokens"},
		{Kind: chat.TraceGenStart, ID: "msg_s", ParentID: "task1", Name: "claude-haiku-5-5", At: at(410)},
		{Kind: chat.TraceGenEnd, ID: "msg_s", ParentID: "task1", At: at(500)},
		{Kind: chat.TraceToolEnd, ID: "task1", Output: "x", At: at(600)},
		{Kind: chat.TraceToolEnd, ID: "never-started", At: at(600)}, // ignored
	} {
		turn.Handle(ev)
	}
	if turn.GenCost() <= 0 {
		t.Error("no cost computed for priced requests")
	}
	call.End("ok", nil)
	root.End("ok", nil)
	rec.Close()

	runs, err := db.GetTraceTree(root.TraceID())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]coord.Run{}
	for _, r := range runs {
		ids[r.ID] = r
		if r.Status == coord.StatusPending {
			t.Errorf("%s left pending", r.Name)
		}
	}
	byExt := map[string]coord.Run{}
	for _, r := range runs {
		if r.ExternalID != "" {
			byExt[r.ExternalID] = r
		}
	}
	llm := byName(runs)["claude"]
	gen1, gen2, sub := byExt["msg_1"], byExt["msg_2"], byExt["msg_s"]
	if gen1.RunType != coord.RunTypeGeneration || gen1.ParentRunID != llm.ID {
		t.Errorf("msg_1 = %s under %s, want a generation under the call", gen1.RunType, gen1.ParentRunID)
	}
	if gen1.Name != "claude-opus-5-5 #1" || gen2.Name != "claude-opus-5-5 #2" {
		t.Errorf("generation names = %q, %q", gen1.Name, gen2.Name)
	}
	for _, id := range []string{"r1", "r2"} {
		if byExt[id].ParentRunID != gen1.ID {
			t.Errorf("%s hangs under %s, want the request that asked for it", id, ids[byExt[id].ParentRunID].Name)
		}
	}
	if byExt["r1"].Status != coord.StatusError || byExt["r2"].Status != coord.StatusSuccess {
		t.Errorf("r1 %s r2 %s: each Read must close by its own id", byExt["r1"].Status, byExt["r2"].Status)
	}
	if d := byExt["r2"].DurationMS; d < 85 || d > 95 {
		t.Errorf("r2 took %dms, want its own 90ms", d)
	}
	if byExt["task1"].ParentRunID != gen2.ID || sub.ParentRunID != byExt["task1"].ID {
		t.Error("the subagent's request must hang under the Task call that started it")
	}
	if gen2.Level != coord.LevelWarning {
		t.Errorf("a response cut at max_tokens has level %q, want WARNING", gen2.Level)
	}
	if gen1.CacheReadTokens != 1000 || gen1.CostUSD <= 0 || gen1.FirstTokenAt.IsZero() {
		t.Errorf("msg_1 detail: cache_read %d cost %f ttft %v", gen1.CacheReadTokens, gen1.CostUSD, gen1.FirstTokenAt)
	}
}

// A span the provider never closed used to stay "pending" forever, and the
// trace with it. Ending a parent closes what is still open under it, as an
// error at WARNING that says so.
func TestEndingAParentClosesWhatIsLeftOpen(t *testing.T) {
	db := openDB(t)
	rec := New(db, "a1")
	root := rec.StartTrace("turn", coord.RunTypeChain, Meta{})
	call := root.Child("claude", coord.RunTypeLLM)
	tool := call.Child("Bash", coord.RunTypeTool)
	_ = tool
	root.End("ok", nil)
	rec.Close()

	runs, _ := db.GetTraceTree(root.TraceID())
	m := byName(runs)
	if m["Bash"].Status != coord.StatusError || m["Bash"].Level != coord.LevelWarning {
		t.Errorf("orphan tool: status %s level %s, want error at WARNING", m["Bash"].Status, m["Bash"].Level)
	}
	if m["claude"].Status == coord.StatusPending {
		t.Error("the open call stayed pending")
	}
	if m["turn"].Status != coord.StatusSuccess {
		t.Errorf("root status = %s, want its own success", m["turn"].Status)
	}
}

// The provider's own cost and the requests' list-price sum disagreeing by more
// than 5% is a sign of a stale price table: a WARNING on the call.
func TestCostDisagreementIsAWarning(t *testing.T) {
	db := openDB(t)
	rec := New(db, "a1")
	root := rec.StartTrace("turn", coord.RunTypeChain, Meta{})
	call := root.Child("claude", coord.RunTypeLLM)
	turn := NewTurn(call)
	now := time.Now()
	turn.Handle(chat.TraceEvent{Kind: chat.TraceGenStart, ID: "m", Name: "claude-opus-5-5", At: now})
	turn.Handle(chat.TraceEvent{Kind: chat.TraceGenEnd, ID: "m", At: now, Usage: chat.GenUsage{Input: 1000, Output: 1000}})
	gen := turn.GenCost()
	turn.CheckCost(gen * 1.02) // within 5%: fine
	call.End("", nil)
	root.End("", nil)

	root2 := rec.StartTrace("turn2", coord.RunTypeChain, Meta{})
	call2 := root2.Child("claude", coord.RunTypeLLM)
	turn2 := NewTurn(call2)
	turn2.Handle(chat.TraceEvent{Kind: chat.TraceGenStart, ID: "m", Name: "claude-opus-5-5", At: now})
	turn2.Handle(chat.TraceEvent{Kind: chat.TraceGenEnd, ID: "m", At: now, Usage: chat.GenUsage{Input: 1000, Output: 1000}})
	turn2.CheckCost(gen * 2)
	call2.End("", nil)
	root2.End("", nil)
	rec.Close()

	r1, _ := db.GetTraceTree(root.TraceID())
	r2, _ := db.GetTraceTree(root2.TraceID())
	if l := byName(r1)["claude"].Level; l == coord.LevelWarning {
		t.Error("2% apart flagged")
	}
	if l := byName(r2)["claude"].Level; l != coord.LevelWarning {
		t.Errorf("2x apart: level %q, want WARNING", l)
	}
}

// What a call loaded is an event under it, its JSON the run's output; what
// the CLI then says about its MCP servers is added to the same event, and a
// retry that loaded the same kit does not write it twice.
func TestTurnRecordsPlugins(t *testing.T) {
	db := openDB(t)
	rec := New(db, "a1")
	root := rec.StartTrace("turn", coord.RunTypeChain, Meta{})
	call := root.Child("claude", coord.RunTypeLLM)
	turn := NewTurn(call)

	turn.Handle(chat.TraceEvent{Kind: chat.TracePlugins, Kit: arcadeKit()})
	turn.Handle(chat.TraceEvent{Kind: chat.TracePlugins, Kit: arcadeKit()}) // a retry
	turn.Handle(chat.TraceEvent{Kind: chat.TraceMCP, MCPStatus: map[string]string{"arcade": "connected"},
		Tools: []string{"Bash", "mcp__arcade__build", "mcp__arcade__playtest"}})
	call.End("ok", nil)
	root.End("ok", nil)
	rec.Close()

	runs, err := db.GetTraceTree(root.TraceID())
	if err != nil {
		t.Fatal(err)
	}
	var ev []coord.Run
	for _, r := range runs {
		if r.Name == PluginsEvent {
			ev = append(ev, r)
		}
	}
	if len(ev) != 1 {
		t.Fatalf("%d plugins events, want 1", len(ev))
	}
	if ev[0].RunType != coord.RunTypeEvent || ev[0].ParentRunID != call.ID() || ev[0].Status != coord.StatusSuccess {
		t.Fatalf("plugins event = %+v", ev[0])
	}
	io, err := db.GetRunIO([]string{ev[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	var got plugins.Loadout
	if err := json.Unmarshal([]byte(io[ev[0].ID].Outputs), &got); err != nil {
		t.Fatalf("outputs are not a loadout: %v\n%s", err, io[ev[0].ID].Outputs)
	}
	var g plugins.LoadedPlugin
	for _, p := range got.Plugins {
		if p.Name == "game-studio" {
			g = p
		}
	}
	if g.Name != "game-studio" || g.Source != "repo" || !g.Trusted || g.Fingerprint != "sha256:abc" {
		t.Fatalf("game-studio = %+v", g)
	}
	if g.MCPTools == nil || *g.MCPTools != 2 || g.MCPStatus["arcade"] != "connected" {
		t.Fatalf("MCP not recorded: %+v", g)
	}
}

// A kit with nothing to say still records the event, and MCP news before
// any kit (a backend that never sends one) is dropped quietly.
func TestTurnPluginsEdgeCases(t *testing.T) {
	db := openDB(t)
	rec := New(db, "a1")
	root := rec.StartTrace("turn", coord.RunTypeChain, Meta{})
	call := root.Child("codex", coord.RunTypeLLM)
	turn := NewTurn(call)
	turn.Handle(chat.TraceEvent{Kind: chat.TraceMCP, Tools: []string{"mcp__x__y"}})
	turn.Handle(chat.TraceEvent{Kind: chat.TracePlugins}) // nil kit
	call.End("ok", nil)
	root.End("ok", nil)
	rec.Close()

	runs, err := db.GetTraceTree(root.TraceID())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range runs {
		if r.Name == PluginsEvent {
			n++
		}
	}
	if n != 0 {
		t.Fatalf("%d plugins events from a nil kit", n)
	}
	var nilTurn *Turn
	nilTurn.Handle(chat.TraceEvent{Kind: chat.TracePlugins, Kit: arcadeKit()})
}

// arcadeKit is a kit as ch_arcade's turn has it: game-studio from the repo,
// trusted by the project at a fingerprint, its MCP server started; and a
// core plugin with no code.
func arcadeKit() *plugins.Kit {
	gs := &plugins.Plugin{Manifest: plugins.Manifest{Name: "game-studio"}, Kind: plugins.KindPlugin,
		Scope: plugins.ScopeProject, Dir: "/repo/.agents/plugins/game-studio", Status: plugins.Active,
		TrustedBy: plugins.TrustedByProject, TrustProject: "ch_arcade", Fingerprint: "sha256:abc",
		Servers: map[string]plugins.MCPServer{"arcade": {Command: "arcade"}}}
	art := &plugins.Plugin{Manifest: plugins.Manifest{Name: "artifacts"}, Kind: plugins.KindPlugin,
		Scope: plugins.ScopeAgent, Dir: "/agent/plugins/artifacts", Status: plugins.Active}
	return &plugins.Kit{Plugins: []*plugins.Plugin{art, gs}, Owner: map[string]string{"arcade": "game-studio"}}
}

// A call nobody traces gets a Turn with no call: the kit it is handed is
// never described, so nothing reads the disk for it.
func TestUntracedCallDoesNotDescribeTheKit(t *testing.T) {
	dir := t.TempDir() // a plugin folder whose fingerprint would be read
	k := &plugins.Kit{Plugins: []*plugins.Plugin{{Manifest: plugins.Manifest{Name: "x"},
		Kind: plugins.KindPlugin, Scope: plugins.ScopeProject, Dir: dir, Status: plugins.Active,
		Servers: map[string]plugins.MCPServer{"x": {Command: "x"}}}}}
	turn := NewTurn(nil)
	turn.Handle(chat.TraceEvent{Kind: chat.TracePlugins, Kit: k})
	if turn.loadout != nil {
		t.Fatal("an untraced call described its kit")
	}
}
