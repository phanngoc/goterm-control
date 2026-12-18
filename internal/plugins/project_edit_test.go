package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// enable/disable --project <subfolder> edits the bomclaw.json the loader reads
// for that folder, instead of adding one there that hides the parent's list.
func TestSetProjectPluginInSubfolderEditsTheFileInForce(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ProjectFile), []byte(`{"plugins": ["preview"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ProjectFileFor(sub); got != filepath.Join(root, ProjectFile) {
		t.Fatalf("ProjectFileFor(sub) = %s, want the parent's file", got)
	}

	if changed, err := SetProjectPlugin(sub, "publish", true); err != nil || !changed {
		t.Fatalf("enable publish in sub: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(filepath.Join(sub, ProjectFile)); !os.IsNotExist(err) {
		t.Fatalf("enable created %s/%s, which shadows the parent's list", sub, ProjectFile)
	}
	sc := scopeFor(sub, nil, new([]string))
	if sc.declared["preview"].Name == "" || sc.declared["publish"].Name == "" {
		t.Fatalf("after enable publish in sub: declared %v, want preview and publish", sc.order)
	}

	if changed, err := SetProjectPlugin(sub, "preview", false); err != nil || !changed {
		t.Fatalf("disable preview in sub: changed=%v err=%v — preview is on there, so this must change something", changed, err)
	}
	sc = scopeFor(sub, nil, new([]string))
	if sc.declared["preview"].Name != "" {
		t.Fatalf("preview still declared for sub after disable: %v", sc.order)
	}

	// A folder with no bomclaw.json above it still gets its own.
	lone := t.TempDir()
	if changed, err := SetProjectPlugin(lone, "preview", true); err != nil || !changed {
		t.Fatalf("enable in a folder with no file: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(filepath.Join(lone, ProjectFile)); err != nil {
		t.Fatalf("no %s created in %s: %v", ProjectFile, lone, err)
	}
}

// A plugin is in every turn or pinned to some projects, never both: whoever
// sets one — the CLI's `scope --global`, the hub's pin — undoes the other,
// so the flag on and off read the agent's choice the same way (review #388 I1).
func TestGlobalAndPinAreExclusive(t *testing.T) {
	var st State
	st.SetGlobal("film-kit", true)
	st.SetOnly("film-kit", []string{"/p/trading"})
	if st.global("film-kit") || len(st.Only["film-kit"]) != 1 {
		t.Fatalf("pin did not take the global mark off: global=%v only=%v", st.Global, st.Only)
	}
	st.SetGlobal("film-kit", true)
	if !st.global("film-kit") || st.Only != nil {
		t.Fatalf("global did not unpin: global=%v only=%v", st.Global, st.Only)
	}
	st.SetOnly("film-kit", nil) // the hub's "global (mọi nơi)" also calls SetGlobal
	if !st.global("film-kit") {
		t.Fatalf("unpinning dropped the global mark: %v", st.Global)
	}
}

// A state file edited by hand may carry both; the pin wins, flag on as off.
func TestPinBeatsAHandEditedGlobalMark(t *testing.T) {
	f := newScopeFixture(t)
	st, err := LoadState(f.agent)
	if err != nil {
		t.Fatal(err)
	}
	st.Global = append(st.Global, "film-kit") // pinned to trading by the fixture
	if err := st.Save(f.agent); err != nil {
		t.Fatal(err)
	}
	if p := mustFind(t, Load(f.agent, f.outside, ProjectScoped(true)), "film-kit"); p.Status != Available {
		t.Errorf("flag on, outside its project: %s %v, want available", p.Status, p.Reasons)
	}
	if p := mustFind(t, Load(f.agent, f.outside), "film-kit"); p.Status != Elsewhere {
		t.Errorf("flag off, outside its project: %s, want elsewhere", p.Status)
	}
	if p := mustFind(t, Load(f.agent, f.project, ProjectScoped(true)), "film-kit"); p.Status != Active {
		t.Errorf("flag on, in its project: %s %v", p.Status, p.Reasons)
	}
}

// Entries are kept as written: json.Marshal would escape the "&" of a git URL
// the next time any plugin is turned on (review #388 M2).
func TestSetProjectPluginKeepsEntriesAsWritten(t *testing.T) {
	dir := t.TempDir()
	src := `{"name":"ext-kit","source":"https://git.example/kits.git?a=1&b=<2>"}`
	if err := os.WriteFile(filepath.Join(dir, ProjectFile), []byte(`{"plugins": [`+src+`]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, err := SetProjectPlugin(dir, "preview", true); err != nil || !changed {
		t.Fatalf("enable: changed=%v err=%v", changed, err)
	}
	got := read(t, filepath.Join(dir, ProjectFile))
	if !strings.Contains(got, "a=1&b=<2>") || strings.Contains(got, `\u0026`) {
		t.Fatalf("the source was rewritten:\n%s", got)
	}
	list, err := ProjectPlugins(dir)
	if err != nil || len(list) != 2 || list[0].Source != "https://git.example/kits.git?a=1&b=<2>" || list[1].Name != "preview" {
		t.Fatalf("plugins = %+v, %v", list, err)
	}
}

// The flag is the kit's to say. A gateway started from inside a scoped turn
// inherits ScopedEnv=1; its own turns must not read it, and the caller's
// slice is left as it was.
func TestApplyEnvOwnsTheScopedFlag(t *testing.T) {
	f := newScopeFixture(t)
	in := []string{"A=1", ScopedEnv + "=1", "B=2"}
	before := slices.Clone(in)
	count := func(env []string) (n int) {
		for _, kv := range env {
			if strings.HasPrefix(kv, ScopedEnv+"=") {
				n++
			}
		}
		return n
	}
	off := Load(f.agent, f.project).ApplyEnv(in)
	if count(off) != 0 || !slices.Contains(off, "A=1") || !slices.Contains(off, "B=2") {
		t.Errorf("flag off: %v", off)
	}
	if !slices.Equal(in, before) {
		t.Errorf("the caller's env was changed: %v", in)
	}
	on := Load(f.agent, f.project, ProjectScoped(true)).ApplyEnv(in)
	if count(on) != 1 || !slices.Contains(on, ScopedEnv+"=1") {
		t.Errorf("flag on: %v", on)
	}
}

// The library line's command works when pasted: a folder with a space is
// quoted, a room id is left as it is.
func TestLibraryLineQuotesAFolder(t *testing.T) {
	k := &Kit{Scoped: true, Plugins: []*Plugin{{Manifest: Manifest{Name: "publish"}, Status: Available}}}
	cases := map[string]string{
		"ch_trading":           "--project ch_trading`",
		"/Users/a/plain-dir.x": "--project /Users/a/plain-dir.x`",
		"/Users/a/my project":  "--project " + shellQuote("/Users/a/my project") + "`",
		"/Users/a/it's":        "--project " + shellQuote("/Users/a/it's") + "`",
	}
	if runtime.GOOS != "windows" {
		cases["/Users/a/it's"] = `--project '/Users/a/it'\''s'` + "`"
	} else {
		cases[`C:\Users\a\plain`] = "--project " + `C:\Users\a\plain` + "`"
	}
	for ref, want := range cases {
		k.Project = ref
		if got := k.libraryLine(); !strings.Contains(got, want) {
			t.Errorf("%q: %q lacks %q", ref, got, want)
		}
	}
}
