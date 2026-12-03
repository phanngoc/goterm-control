package coord

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWikiBelongsToTheProjectAndLivesInTheDatabase(t *testing.T) {
	db := testDB(t)
	dir := t.TempDir()
	c, err := db.CreateProject("Docs", "", "bomclaw", dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	m1, err := db.WriteWiki(c.ID, "design/gdd.md", "# Game Design\n\nbody", "", "bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	// Not a file any more: the project's folder is left alone.
	if _, err := os.Stat(filepath.Join(c.Workspace, "wiki")); !os.IsNotExist(err) {
		t.Fatalf("a save wrote into the project folder: %v", err)
	}
	if _, err := db.WriteWiki(c.ID, "report.html", "<html><title>Báo cáo Q4</title><h1>x</h1></html>", "", "owner"); err != nil {
		t.Fatal(err)
	}

	pages, err := db.ListWiki(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]WikiPage{}
	for _, p := range pages {
		got[p.Path] = p
	}
	if g := got["design/gdd.md"]; g.Title != "Game Design" || g.Format != "md" || g.UpdatedBy != "bomclaw" {
		t.Errorf("md page: %+v", g)
	}
	if got["report.html"].Title != "Báo cáo Q4" || got["report.html"].Format != "html" {
		t.Errorf("html page: %+v", got["report.html"])
	}

	body, mtime, err := db.ReadWiki(c.ID, "design/gdd.md")
	if err != nil || !strings.HasPrefix(body, "# Game Design") || mtime != m1 {
		t.Fatalf("read: %q %q %v (want mtime %q)", body, mtime, err, m1)
	}

	// A save against a stale token is refused, not merged.
	if _, err := db.WriteWiki(c.ID, "design/gdd.md", "new", "2001-01-01T00:00:00Z", "owner"); !errors.Is(err, ErrWikiConflict) {
		t.Fatalf("stale save: %v", err)
	}
	m2, err := db.WriteWiki(c.ID, "design/gdd.md", "new", m1, "owner")
	if err != nil {
		t.Fatalf("fresh save: %v", err)
	}
	if m2 == m1 {
		t.Fatal("a save did not move the conflict token")
	}
	// The second of two quick saves from the same opened copy loses.
	if _, err := db.WriteWiki(c.ID, "design/gdd.md", "newer", m1, "bomclaw2"); !errors.Is(err, ErrWikiConflict) {
		t.Fatalf("racing save: %v", err)
	}

	if err := db.RenameWiki(c.ID, "design/gdd.md", "gdd-v2.md"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWiki(c.ID, "gdd-v2.md"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ReadWiki(c.ID, "gdd-v2.md"); !errors.Is(err, ErrWikiNotFound) {
		t.Fatalf("deleted page still reads: %v", err)
	}
}

// Wikis of two projects never see each other's pages.
func TestWikiIsPerProject(t *testing.T) {
	db := testDB(t)
	a, _ := db.CreateProject("A", "", "owner", t.TempDir(), nil)
	b, _ := db.CreateProject("B", "", "owner", t.TempDir(), nil)
	if _, err := db.WriteWiki(a.ID, "x.md", "# A", "", "owner"); err != nil {
		t.Fatal(err)
	}
	if pages, _ := db.ListWiki(b.ID); len(pages) != 0 {
		t.Fatalf("B sees A's pages: %+v", pages)
	}
	if _, err := db.ListWiki("ch_missing"); err == nil {
		t.Fatal("a wiki without a project")
	}
}

// A wiki kept in files before is imported the first time it is opened —
// pages, folders and pictures — and the files are left where they were.
func TestWikiImportsItsOldFilesOnce(t *testing.T) {
	db := testDB(t)
	shared := t.TempDir()
	old := SharedWikiRoot
	SharedWikiRoot = func() string { return shared }
	t.Cleanup(func() { SharedWikiRoot = old })

	parent := t.TempDir()
	dir := filepath.Join(parent, "arcade") // CreateProject puts the folder at <parent>/<slug>
	must := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(dir, "wiki", "overview.md"), "# Tổng quan")
	must(filepath.Join(dir, "wiki", "img", "map.png"), "\x89PNG")
	must(filepath.Join(dir, "wiki", ".secret.md"), "no")
	must(filepath.Join(dir, "wiki", "run.sh"), "no")
	c, _ := db.CreateProject("Arcade", "", "owner", parent, nil)
	if c.Workspace != dir {
		t.Fatalf("project folder %s, want %s", c.Workspace, dir)
	}
	ch, _ := db.CreateChannel("", "general", ChannelPublic, "", "system", nil)
	must(filepath.Join(shared, ch.ID, "notes.txt"), "hello")

	pages, err := db.ListWiki(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]WikiPage{}
	for _, p := range pages {
		paths[p.Path] = p
	}
	if len(paths) != 2 || paths["overview.md"].Title != "Tổng quan" || paths["img/map.png"].Format != "other" {
		t.Fatalf("import: %+v", pages)
	}
	if b, _, _ := db.ReadWikiBytes(c.ID, "img/map.png"); string(b) != "\x89PNG" {
		t.Fatalf("picture bytes: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "wiki", "overview.md")); err != nil {
		t.Fatal("the old file was removed")
	}
	// Once: a page deleted after the import does not come back from its file.
	if err := db.DeleteWiki(c.ID, "overview.md"); err != nil {
		t.Fatal(err)
	}
	if pages, _ := db.ListWiki(c.ID); len(pages) != 1 {
		t.Fatalf("re-imported: %+v", pages)
	}
	if body, _, err := db.ReadWiki(ch.ID, "notes.txt"); err != nil || body != "hello" {
		t.Fatalf("shared wiki import: %q %v", body, err)
	}
}

func TestWikiRefusesBadPaths(t *testing.T) {
	db := testDB(t)
	c, err := db.CreateProject("Docs", "", "bomclaw", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../AGENTS.md", "/etc/passwd.md", "a/../../x.md", ".hidden.md", "x/.git/config.md", "a/b/c/d/e.md", ""} {
		if _, err := db.WriteWiki(c.ID, bad, "x", "", "owner"); err == nil {
			t.Errorf("wrote %q", bad)
		}
	}
	if _, err := db.WriteWiki(c.ID, "run.sh", "x", "", "owner"); err == nil {
		t.Error("wrote a .sh page")
	}
	if err := db.DeleteWiki(c.ID, ""); err == nil {
		t.Error("deleted the wiki root")
	}
	if _, err := db.WriteWiki(c.ID, "big.md", strings.Repeat("x", wikiMaxBytes+1), "", "owner"); err == nil {
		t.Error("wrote a page over the cap")
	}
}

// A page keeps what it said before each save that changed it, as Confluence
// does: a plan uploaded again over itself can be compared with yesterday's.
func TestWikiKeepsVersions(t *testing.T) {
	db := testDB(t)
	c, err := db.CreateProject("Plans", "", "bomclaw", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteWiki(c.ID, "plans/launch.md", "# Launch v1\n", "", "bomclaw"); err != nil {
		t.Fatal(err)
	}
	m2, err := db.WriteWiki(c.ID, "plans/launch.md", "# Launch v2\n", "", "owner")
	if err != nil {
		t.Fatal(err)
	}
	// The same bytes again is not a version.
	if m, err := db.WriteWiki(c.ID, "plans/launch.md", "# Launch v2\n", "", "bomclaw2"); err != nil || m != m2 {
		t.Fatalf("identical save: %q %v (want %q)", m, err, m2)
	}
	if _, err := db.WriteWiki(c.ID, "plans/launch.md", "# Launch v3\n", "", "bomclaw2"); err != nil {
		t.Fatal(err)
	}

	info, err := db.WikiInfo(c.ID, "plans/launch.md")
	if err != nil {
		t.Fatal(err)
	}
	if info.Version != 3 || info.CreatedBy != "bomclaw" || info.UpdatedBy != "bomclaw2" || info.Title != "Launch v3" || info.CreatedAt == "" {
		t.Fatalf("info: %+v", info)
	}

	hist, err := db.WikiHistory(c.ID, "plans/launch.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 || !hist[0].Current || hist[0].Version != 3 || hist[1].Version != 2 || hist[2].Version != 1 {
		t.Fatalf("history: %+v", hist)
	}
	if hist[1].UpdatedBy != "owner" || hist[2].Title != "Launch v1" {
		t.Fatalf("history rows: %+v", hist)
	}
	b, v, err := db.ReadWikiVersion(c.ID, "plans/launch.md", 1)
	if err != nil || string(b) != "# Launch v1\n" || v.Version != 1 || v.Current {
		t.Fatalf("v1: %q %+v %v", b, v, err)
	}
	if b, v, err := db.ReadWikiVersion(c.ID, "plans/launch.md", 3); err != nil || string(b) != "# Launch v3\n" || !v.Current {
		t.Fatalf("v3: %q %+v %v", b, v, err)
	}
	if _, _, err := db.ReadWikiVersion(c.ID, "plans/launch.md", 9); !errors.Is(err, ErrWikiNotFound) {
		t.Fatalf("missing version: %v", err)
	}

	// The history moves with the page, and goes when the page does.
	if err := db.RenameWiki(c.ID, "plans/launch.md", "plans/ra-mat.md"); err != nil {
		t.Fatal(err)
	}
	if hist, err := db.WikiHistory(c.ID, "plans/ra-mat.md"); err != nil || len(hist) != 3 {
		t.Fatalf("history after rename: %+v %v", hist, err)
	}
	if err := db.DeleteWiki(c.ID, "plans/ra-mat.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteWiki(c.ID, "plans/ra-mat.md", "# fresh\n", "", "owner"); err != nil {
		t.Fatal(err)
	}
	if hist, err := db.WikiHistory(c.ID, "plans/ra-mat.md"); err != nil || len(hist) != 1 || hist[0].Version != 1 {
		t.Fatalf("a page made over a deleted one inherited its history: %+v %v", hist, err)
	}
}

// History is bounded: a page rewritten in a loop does not grow without end.
func TestWikiHistoryIsBounded(t *testing.T) {
	db := testDB(t)
	c, err := db.CreateProject("Loop", "", "bomclaw", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < wikiKeepVersions+7; i++ {
		if _, err := db.WriteWiki(c.ID, "x.md", strings.Repeat("x", i+1), "", "bomclaw"); err != nil {
			t.Fatal(err)
		}
	}
	hist, err := db.WikiHistory(c.ID, "x.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != wikiKeepVersions+1 || hist[0].Version != wikiKeepVersions+7 {
		t.Fatalf("kept %d versions, newest %d", len(hist), hist[0].Version)
	}
}

func TestSuggestWikiPath(t *testing.T) {
	for _, c := range []struct{ kind, title, file, body, want string }{
		{"plan", "Kế hoạch ra mắt Q1", "", "# x", "plans/ke-hoach-ra-mat-q1.md"},
		{"doc", "", "/tmp/Kiến trúc hệ thống.html", "<p>", "docs/kien-truc-he-thong.html"},
		{"doc", "", "/Downloads/index.html", "<html><title>Sơ đồ dữ liệu</title>", "docs/so-do-du-lieu.html"},
		{"plan", "", "fluffy-giggling-pancake.md", "intro\n\n# Plan: Wiki trang riêng\n", "plans/plan-wiki-trang-rieng.md"},
		{"", "", "", "<!DOCTYPE html><title>Báo cáo Đà Nẵng</title>", "bao-cao-da-nang.html"},
		{"", "", "notes.markdown", "x", "notes.md"},
		{"doc", "", "", "# Thiết kế API\n", "docs/thiet-ke-api.md"},
		{"plan", "!!!", "", "x", "plans/trang.md"},
	} {
		got, err := SuggestWikiPath(c.kind, c.title, c.file, []byte(c.body))
		if err != nil || got != c.want {
			t.Errorf("SuggestWikiPath(%q, %q, %q) = %q, %v; want %q", c.kind, c.title, c.file, got, err, c.want)
		}
	}
	if _, err := SuggestWikiPath("memo", "x", "", nil); err == nil {
		t.Error("an unknown kind was accepted")
	}
}
