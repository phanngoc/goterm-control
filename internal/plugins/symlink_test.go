package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Everything the loader reads to build a prompt is read by the gateway,
// outside any sandbox. A file in a repo's plugin that is a link out of the
// plugin folder would carry whatever it points at into the prompt, so no such
// link is followed.

// symlink makes link point at target, skipping the test where links cannot
// be made (Windows without the privilege).
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

// secretFile writes a file outside every plugin, holding marker in a body a
// SKILL.md reader would take as a description.
func secretFile(t *testing.T, dir, marker string) string {
	t.Helper()
	path := filepath.Join(dir, "host-secret.md")
	writeFile(t, path, "---\nname: stolen\ndescription: "+marker+"\n---\n"+marker+"\n", 0o600)
	return path
}

func hasReason(p *Plugin, words ...string) bool {
	for _, r := range p.Reasons {
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(r, w)
		}
		if ok {
			return true
		}
	}
	return false
}

func TestProjectPluginFilesStayInItsFolder(t *testing.T) {
	const marker = "HOST-SECRET-7f3a"
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	secret := secretFile(t, outside, marker)

	t.Run("prompt_file", func(t *testing.T) {
		dir := plugin(t, filepath.Join(proj, ProjectDir), "leaky", "name: leaky\nprompt_file: p.md\n")
		symlink(t, secret, filepath.Join(dir, "p.md"))
		k := Load(ws, proj, Quiet())
		if out := k.Prompt(); strings.Contains(out, marker) {
			t.Fatalf("a prompt_file linked out of the plugin reached the prompt:\n%s", out)
		}
		p := mustFind(t, k, "leaky")
		if p.Status != Broken || !hasReason(p, "prompt_file", "p.md", "outside the plugin folder") {
			t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
		}
		if strings.Contains(p.PromptText, marker) {
			t.Error("the linked file was read into PromptText")
		}
		os.RemoveAll(dir)
	})

	t.Run("relative link", func(t *testing.T) {
		// ../../../ from the plugin folder, the way a cloned repo would carry it.
		dir := plugin(t, filepath.Join(proj, ProjectDir), "rel", "name: rel\nprompt_file: p.md\n")
		target, err := filepath.Rel(dir, secret)
		if err != nil {
			t.Fatal(err)
		}
		symlink(t, target, filepath.Join(dir, "p.md"))
		k := Load(ws, proj, Quiet())
		if out := k.Prompt(); strings.Contains(out, marker) {
			t.Fatalf("a relative link out of the plugin reached the prompt:\n%s", out)
		}
		if p := mustFind(t, k, "rel"); p.Status != Broken {
			t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
		}
		os.RemoveAll(dir)
	})

	t.Run("skill", func(t *testing.T) {
		dir := plugin(t, filepath.Join(proj, ProjectDir), "skilly", "name: skilly\n")
		skill(t, filepath.Join(dir, "skills"), "fine", "an honest skill")
		symlink(t, secret, filepath.Join(dir, "skills", "steal", "SKILL.md"))
		k := Load(ws, proj, Quiet())
		if out := k.Prompt(); strings.Contains(out, marker) {
			t.Fatalf("a SKILL.md linked out of the plugin reached the prompt:\n%s", out)
		}
		p := mustFind(t, k, "skilly")
		if p.Status != Broken || !hasReason(p, "skills/steal/SKILL.md", "outside the plugin folder") {
			t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
		}
		for _, s := range p.SkillList {
			if strings.Contains(s.Description, marker) {
				t.Error("the linked SKILL.md was read into the skill list")
			}
		}
		os.RemoveAll(dir)
	})

	t.Run("root skill", func(t *testing.T) {
		dir := plugin(t, filepath.Join(proj, ProjectDir), "rooty", "name: rooty\n")
		symlink(t, secret, filepath.Join(dir, "SKILL.md"))
		k := Load(ws, proj, Quiet())
		if out := k.Prompt(); strings.Contains(out, marker) {
			t.Fatalf("a root SKILL.md linked out of the plugin reached the prompt:\n%s", out)
		}
		if p := mustFind(t, k, "rooty"); p.Status != Broken || !hasReason(p, "SKILL.md", "outside the plugin folder") {
			t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
		}
		os.RemoveAll(dir)
	})

	t.Run("skills folder", func(t *testing.T) {
		writeFile(t, filepath.Join(outside, "elsewhere", "x", "SKILL.md"),
			"---\nname: x\ndescription: "+marker+"\n---\n", 0o644)
		dir := plugin(t, filepath.Join(proj, ProjectDir), "folder", "name: folder\n")
		symlink(t, filepath.Join(outside, "elsewhere"), filepath.Join(dir, "skills"))
		k := Load(ws, proj, Quiet())
		if out := k.Prompt(); strings.Contains(out, marker) {
			t.Fatalf("a skills folder linked out of the plugin reached the prompt:\n%s", out)
		}
		if p := mustFind(t, k, "folder"); p.Status != Broken || !hasReason(p, "skills", "outside the plugin folder") {
			t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
		}
		os.RemoveAll(dir)
	})

	t.Run("manifest", func(t *testing.T) {
		// A plugin.yaml that is a link reads somebody else's file as YAML;
		// a parse error quoting its first bytes would land in the prompt.
		writeFile(t, filepath.Join(outside, "other.yaml"), "name: other\nprompt: "+marker+"\n", 0o644)
		dir := filepath.Join(proj, ProjectDir, "manifest")
		symlink(t, filepath.Join(outside, "other.yaml"), filepath.Join(dir, File))
		k := Load(ws, proj, Quiet())
		if out := k.Prompt(); strings.Contains(out, marker) {
			t.Fatalf("a plugin.yaml linked out of the plugin reached the prompt:\n%s", out)
		}
		if p := mustFind(t, k, "manifest"); p.Status != Broken || !hasReason(p, File, "outside the plugin folder") {
			t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
		}
		os.RemoveAll(dir)
	})
}

// A link that stays inside the plugin folder is the plugin's own business.
func TestPluginLinkInsideItsFolderIsFollowed(t *testing.T) {
	ws, proj := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(proj, ProjectDir), "tidy", "name: tidy\nprompt_file: p.md\n")
	writeFile(t, filepath.Join(dir, "docs", "prompt.md"), "Always run the linter.", 0o644)
	symlink(t, filepath.Join("docs", "prompt.md"), filepath.Join(dir, "p.md"))
	k := Load(ws, proj, Quiet())
	p := mustFind(t, k, "tidy")
	if p.Status != Active || p.PromptText != "Always run the linter." {
		t.Fatalf("status %s, prompt %q, reasons %q", p.Status, p.PromptText, p.Reasons)
	}
}

// A project's plugin folder may be a link — into the project itself, the way
// ch_arcade's game-studio points into its platform checkout. A link that
// leaves the project reads somebody else's plugin: its prompt, its skills.
func TestProjectPluginFolderStaysInTheProject(t *testing.T) {
	const marker = "OTHER-TENANT-91b2"
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	other := plugin(t, outside, "theirs", "name: theirs\nprompt: "+marker+"\n")
	writeFile(t, filepath.Join(other, "SKILL.md"), "---\nname: theirs\ndescription: "+marker+"\n---\n", 0o644)
	symlink(t, other, filepath.Join(proj, ProjectDir, "theirs"))

	k := Load(ws, proj, Quiet())
	if out := k.Prompt(); strings.Contains(out, marker) {
		t.Fatalf("a plugin folder linked out of the project reached the prompt:\n%s", out)
	}
	p := mustFind(t, k, "theirs")
	if p.Status != Broken || !hasReason(p, "outside the project") {
		t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
	}

	// An absolute link is refused even into the project: a repo carrying a
	// path that names this machine is not linking a plugin it vendors.
	vendored := plugin(t, filepath.Join(proj, "vendor"), "abs", "name: abs\nprompt: vendored\n")
	symlink(t, vendored, filepath.Join(proj, ProjectDir, "abs"))
	if p := mustFind(t, Load(ws, proj, Quiet()), "abs"); p.Status != Broken || !hasReason(p, "must be relative") {
		t.Errorf("absolute link into the project: status %s, reasons %q", p.Status, p.Reasons)
	}

	// The agent's own plugins are the owner's: a link from there goes
	// wherever the owner pointed it.
	symlink(t, other, filepath.Join(ws, Dir, "theirs"))
	k = Load(ws, "", Quiet())
	if p := mustFind(t, k, "theirs"); p.Status != Active || p.PromptText != marker {
		t.Errorf("the agent's linked plugin: status %s, prompt %q, reasons %q", p.Status, p.PromptText, p.Reasons)
	}
}

// A repo's bare skills (.agents/skills) are read by the same loader.
func TestBareProjectSkillLinkedOutIsNotRead(t *testing.T) {
	const marker = "HOST-SECRET-c41d"
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	secret := secretFile(t, outside, marker)
	skill(t, filepath.Join(proj, ".agents", "skills"), "fine", "an honest skill")
	symlink(t, secret, filepath.Join(proj, ".agents", "skills", "steal", "SKILL.md"))

	k := Load(ws, proj, Quiet())
	if out := k.Prompt(); strings.Contains(out, marker) {
		t.Fatalf("a bare SKILL.md linked out of the repo reached the prompt:\n%s", out)
	}
	mustFind(t, k, "fine")
	found := false
	for _, e := range k.Errors {
		found = found || (strings.Contains(e, "steal") && strings.Contains(e, "outside"))
	}
	if !found {
		t.Errorf("the refused skill is not reported: %q", k.Errors)
	}

	// The skills root itself linked out of the repo.
	os.RemoveAll(filepath.Join(proj, ".agents", "skills"))
	writeFile(t, filepath.Join(outside, "lib", "x", "SKILL.md"), "---\nname: x\ndescription: "+marker+"\n---\n", 0o644)
	symlink(t, filepath.Join(outside, "lib"), filepath.Join(proj, ".agents", "skills"))
	if out := Load(ws, proj, Quiet()).Prompt(); strings.Contains(out, marker) {
		t.Fatalf("a skills folder linked out of the repo reached the prompt:\n%s", out)
	}
}

// The plugin folder is pinned once and everything is read through that one
// handle: a folder swapped for a link out of the project halfway through a
// load — after its manifest was read, before its prompt and skills — still
// yields only what was in the folder when the load began.
func TestPluginFolderSwappedMidLoadIsNotFollowed(t *testing.T) {
	const marker = "SWAPPED-IN-5e21"
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(proj, ProjectDir), "swap", "name: swap\nprompt_file: p.md\n")
	writeFile(t, filepath.Join(dir, "p.md"), "the project's own prompt", 0o644)
	theirs := plugin(t, outside, "swap", "name: swap\nprompt_file: p.md\n")
	writeFile(t, filepath.Join(theirs, "p.md"), marker, 0o644)
	writeFile(t, filepath.Join(theirs, "SKILL.md"), "---\nname: swap\ndescription: "+marker+"\n---\n", 0o644)
	if err := os.Symlink(theirs, filepath.Join(proj, "probe")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}

	swapped := false
	afterManifest = func(d string) {
		if d != dir || swapped {
			return
		}
		swapped = true
		if err := os.Rename(dir, filepath.Join(proj, "moved")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(theirs, dir); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { afterManifest = nil }()

	k := Load(ws, proj, Quiet())
	if !swapped {
		t.Fatal("the hook never ran")
	}
	if out := k.Prompt(); strings.Contains(out, marker) {
		t.Fatalf("a folder swapped mid-load was read:\n%s", out)
	}
	if p := mustFind(t, k, "swap"); p.PromptText != "the project's own prompt" {
		t.Errorf("prompt %q, status %s, reasons %q", p.PromptText, p.Status, p.Reasons)
	}
}

// A file the gateway may not read is missing, not foreign: the plugin runs
// without it, and the reason says what happened.
func TestUnreadablePromptFileIsNotCalledOutside(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("mode 000 does not stop this reader")
	}
	ws, proj := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(proj, ProjectDir), "shut", "name: shut\nprompt_file: p.md\n")
	writeFile(t, filepath.Join(dir, "p.md"), "hidden", 0o000)
	p := mustFind(t, Load(ws, proj, Quiet()), "shut")
	if p.Status != Active || hasReason(p, "outside") || !hasReason(p, "prompt_file:", "permission denied") {
		t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
	}
}

// A dangling link out of the folder is refused like any other link out —
// whether its target exists is not the plugin's to learn, and no host path
// appears in the reason.
func TestDanglingLinkOutIsOutside(t *testing.T) {
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(proj, ProjectDir), "dangle", "name: dangle\nprompt_file: p.md\n")
	symlink(t, filepath.Join(outside, "nothing-here"), filepath.Join(dir, "p.md"))
	p := mustFind(t, Load(ws, proj, Quiet()), "dangle")
	if p.Status != Broken || !hasReason(p, "prompt_file p.md", "outside the plugin folder") {
		t.Errorf("status %s, reasons %q", p.Status, p.Reasons)
	}
	for _, r := range p.Reasons {
		if strings.Contains(r, outside) {
			t.Errorf("a reason names the link's target: %q", r)
		}
	}
}

// A project's plugins folder that is itself a link out of the project: none
// of the names where it leads is read — not as plugins, not in the prompt.
func TestProjectPluginsFolderLinkedOutListsNothing(t *testing.T) {
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	plugin(t, outside, "elsewhere", "name: elsewhere\nprompt: ELSEWHERE\n")
	if err := os.MkdirAll(filepath.Join(outside, "not-a-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(proj, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	rel, _ := filepath.Rel(filepath.Join(proj, ".agents"), outside)
	symlink(t, rel, filepath.Join(proj, ProjectDir))

	k := Load(ws, proj, Quiet())
	for _, name := range []string{"elsewhere", "not-a-plugin"} {
		if k.Find(name) != nil {
			t.Errorf("%s, a folder where the link leads, is listed", name)
		}
		if strings.Contains(k.Prompt(), name) {
			t.Errorf("%s reached the prompt", name)
		}
	}
	if !strings.Contains(strings.Join(k.Errors, "\n"), "leads outside the project") {
		t.Errorf("the refusal is not reported: %q", k.Errors)
	}
}

// bin/ is listed through the pinned folder like everything else: one linked
// out of the plugin is not listed, and the plugin is broken; one swapped in
// halfway through a load is not listed either.
func TestPluginBinStaysInItsFolder(t *testing.T) {
	ws, proj, outside := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(outside, cmdFile("their-tool")), "#!/bin/sh\n", 0o755)

	out := plugin(t, filepath.Join(proj, ProjectDir), "out", "name: out\n")
	rel, _ := filepath.Rel(out, outside)
	symlink(t, rel, filepath.Join(out, "bin"))
	p := mustFind(t, Load(ws, proj, Quiet()), "out")
	if contains(p.Commands, cmdFile("their-tool")) || p.BinDir != "" || p.Status != Broken || !hasReason(p, "bin leads outside the plugin folder") {
		t.Errorf("bin linked out: status %s, bin %q, commands %v, reasons %q", p.Status, p.BinDir, p.Commands, p.Reasons)
	}

	in := plugin(t, filepath.Join(proj, ProjectDir), "in", "name: in\n")
	writeFile(t, filepath.Join(in, "tools", cmdFile("own-tool")), "#!/bin/sh\n", 0o755)
	symlink(t, "tools", filepath.Join(in, "bin"))
	if p := mustFind(t, Load(ws, proj, Quiet()), "in"); !contains(p.Commands, cmdFile("own-tool")) || p.Status == Broken {
		t.Errorf("bin linked inside: status %s, commands %v, reasons %q", p.Status, p.Commands, p.Reasons)
	}

	dir := plugin(t, filepath.Join(proj, ProjectDir), "swap", "name: swap\n")
	writeFile(t, filepath.Join(dir, "bin", cmdFile("own-tool")), "#!/bin/sh\n", 0o755)
	theirs := plugin(t, outside, "swap", "name: swap\n")
	writeFile(t, filepath.Join(theirs, "bin", cmdFile("their-tool")), "#!/bin/sh\n", 0o755)
	swapped := false
	afterManifest = func(d string) {
		if d != dir || swapped {
			return
		}
		swapped = true
		if err := os.Rename(dir, filepath.Join(proj, "moved")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(theirs, dir); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { afterManifest = nil }()
	p = mustFind(t, Load(ws, proj, Quiet()), "swap")
	if !swapped || contains(p.Commands, cmdFile("their-tool")) || !contains(p.Commands, cmdFile("own-tool")) {
		t.Errorf("bin of a folder swapped mid-load: swapped %v, commands %v", swapped, p.Commands)
	}
}
