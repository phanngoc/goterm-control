package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withTrust installs a lookup answering for the given project folders, as
// the shared database would: a folder inside one is in that project.
func withTrust(t *testing.T, projects map[string]*ProjectTrust) {
	t.Helper()
	SetTrustLookup(func(dir string) (*ProjectTrust, error) {
		for root, pt := range projects {
			if dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)) {
				return pt, nil
			}
		}
		return nil, nil
	})
	t.Cleanup(func() { SetTrustLookup(nil) })
}

// gameStudio lays out a project the way ch_arcade is: the plugin lives in a
// vendored repo and the project's .agents/plugins links to it.
func gameStudio(t *testing.T, project string) string {
	t.Helper()
	real := plugin(t, filepath.Join(project, "platform", ProjectDir), "game-studio", `
name: game-studio
description: Make browser games.
mcp:
  arcade: {command: "${plugin_dir}/bin/arcade", args: [mcp]}
`)
	writeFile(t, filepath.Join(real, "bin", cmdFile("arcade")), "#!/bin/sh\nexec node arcade.js \"$@\"\n", 0o755)
	skill(t, filepath.Join(real, "skills"), "game-build", "Use when building a game.")
	if err := os.MkdirAll(filepath.Join(project, ProjectDir), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(project, ProjectDir, "game-studio")
	if err := os.Symlink(filepath.Join("..", "..", "platform", ProjectDir, "game-studio"), link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	return link
}

func trustedHere(t *testing.T, k *Kit, name string) bool {
	t.Helper()
	p := mustFind(t, k, name)
	if p.Status != Active {
		t.Fatalf("%s is %s: %v", name, p.Status, p.Reasons)
	}
	_, mcp := k.Servers["arcade"]
	if p.Untrusted == mcp {
		t.Fatalf("%s untrusted=%v but MCP arcade in kit=%v", name, p.Untrusted, mcp)
	}
	return !p.Untrusted
}

// One trust for the project reaches every agent working in it — the fault
// that left bomclaw2 and bomclaw3 with game-studio's skill and no MCP.
func TestProjectTrustReachesEveryAgent(t *testing.T) {
	project := t.TempDir()
	link := gameStudio(t, project)
	agents := []string{t.TempDir(), t.TempDir(), t.TempDir()}

	for _, ws := range agents {
		if trustedHere(t, Load(ws, project), "game-studio") {
			t.Fatal("trusted before anybody trusted it")
		}
	}
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_arcade",
		Plugins: map[string]string{"game-studio": mustFingerprint(t, link)}}})
	for i, ws := range agents {
		k := Load(ws, project)
		if !trustedHere(t, k, "game-studio") {
			t.Fatalf("agent %d: game-studio still untrusted after the project trusted it", i+1)
		}
		p := k.Find("game-studio")
		if p.TrustedBy != TrustedByProject || p.TrustProject != "ch_arcade" || p.Fingerprint == "" {
			t.Errorf("agent %d: trusted_by=%q project=%q fingerprint=%q", i+1, p.TrustedBy, p.TrustProject, p.Fingerprint)
		}
		if len(k.Path) != 1 {
			t.Errorf("agent %d: bin/ not on PATH: %v", i+1, k.Path)
		}
	}
}

// One byte changed in bin/ is different code: untrusted until trusted again.
func TestProjectTrustLostWhenBinChanges(t *testing.T) {
	project, agent := t.TempDir(), t.TempDir()
	link := gameStudio(t, project)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_arcade",
		Plugins: map[string]string{"game-studio": mustFingerprint(t, link)}}})
	if !trustedHere(t, Load(agent, project), "game-studio") {
		t.Fatal("not trusted to begin with")
	}

	bin := filepath.Join(link, "bin", cmdFile("arcade"))
	body, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	changed := append([]byte{}, body...)
	changed[len(changed)-2] ^= 0x01 // one byte
	rewrite(t, bin, string(changed))

	k := Load(agent, project)
	if trustedHere(t, k, "game-studio") {
		t.Fatal("game-studio kept its trust after a byte of bin/ changed")
	}
	p := k.Find("game-studio")
	if !p.TrustStale || p.TrustedBy != "" || len(k.Path) != 0 {
		t.Errorf("stale=%v trusted_by=%q path=%v", p.TrustStale, p.TrustedBy, k.Path)
	}
	if !strings.Contains(k.Prompt(), "game-build") {
		t.Error("an untrusted plugin lost its skills")
	}

	rewrite(t, bin, string(body))
	if !trustedHere(t, Load(agent, project), "game-studio") {
		t.Error("putting the byte back did not bring the trust back")
	}
}

// Trust is the project's, not the name's: the same plugin in another
// project stays untrusted — even for an agent whose own list names it.
func TestProjectTrustStaysInItsProject(t *testing.T) {
	arcade, other, agent := t.TempDir(), t.TempDir(), t.TempDir()
	link := gameStudio(t, arcade)
	gameStudio(t, other) // byte for byte the same plugin
	st := State{}
	st.SetTrusted("game-studio", true)
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	withTrust(t, map[string]*ProjectTrust{
		arcade: {Project: "ch_arcade", Plugins: map[string]string{"game-studio": mustFingerprint(t, link)}},
		other:  {Project: "ch_other", Plugins: map[string]string{}},
	})

	if !trustedHere(t, Load(agent, arcade), "game-studio") {
		t.Fatal("untrusted in the project that trusted it")
	}
	k := Load(agent, other)
	if trustedHere(t, k, "game-studio") {
		t.Fatal("trust in ch_arcade (or by name) reached the same plugin in ch_other")
	}
	if p := k.Find("game-studio"); p.TrustProject != "ch_other" || p.TrustStale {
		t.Errorf("project=%q stale=%v", p.TrustProject, p.TrustStale)
	}
}

// Without an answer about the project — outside every project, no database,
// a database that fails — trust is the agent's list by name, as before.
func TestProjectTrustFallsBackToTheAgentsList(t *testing.T) {
	project, agent, stranger := t.TempDir(), t.TempDir(), t.TempDir()
	gameStudio(t, project)
	st := State{}
	st.SetTrusted("game-studio", true)
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}

	SetTrustLookup(nil)
	if !trustedHere(t, Load(agent, project), "game-studio") || trustedHere(t, Load(stranger, project), "game-studio") {
		t.Fatal("with no lookup, trust is not the agent's list")
	}

	withTrust(t, map[string]*ProjectTrust{}) // the folder is in no project
	p := mustFind(t, Load(agent, project), "game-studio")
	if p.Untrusted || p.TrustedBy != TrustedByAgent || p.TrustProject != "" {
		t.Fatalf("outside a project: untrusted=%v by=%q project=%q", p.Untrusted, p.TrustedBy, p.TrustProject)
	}

	SetTrustLookup(func(string) (*ProjectTrust, error) { return nil, errors.New("database is locked") })
	k := Load(agent, project)
	if !trustedHere(t, k, "game-studio") {
		t.Fatal("a failing lookup took the agent's own trust away")
	}
	if !strings.Contains(strings.Join(k.Errors, "\n"), "database is locked") {
		t.Errorf("the failure is not reported: %v", k.Errors)
	}
	if trustedHere(t, Load(stranger, project), "game-studio") {
		t.Fatal("a failing lookup trusted a plugin nobody trusted")
	}
}

// A plugin the agent installed keeps the agent's trust inside a project,
// and a project can trust it too.
func TestInstalledPluginInAProject(t *testing.T) {
	project, agent := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(agent, Dir), "linter", "name: linter\nenv: {LINT: \"1\"}\n")
	writeFile(t, filepath.Join(dir, SourceFile), "url: https://example.com/linter.git\n", 0o644)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_x", Plugins: map[string]string{}}})

	p := mustFind(t, Load(agent, project), "linter")
	if p.Scope != ScopeInstalled || !p.Untrusted {
		t.Fatalf("scope=%s untrusted=%v", p.Scope, p.Untrusted)
	}
	st := State{}
	st.SetTrusted("linter", true)
	st.Save(agent)
	if p := mustFind(t, Load(agent, project), "linter"); p.Untrusted || p.TrustedBy != TrustedByAgent {
		t.Fatalf("the agent's trust in its installed plugin was dropped in a project: %+v", p)
	}
	st.SetTrusted("linter", false)
	st.Save(agent)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_x",
		Plugins: map[string]string{"linter": mustFingerprint(t, dir)}}})
	if p := mustFind(t, Load(agent, project), "linter"); p.Untrusted || p.TrustedBy != TrustedByProject {
		t.Fatalf("project trust in an installed plugin not applied: %+v", p)
	}
}

// A repo checked out in the agent's own workspace is the agent's: its
// plugins keep the agent's trust by name inside a project turn.
func TestAgentFolderRepoPluginKeepsAgentTrust(t *testing.T) {
	project, agent := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(agent, ProjectDir), "helper", "name: helper\nenv: {HELP: \"1\"}\n")
	st := State{}
	st.SetTrusted("helper", true)
	st.Save(agent)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_x", Plugins: map[string]string{}}})
	p := mustFind(t, Load(agent, project), "helper")
	if p.Scope != ScopeProject || p.Untrusted || p.TrustedBy != TrustedByAgent {
		t.Fatalf("scope=%s untrusted=%v by=%q (dir %s)", p.Scope, p.Untrusted, p.TrustedBy, dir)
	}
	// The same plugin in the project's own folder is the project's to trust.
	plugin(t, filepath.Join(project, ProjectDir), "helper", "name: helper\nenv: {HELP: \"1\"}\n")
	if p := mustFind(t, Load(agent, project), "helper"); !p.Untrusted {
		t.Fatalf("the project's own copy was trusted by the agent's list: %+v", p)
	}
}

// TrustStale means "the project trusted this project's plugin, and its code
// moved" — the room is told so. A plugin from the agent's own folder that
// merely shares a name with something the project trusted is not that.
func TestTrustStaleOnlyForTheProjectsOwnPlugin(t *testing.T) {
	project, agent := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(agent, Dir), "linter", "name: linter\nenv: {LINT: \"1\"}\n")
	writeFile(t, filepath.Join(dir, SourceFile), "url: https://example.com/linter.git\n", 0o644)
	st := State{}
	st.SetTrusted("linter", true)
	st.Save(agent)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_x",
		Plugins: map[string]string{"linter": "sha256:another-copy"}}})
	if p := mustFind(t, Load(agent, project), "linter"); p.TrustStale || p.Untrusted || p.TrustedBy != TrustedByAgent {
		t.Fatalf("installed plugin: stale=%v untrusted=%v by=%q", p.TrustStale, p.Untrusted, p.TrustedBy)
	}

	link := gameStudio(t, project)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_x",
		Plugins: map[string]string{"game-studio": "sha256:older"}}})
	if p := mustFind(t, Load(agent, project), "game-studio"); !p.TrustStale || !p.Untrusted {
		t.Fatalf("project plugin %s: stale=%v untrusted=%v", link, p.TrustStale, p.Untrusted)
	}
}

// A trust the code moved away from says why, in words a person reads, and
// is handed to the listener — once per load, only while the project's record
// does not already cover that code, never from a Quiet load.
func TestStaleTrustReasonAndListener(t *testing.T) {
	project, agent := t.TempDir(), t.TempDir()
	link := gameStudio(t, project)
	trustedAt := time.Date(2026, 12, 18, 9, 30, 0, 0, time.Local)
	pt := &ProjectTrust{Project: "ch_arcade",
		Plugins: map[string]string{"game-studio": mustFingerprint(t, link)},
		About:   map[string]TrustRecord{"game-studio": {By: "ngocp", At: trustedAt}}}
	withTrust(t, map[string]*ProjectTrust{project: pt})
	var heard []StaleTrust
	SetStaleTrustListener(func(s StaleTrust) { heard = append(heard, s) })
	t.Cleanup(func() { SetStaleTrustListener(nil) })

	if p := Load(agent, project).Find("game-studio"); p.Untrusted || p.UntrustedReason != "" || len(heard) != 0 {
		t.Fatalf("trusted code: untrusted=%v reason=%q heard=%d", p.Untrusted, p.UntrustedReason, len(heard))
	}

	bin := filepath.Join(link, "bin", cmdFile("arcade"))
	rewrite(t, bin, "#!/bin/sh\nexec node arcade-v2.js \"$@\"\n")
	k := Load(agent, project)
	p := k.Find("game-studio")
	want := "code đổi từ lần trust 18/12/2026 (ngocp) — cần trust lại"
	if !p.Untrusted || p.UntrustedReason != want {
		t.Fatalf("untrusted=%v reason=%q, want %q", p.Untrusted, p.UntrustedReason, want)
	}
	if len(heard) != 1 {
		t.Fatalf("listener heard %d times, want 1", len(heard))
	}
	s := heard[0]
	if s.Project != "ch_arcade" || s.Plugin != "game-studio" || s.Trusted != pt.Plugins["game-studio"] ||
		s.Now != p.Fingerprint || s.Now == s.Trusted || s.Reason != want {
		t.Fatalf("event = %+v", s)
	}

	// Quiet: the caller is about to trust it again.
	Load(agent, project, Quiet())
	if len(heard) != 1 {
		t.Fatal("a Quiet load told the listener")
	}

	// The room has been told about this code: loads stay silent.
	pt.About["game-studio"] = TrustRecord{By: "ngocp", At: trustedAt, Notified: s.Now}
	for i := 0; i < 3; i++ {
		Load(agent, project)
	}
	if len(heard) != 1 {
		t.Fatalf("listener heard %d times after the room was told", len(heard))
	}
	// The code moves again: the room already knows to trust it again.
	rewrite(t, bin, "#!/bin/sh\nexec node arcade-v3.js \"$@\"\n")
	if p := Load(agent, project).Find("game-studio"); !p.Untrusted || len(heard) != 1 {
		t.Fatalf("second change: untrusted=%v heard=%d", p.Untrusted, len(heard))
	}
	// Trusted again at v3 (the record starts over), then changed: news.
	pt.Plugins["game-studio"] = mustFingerprint(t, link)
	pt.About["game-studio"] = TrustRecord{By: "ngocp", At: trustedAt}
	if p := Load(agent, project).Find("game-studio"); p.Untrusted || len(heard) != 1 {
		t.Fatalf("trusted again: untrusted=%v heard=%d", p.Untrusted, len(heard))
	}
	rewrite(t, bin, "#!/bin/sh\nexec node arcade-v4.js \"$@\"\n")
	Load(agent, project)
	if len(heard) != 2 || heard[1].Trusted != pt.Plugins["game-studio"] {
		t.Fatalf("change after a new trust: heard %d, %+v", len(heard), heard)
	}

	// Without the record's story the reason is vaguer, never missing.
	pt.About = nil
	if p := Load(agent, project, Quiet()).Find("game-studio"); p.UntrustedReason != "code đổi từ lần trust trước — cần trust lại" {
		t.Fatalf("reason without a record = %q", p.UntrustedReason)
	}
}

// A plugin the agent installed that shares its name with one the project
// trusted is other code, not changed code: it is not "stale", and the room
// hears nothing — least of all while the agent's own trust runs it.
func TestInstalledNamesakeIsNotStale(t *testing.T) {
	project, agent := t.TempDir(), t.TempDir()
	link := gameStudio(t, project)
	projectFP := mustFingerprint(t, link)
	os.RemoveAll(filepath.Join(project, ProjectDir)) // only the installed one is found
	dir := plugin(t, filepath.Join(agent, Dir), "game-studio", "name: game-studio\nenv: {OTHER: \"1\"}\n")
	writeFile(t, filepath.Join(dir, SourceFile), "url: https://example.com/game-studio.git\n", 0o644)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_arcade",
		Plugins: map[string]string{"game-studio": projectFP}}})
	var heard []StaleTrust
	SetStaleTrustListener(func(s StaleTrust) { heard = append(heard, s) })
	t.Cleanup(func() { SetStaleTrustListener(nil) })

	p := mustFind(t, Load(agent, project), "game-studio")
	if p.Scope != ScopeInstalled || !p.Untrusted || p.TrustStale || len(heard) != 0 {
		t.Fatalf("untrusted namesake: scope=%s untrusted=%v stale=%v heard=%d", p.Scope, p.Untrusted, p.TrustStale, len(heard))
	}
	st := State{}
	st.SetTrusted("game-studio", true)
	st.Save(agent)
	p = mustFind(t, Load(agent, project), "game-studio")
	if p.Untrusted || p.TrustedBy != TrustedByAgent || p.TrustStale || len(heard) != 0 {
		t.Fatalf("agent-trusted namesake: untrusted=%v by=%q stale=%v heard=%d", p.Untrusted, p.TrustedBy, p.TrustStale, len(heard))
	}
}
