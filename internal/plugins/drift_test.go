package plugins

import (
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/skills"
)

func driftPlugin(name string, untrusted bool, withServer bool) *Plugin {
	p := &Plugin{Manifest: Manifest{Name: name, Description: name + " things"}, Kind: KindPlugin, Status: Active,
		SkillList: []skills.Skill{{Name: name, Path: "/skills/" + name + "/SKILL.md"}}, Untrusted: untrusted}
	if withServer {
		p.Servers = map[string]MCPServer{name: {Command: "bomclaw", Args: []string{"mcp", name}}}
	}
	return p
}

func driftKit(ws string, ps ...*Plugin) *Kit { return &Kit{AgentWorkspace: ws, Plugins: ps} }

func TestChangedSinceNewConversationOrNoWorkspace(t *testing.T) {
	k := driftKit(t.TempDir(), driftPlugin("wiki", false, true))
	if n := k.ChangedSince(""); n != "" {
		t.Fatalf("a new conversation's prompt is written from this kit; got %q", n)
	}
	if n := driftKit("", driftPlugin("wiki", false, true)).ChangedSince("c1"); n != "" {
		t.Fatalf("no workspace, no record, no note; got %q", n)
	}
	var nilKit *Kit
	if n := nilKit.ChangedSince("c1"); n != "" {
		t.Fatalf("nil kit: %q", n)
	}
	nilKit.Remember("c1") // must not panic
}

func TestChangedSinceUnknownConversationGetsTheSetOnce(t *testing.T) {
	ws := t.TempDir()
	k := driftKit(ws, driftPlugin("wiki", false, true), driftPlugin("artifacts", false, false))
	n := k.ChangedSince("old")
	if !strings.Contains(n, "Plugins loaded in this turn: artifacts, wiki.") {
		t.Fatalf("a conversation begun before the record is told the set in full; got %q", n)
	}
	k.Remember("old")
	if n := k.ChangedSince("old"); n != "" {
		t.Fatalf("said once; got %q", n)
	}
}

func TestChangedSinceSaysWhatChanged(t *testing.T) {
	ws := t.TempDir()
	before := driftKit(ws, driftPlugin("connectors", false, true), driftPlugin("game-studio", true, true), driftPlugin("wiki", false, true))
	before.Remember("c1")
	if n := before.ChangedSince("c1"); n != "" {
		t.Fatalf("same kit, no note; got %q", n)
	}

	after := driftKit(ws, driftPlugin("game-studio", false, true), driftPlugin("publish", false, true), driftPlugin("wiki", false, true))
	n := after.ChangedSince("c1")
	for _, want := range []string{
		"out of date",
		"- now loaded: publish — publish things",
		"skill publish: read /skills/publish/SKILL.md",
		"brings: MCP publish",
		"- game-studio: its commands and MCP tools now run here",
		"- no longer loaded: connectors",
	} {
		if !strings.Contains(n, want) {
			t.Errorf("note lacks %q:\n%s", want, n)
		}
	}
	if strings.Contains(n, "wiki") {
		t.Errorf("an unchanged plugin is not mentioned:\n%s", n)
	}
	// Not remembered yet (the turn did not go through): said again.
	if again := after.ChangedSince("c1"); again != n {
		t.Fatalf("a note not delivered is said again; got %q", again)
	}
	after.Remember("c1")
	if n := after.ChangedSince("c1"); n != "" {
		t.Fatalf("delivered, then quiet; got %q", n)
	}

	// Trust withdrawn (code changed): its code is off, its skill stays.
	stale := driftKit(ws, driftPlugin("game-studio", true, true), driftPlugin("publish", false, true), driftPlugin("wiki", false, true))
	if n := stale.ChangedSince("c1"); !strings.Contains(n, "game-studio: its commands and MCP tools no longer run here") {
		t.Fatalf("trust withdrawn is said; got %q", n)
	}
	// Other conversations keep their own record.
	if n := before.ChangedSince("c2"); !strings.HasPrefix(n, "[system] Plugins loaded in this turn") {
		t.Fatalf("c2 has no record; got %q", n)
	}
}

func TestChangedSinceNewlyLoadedWithoutTrust(t *testing.T) {
	ws := t.TempDir()
	driftKit(ws, driftPlugin("wiki", false, true)).Remember("c1")
	n := driftKit(ws, driftPlugin("wiki", false, true), driftPlugin("arcade", true, true)).ChangedSince("c1")
	if !strings.Contains(n, "now loaded: arcade") || !strings.Contains(n, "do not run until it is trusted") || strings.Contains(n, "brings:") {
		t.Fatalf("an untrusted plugin brings its skill, not its code; got %q", n)
	}
}

func TestPruneTold(t *testing.T) {
	now := time.Now()
	m := map[string]toldEntry{
		"old":   {At: now.Add(-toldMaxAge - time.Hour)},
		"fresh": {At: now},
	}
	pruneTold(m, now)
	if _, ok := m["old"]; ok {
		t.Fatal("an entry past its age is dropped")
	}
	big := map[string]toldEntry{}
	for i := 0; i < toldMaxEntries+5; i++ {
		big[string(rune('a'+i%26))+time.Duration(i).String()] = toldEntry{At: now.Add(-time.Duration(i) * time.Minute)}
	}
	pruneTold(big, now)
	if len(big) != toldMaxEntries {
		t.Fatalf("capped at %d, got %d", toldMaxEntries, len(big))
	}
	if _, ok := big["a0s"]; !ok {
		t.Fatal("the most recent are kept")
	}
}
