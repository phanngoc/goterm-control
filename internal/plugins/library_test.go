package plugins

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// kitRepo is a git repository publishing the plugin "forge" in kits/forge —
// a skill, a command and an MCP server — tagged v1 (version 1.0.0) and v2
// (version 2.0.0). Returns its file:// URL and the commit of v1.
func kitRepo(t *testing.T) (string, string) {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	forge := filepath.Join(repo, "kits", "forge")
	manifest := func(version string) string {
		return "name: forge\nversion: " + version + "\ndescription: Forge things.\n" +
			"mcp:\n  forge: {command: \"${plugin_dir}/bin/forge\", args: [mcp]}\n"
	}
	writeFile(t, filepath.Join(forge, File), manifest("1.0.0"), 0o644)
	writeFile(t, filepath.Join(forge, "bin", cmdFile("forge")), "#!/bin/sh\necho forge\n", 0o755)
	skill(t, filepath.Join(forge, "skills"), "forging", "Use when forging.")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "v1")
	git(t, repo, "tag", "v1")
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(forge, File), manifest("2.0.0"), 0o644)
	git(t, repo, "commit", "-q", "-am", "v2")
	git(t, repo, "tag", "v2")
	return "file://" + filepath.ToSlash(repo), strings.TrimSpace(string(out))
}

// declare writes the project's bomclaw.json "plugins".
func declare(t *testing.T, project string, list ...any) {
	t.Helper()
	b, err := json.MarshalIndent(map[string]any{"plugins": list}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(project, ProjectFile), string(b)+"\n", 0o644)
}

func forgeAt(url, ref string) map[string]string {
	return map[string]string{"name": "forge", "source": url + "#kits/forge", "ref": ref}
}

func scopedWith(lib string) []LoadOption {
	return []LoadOption{ProjectScoped(true), Library(lib)}
}

func TestLibraryFolderAndSource(t *testing.T) {
	for _, c := range []struct{ name, ref, want string }{
		{"forge", "v1.2.0", "forge@v1.2.0"},
		{"forge", "", "forge@HEAD"},
		{"forge", "feature/x", "forge@feature%2Fx"},
	} {
		if got := LibraryFolder(c.name, c.ref); got != c.want {
			t.Errorf("LibraryFolder(%q, %q) = %q, want %q", c.name, c.ref, got, c.want)
		}
	}

	src, err := ParseSource("github:phanngoc/agent-plugins#remotion-video", "v1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if src.URL != "https://github.com/phanngoc/agent-plugins.git" || src.Path != "remotion-video" || src.Ref != "v1.2.0" {
		t.Errorf("github: source = %+v", src)
	}
	if src, err := ParseSource("https://example.com/kits.git", ""); err != nil || src.Path != "" {
		t.Errorf("a URL with no path: %+v %v", src, err)
	}
	for _, bad := range []struct{ source, ref string }{
		{"github:only-owner", ""},
		{"github:owner/repo/extra", ""},
		{"/Users/someone/plugins/forge", ""}, // a folder means nothing on the next machine
		{"forge", ""},
		{"github:owner/repo#../outside", ""},
		{"github:owner/repo", "-x"},
		{"github:owner/repo", "a..b"},
		{"github:owner/repo", "has space"},
	} {
		if _, err := ParseSource(bad.source, bad.ref); err == nil {
			t.Errorf("ParseSource(%q, %q) was accepted", bad.source, bad.ref)
		}
	}
}

// The task's acceptance, in a test: a project declares {name, source, ref};
// once installed, a scoped turn there has the plugin active — untrusted,
// since it brings code — from ~/.bomclaw/plugins/<name>@<ref>. The next
// install does not fetch again; a new ref is a new folder.
func TestDeclaredSourceInstallsOnceIntoTheLibrary(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, "v1"))

	// Before: pending, and the reason says how to install it.
	p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge")
	if p.Status != Pending || !strings.Contains(strings.Join(p.Reasons, ";"), "bomclaw plugins install --project") {
		t.Fatalf("before install: %s %v", p.Status, p.Reasons)
	}

	res, err := InstallDeclared(project, lib, LibraryOptions{})
	if err != nil || len(res) != 1 {
		t.Fatalf("InstallDeclared: %+v %v", res, err)
	}
	r := res[0]
	if r.Outcome != LibraryInstalled || r.Dir != filepath.Join(lib, "forge@v1") || len(r.Commit) != 40 || !r.NeedsTrust {
		t.Fatalf("install: %+v", r)
	}
	if st, err := os.Stat(r.Dir); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o755) {
		t.Errorf("the library folder is not readable by every agent: %v %v", st.Mode(), err)
	}

	k := Load(agent, project, scopedWith(lib)...)
	p = mustFind(t, k, "forge")
	if p.Status != Active || !p.Untrusted || p.Scope != ScopeInstalled || !p.Library || p.Version != "1.0.0" {
		t.Fatalf("after install: %s untrusted=%v scope=%s library=%v version=%s %v",
			p.Status, p.Untrusted, p.Scope, p.Library, p.Version, p.Reasons)
	}
	if _, ok := k.Servers["forge"]; ok {
		t.Error("an untrusted library plugin's MCP server reached the turn")
	}
	if len(p.SkillList) != 1 {
		t.Errorf("its skill does not apply: %v", p.SkillList)
	}

	// Again: there already, not fetched — the source is gone and it still says so.
	before, _ := os.ReadFile(filepath.Join(r.Dir, SourceFile))
	res, _ = InstallDeclared(project, lib, LibraryOptions{})
	if res[0].Outcome != LibraryPresent {
		t.Fatalf("second install: %+v", res[0])
	}
	if after, _ := os.ReadFile(filepath.Join(r.Dir, SourceFile)); string(after) != string(before) {
		t.Error("the second install fetched again")
	}

	// Another ref: another folder; the first stays for whoever is on it.
	declare(t, project, forgeAt(url, "v2"))
	res, _ = InstallDeclared(project, lib, LibraryOptions{})
	if res[0].Outcome != LibraryInstalled || res[0].Dir != filepath.Join(lib, "forge@v2") {
		t.Fatalf("v2: %+v", res[0])
	}
	if !isDir(filepath.Join(lib, "forge@v1")) {
		t.Error("installing v2 removed v1")
	}
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); p.Version != "2.0.0" || p.Dir != res[0].Dir {
		t.Errorf("the turn loads %s from %s, want 2.0.0 from forge@v2", p.Version, p.Dir)
	}
}

// A project pinned to a ref gets that ref or nothing — never another ref of
// the same name that happens to be there.
func TestDeclaredRefIsNotSwappedForAnother(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, "v1"))
	if res, _ := InstallDeclared(project, lib, LibraryOptions{}); res[0].Outcome != LibraryInstalled {
		t.Fatalf("%+v", res[0])
	}
	declare(t, project, forgeAt(url, "v2"))
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); p.Status != Pending || p.Library {
		t.Fatalf("declared v2, library has v1: %s library=%v %v", p.Status, p.Library, p.Reasons)
	}
}

func TestDeclaredCommitRef(t *testing.T) {
	url, commit := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, commit))
	res, _ := InstallDeclared(project, lib, LibraryOptions{})
	if res[0].Outcome != LibraryInstalled || res[0].Commit != commit {
		t.Fatalf("commit ref: %+v", res[0])
	}
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); p.Version != "1.0.0" || p.Status != Active {
		t.Errorf("commit ref loads %s %s", p.Version, p.Status)
	}
}

// What the library holds is the project's to trust: its trust row runs the
// code, the agent's trust list by name does not, and code that moved since
// the trust is stale, as a repo plugin's is.
func TestLibraryPluginRunsOnTheProjectsTrust(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, "v1"))
	res, _ := InstallDeclared(project, lib, LibraryOptions{})
	fp := mustFingerprint(t, res[0].Dir)

	// The agent trusts "forge" by name: not enough, inside a project.
	var st State
	st.SetTrusted("forge", true)
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	pt := &ProjectTrust{Project: "ch_kits", Plugins: map[string]string{}}
	withTrust(t, map[string]*ProjectTrust{project: pt})
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); !p.Untrusted {
		t.Fatalf("the agent's trust by name ran library code: trusted_by=%s", p.TrustedBy)
	}

	pt.Plugins["forge"] = fp
	k := Load(agent, project, scopedWith(lib)...)
	if p := mustFind(t, k, "forge"); p.Untrusted || p.TrustedBy != TrustedByProject {
		t.Fatalf("trusted by the project: untrusted=%v by=%s %v", p.Untrusted, p.TrustedBy, p.UntrustedReason)
	}
	if _, ok := k.Servers["forge"]; !ok {
		t.Error("the trusted plugin's MCP server did not reach the turn")
	}

	pt.Plugins["forge"] = "sha256:somethingelse"
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); !p.Untrusted || !p.TrustStale {
		t.Errorf("code moved since the trust: untrusted=%v stale=%v", p.Untrusted, p.TrustStale)
	}
}

// On a name, the project's repo and the agent's own copy beat the library
// (plan §3.3) — an agent that revised a plugin keeps its revision.
func TestLibraryLosesANameToTheAgentAndTheRepo(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, "v1"))
	InstallDeclared(project, lib, LibraryOptions{})

	mine := plugin(t, filepath.Join(agent, Dir), "forge", "description: my forge\n")
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); p.Library || p.Dir != mine {
		t.Fatalf("agent's copy: library=%v dir=%s", p.Library, p.Dir)
	}
	repo := plugin(t, filepath.Join(project, ProjectDir), "forge", "description: the repo's forge\n")
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); p.Library || p.Dir != repo {
		t.Fatalf("repo's copy: library=%v dir=%s", p.Library, p.Dir)
	}
}

// The agent's own copy of a name the project declares by source still wins
// over the library, but when it is not the declared source@ref the listing
// says so (review #388 M3): the agent runs something other than what the
// project asked for.
func TestAgentCopyOfAnotherSourceIsNoted(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, "v1"))
	InstallDeclared(project, lib, LibraryOptions{})

	note := func(what string) string {
		t.Helper()
		p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge")
		if p.Status != Active || p.Library {
			t.Fatalf("%s: %s library=%v %v", what, p.Status, p.Library, p.Reasons)
		}
		return p.SourceMismatch
	}

	// Written by hand: noted, and the way out does not delete it.
	plugin(t, filepath.Join(agent, Dir), "forge", "description: my forge\n")
	if n := note("hand-written"); !strings.Contains(n, "#kits/forge@v1") || !strings.Contains(n, SourceFile) ||
		strings.Contains(n, "uninstall") {
		t.Errorf("hand-written copy: %q", n)
	}

	// Fetched from the declared source at another ref: noted, uninstall is the way out.
	if _, err := Install(agent, Source{URL: url, Ref: "v2", Path: "kits/forge"}, InstallOptions{Replace: true}); err != nil {
		t.Fatal(err)
	}
	if n := note("another ref"); !strings.Contains(n, "@v2") || !strings.Contains(n, "plugins uninstall forge") {
		t.Errorf("copy at v2: %q", n)
	}

	// Fetched from exactly the declared source and ref: nothing to say.
	if _, err := Install(agent, Source{URL: url, Ref: "v1", Path: "kits/forge"}, InstallOptions{Replace: true}); err != nil {
		t.Fatal(err)
	}
	if n := note("the declared one"); n != "" {
		t.Errorf("the declared source@ref is noted: %q", n)
	}

	// The library's own copy, the repo's, and a load with the flag off: nothing.
	if err := Uninstall(agent, "forge"); err != nil {
		t.Fatal(err)
	}
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); !p.Library || p.SourceMismatch != "" {
		t.Errorf("library copy: library=%v note=%q", p.Library, p.SourceMismatch)
	}
	plugin(t, filepath.Join(agent, Dir), "forge", "description: my forge\n")
	if p := mustFind(t, Load(agent, project, Library(lib), ProjectScoped(false)), "forge"); p.SourceMismatch != "" {
		t.Errorf("flag off: %q", p.SourceMismatch)
	}
	plugin(t, filepath.Join(project, ProjectDir), "forge", "description: the repo's forge\n")
	if p := mustFind(t, Load(agent, project, scopedWith(lib)...), "forge"); p.SourceMismatch != "" {
		t.Errorf("repo's copy: %q", p.SourceMismatch)
	}
}

// The library folder of a declared name@ref that came from somewhere else
// is not the plugin the project asked for: not used, not replaced.
func TestLibraryConflictIsReportedNotReplaced(t *testing.T) {
	url, _ := kitRepo(t)
	other, _ := kitRepo(t)
	lib, agent, a, b := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, a, forgeAt(url, "v1"))
	InstallDeclared(a, lib, LibraryOptions{})
	before, _ := os.ReadFile(filepath.Join(lib, "forge@v1", SourceFile))

	declare(t, b, forgeAt(other, "v1"))
	res, _ := InstallDeclared(b, lib, LibraryOptions{})
	if res[0].Outcome != LibraryConflict || !strings.Contains(res[0].Error, "is installed from") {
		t.Fatalf("conflict: %+v", res[0])
	}
	if after, _ := os.ReadFile(filepath.Join(lib, "forge@v1", SourceFile)); string(after) != string(before) {
		t.Error("the conflict replaced another project's plugin")
	}
	p := mustFind(t, Load(agent, b, scopedWith(lib)...), "forge")
	if p.Status != Pending || !strings.Contains(strings.Join(p.Reasons, ";"), "nguồn khác") {
		t.Fatalf("conflict in the turn: %s %v", p.Status, p.Reasons)
	}
	if p := mustFind(t, Load(agent, a, scopedWith(lib)...), "forge"); p.Status != Active {
		t.Errorf("the project that installed it lost it: %s %v", p.Status, p.Reasons)
	}
}

// What the library holds and the project does not declare is listed as
// available — the turn knows it is there — and a name declared without a
// source takes the library's copy installed last.
func TestLibraryUndeclaredIsAvailable(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, a, b := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, a, forgeAt(url, "v1"))
	InstallDeclared(a, lib, LibraryOptions{})
	time.Sleep(1100 * time.Millisecond) // InstalledAt is to the second
	declare(t, a, forgeAt(url, "v2"))
	InstallDeclared(a, lib, LibraryOptions{})

	declare(t, b, "preview")
	k := Load(agent, b, scopedWith(lib)...)
	if p := mustFind(t, k, "forge"); p.Status != Available {
		t.Fatalf("undeclared library plugin: %s %v", p.Status, p.Reasons)
	}
	if !strings.Contains(k.Prompt(), "forge") {
		t.Error("the prompt's library line does not name it")
	}
	declare(t, b, "forge")
	if p := mustFind(t, Load(agent, b, scopedWith(lib)...), "forge"); p.Status != Active || p.Version != "2.0.0" {
		t.Errorf("declared by name: %s %s, want the v2 installed last", p.Status, p.Version)
	}
}

// With the flag off the library is not read: the golden of the loader as it
// was holds with a library full of plugins, the fixture's own names included.
func TestFlagOffIgnoresTheLibrary(t *testing.T) {
	f := newScopeFixture(t)
	lib := t.TempDir()
	for _, folder := range []string{"ext-kit@v1.2.0", "preview@HEAD", "lib-only@HEAD"} {
		name, _, _ := strings.Cut(folder, "@")
		dir := plugin(t, lib, folder, "name: "+name+"\ndescription: from the library\nmcp:\n  "+name+": {command: x}\n")
		writeFile(t, filepath.Join(dir, SourceFile), "url: https://github.com/someone/kits.git\npath: "+name+"\n", 0o644)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "flag-off.golden"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(string(raw), "\r\n", "\n") // a Windows checkout's CRLF
	if got := f.flagOffTurns(Library(lib)); got != want {
		t.Errorf("flag off reads the library.\n--- got\n%s\n--- want\n%s", got, want)
	}
	SetLibraryDir(lib)
	t.Cleanup(func() { SetLibraryDir("") })
	if got := f.flagOffTurns(); got != want {
		t.Errorf("flag off reads the process's library.\n--- got\n%s", got)
	}
}

// A scoped turn that meets a declared source the library lacks asks the
// listener for it, and goes on: once per load, not when Quiet, not when no
// library is set, not once it is there.
func TestLibraryListenerIsAskedForWhatIsMissing(t *testing.T) {
	url, _ := kitRepo(t)
	lib, agent, project := t.TempDir(), t.TempDir(), t.TempDir()
	declare(t, project, forgeAt(url, "v1"), "ghost")
	var got []LibraryRequest
	SetLibraryListener(func(r LibraryRequest) { got = append(got, r) })
	t.Cleanup(func() { SetLibraryListener(nil) })

	Load(agent, project, scopedWith(lib)...)
	if len(got) != 1 || got[0].Plugin.Name != "forge" || got[0].Library != lib || got[0].Project != project {
		t.Fatalf("requests: %+v", got)
	}
	Load(agent, project, append(scopedWith(lib), Quiet())...)
	Load(agent, project, ProjectScoped(true), Library(""))
	Load(agent, project) // flag off
	if len(got) != 1 {
		t.Fatalf("asked again: %+v", got)
	}
	InstallDeclared(project, lib, LibraryOptions{})
	Load(agent, project, scopedWith(lib)...)
	if len(got) != 1 {
		t.Fatalf("asked for what is installed: %+v", got)
	}
}

// A fetch no person asked for is anonymous: https only, and git without the
// user's configuration.
func TestAnonymousInstallTakesOnlyHTTPS(t *testing.T) {
	url, _ := kitRepo(t)
	lib := t.TempDir()
	r := InstallToLibrary(lib, ProjectPlugin{Name: "forge", Source: url + "#kits/forge", Ref: "v1"}, LibraryOptions{Anonymous: true})
	if r.Outcome != LibraryFailed || !strings.Contains(r.Error, "without a person") {
		t.Fatalf("file:// fetched anonymously: %+v", r)
	}
	for _, src := range []string{"git@github.com:owner/repo.git", "ssh://git@github.com/owner/repo.git"} {
		r := InstallToLibrary(lib, ProjectPlugin{Name: "forge", Source: src}, LibraryOptions{Anonymous: true})
		if r.Outcome != LibraryFailed || !strings.Contains(r.Error, "without a person") {
			t.Errorf("%s fetched anonymously: %+v", src, r)
		}
	}

	// The anonymous path itself, against a repository on disk.
	saved := anonymousSchemes
	anonymousSchemes = []string{"file://"}
	t.Cleanup(func() { anonymousSchemes = saved })
	t.Setenv("GIT_CONFIG_PARAMETERS", "") // nothing of the test's own git setup
	r = InstallToLibrary(lib, ProjectPlugin{Name: "forge", Source: url + "#kits/forge", Ref: "v1"}, LibraryOptions{Anonymous: true})
	if r.Outcome != LibraryInstalled {
		t.Fatalf("anonymous fetch: %+v", r)
	}
}

func TestLibraryLockLetsOneFetch(t *testing.T) {
	lib := t.TempDir()
	unlock, err := lockLibraryFolder(lib, "forge@v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockLibraryFolder(lib, "forge@v1"); err != errLibraryBusy {
		t.Fatalf("second lock: %v", err)
	}
	r := InstallToLibrary(lib, ProjectPlugin{Name: "forge", Source: "https://example.invalid/kits.git", Ref: "v1"}, LibraryOptions{})
	if r.Outcome != LibraryBusy {
		t.Fatalf("install under another's lock: %+v", r)
	}
	unlock()
	if _, err := os.Stat(filepath.Join(lib, ".forge@v1.lock")); !os.IsNotExist(err) {
		t.Fatalf("unlock left the lock: %v", err)
	}

	// A lock left by a process that died is taken after a while.
	writeFile(t, filepath.Join(lib, ".forge@v2.lock"), "1 then\n", 0o644)
	old := time.Now().Add(-libraryLockStale - time.Minute)
	os.Chtimes(filepath.Join(lib, ".forge@v2.lock"), old, old)
	unlock, err = lockLibraryFolder(lib, "forge@v2")
	if err != nil {
		t.Fatalf("stale lock not taken: %v", err)
	}
	unlock()
	// The lock and a half-done stage never look like plugins.
	writeFile(t, filepath.Join(lib, ".forge@v3.lock"), "", 0o644)
	plugin(t, lib, ".install-forge-123", "name: forge\n")
	var errs []string
	if got := readLibrary(lib, &errs); len(got) != 0 || len(errs) != 0 {
		t.Errorf("readLibrary saw %+v %v", got, errs)
	}
}

func TestInstallDeclaredNameOnlyAndNoFile(t *testing.T) {
	lib, project := t.TempDir(), t.TempDir()
	if res, err := InstallDeclared(project, lib, LibraryOptions{}); err != nil || len(res) != 0 {
		t.Fatalf("no bomclaw.json: %+v %v", res, err)
	}
	declare(t, project, "preview", map[string]string{"name": "bad", "source": "/some/folder"})
	res, err := InstallDeclared(project, lib, LibraryOptions{})
	if err != nil || len(res) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if res[0].Outcome != LibraryNoSource || res[1].Outcome != LibraryFailed {
		t.Errorf("outcomes: %+v", res)
	}
	k := Load(t.TempDir(), project, scopedWith(lib)...)
	if p := mustFind(t, k, "bad"); p.Status != Pending || !strings.Contains(strings.Join(p.Reasons, ";"), "không dùng được") {
		t.Errorf("a bad source in the turn: %s %v", p.Status, p.Reasons)
	}
}
