package coord

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var wikiProjects int

func wikiProject(t *testing.T, db *DB) *Channel {
	t.Helper()
	wikiProjects++
	c, err := db.CreateProject(fmt.Sprintf("Know %d", wikiProjects), "", "bomclaw", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func hitPaths(h []WikiHit) []string {
	var out []string
	for _, x := range h {
		out = append(out, x.Path)
	}
	return out
}

func TestSearchWikiFindsWordsInBodiesWithoutDiacritics(t *testing.T) {
	db := testDB(t)
	c := wikiProject(t, db)
	must := func(_ string, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.WriteWiki(c.ID, "docs/deploy.md", "# Triển khai\n\nCách tìm lỗi khi deploy lên Cloudflare.", "", "a"))
	must(db.WriteWiki(c.ID, "report.html", "<html><head><style>.cloudflare{}</style></head><body><h1>Báo cáo</h1><p>Doanh thu &amp; chi phí</p></body></html>", "", "a"))
	must(db.WriteWiki(c.ID, "notes.txt", "nothing relevant", "", "a"))

	hits, err := db.SearchWiki(c.ID, "tim loi", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(hits); len(got) != 1 || got[0] != "docs/deploy.md" {
		t.Fatalf("folded search: %v", got)
	}
	if !strings.Contains(hits[0].Snippet, MarkOpen) {
		t.Errorf("snippet has no marks: %q", hits[0].Snippet)
	}
	// HTML is searched by its text, not its markup.
	if hits, _ := db.SearchWiki(c.ID, "chi phí", 10); len(hits) != 1 || hits[0].Path != "report.html" {
		t.Fatalf("html text: %v", hitPaths(hits))
	}
	if hits, _ := db.SearchWiki(c.ID, "cloudflare", 10); len(hits) != 1 || hits[0].Path != "docs/deploy.md" {
		t.Fatalf("a style block was indexed: %v", hitPaths(hits))
	}
	// Prefix while typing; operators typed by a person are just words.
	if hits, _ := db.SearchWiki(c.ID, "Cloudfl", 10); len(hits) != 1 {
		t.Fatalf("prefix: %v", hitPaths(hits))
	}
	if _, err := db.SearchWiki(c.ID, `NEAR("x" AND -) OR *`, 10); err != nil {
		t.Fatalf("operators in a query: %v", err)
	}
	// No page has every word: any word will do.
	if hits, _ := db.SearchWiki(c.ID, "deploy unicorn", 10); len(hits) != 1 {
		t.Fatalf("fallback to any word: %v", hitPaths(hits))
	}

	// The index follows saves, renames and deletes.
	must(db.WriteWiki(c.ID, "notes.txt", "now mentions cloudflare too", "", "a"))
	if hits, _ := db.SearchWiki(c.ID, "cloudflare", 10); len(hits) != 2 {
		t.Fatalf("after save: %v", hitPaths(hits))
	}
	if err := db.RenameWiki(c.ID, "notes.txt", "misc/notes.txt"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWiki(c.ID, "docs/deploy.md"); err != nil {
		t.Fatal(err)
	}
	if hits, _ := db.SearchWiki(c.ID, "cloudflare", 10); len(hits) != 1 || hits[0].Path != "misc/notes.txt" {
		t.Fatalf("after rename+delete: %v", hitPaths(hits))
	}
	// Another room's pages are not found.
	other := wikiProject(t, db)
	if hits, _ := db.SearchWiki(other.ID, "cloudflare", 10); len(hits) != 0 {
		t.Fatalf("leaked across rooms: %v", hitPaths(hits))
	}
}

func TestWikiLinksResolveBacklinkAndFollowRenames(t *testing.T) {
	db := testDB(t)
	c := wikiProject(t, db)
	write := func(p, body string) {
		t.Helper()
		if _, err := db.WriteWiki(c.ID, p, body, "", "a"); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/arch.md", "# Kiến trúc\n\nbody")
	write("plans/q1.md", "# Q1\n\nSee [[docs/arch]], [[Kiến trúc|the design]], [[Chưa viết]] and `[[not/a/link]]`.\n\n```\n[[nor/this]]\n```\n")

	out, back, err := db.WikiLinks(c.ID, "plans/q1.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || len(back) != 0 {
		t.Fatalf("out=%+v back=%+v", out, back)
	}
	if out[0].Dst != "chua-viet.md" || out[0].Exists || out[1].Dst != "docs/arch.md" || !out[1].Exists {
		t.Fatalf("resolution: %+v", out)
	}
	if _, back, _ := db.WikiLinks(c.ID, "docs/arch.md"); len(back) != 1 || back[0].Path != "plans/q1.md" {
		t.Fatalf("backlinks: %+v", back)
	}
	// Writing the missing page makes the link real.
	write("chua-viet.md", "# Chưa viết\n")
	if out, _, _ := db.WikiLinks(c.ID, "plans/q1.md"); !out[0].Exists {
		t.Fatalf("created page: %+v", out)
	}

	// A rename rewrites the links that named the old path; the title link is
	// left as written and still points there.
	if err := db.RenameWiki(c.ID, "docs/arch.md", "design/arch.md"); err != nil {
		t.Fatal(err)
	}
	body, _, _ := db.ReadWiki(c.ID, "plans/q1.md")
	if !strings.Contains(body, "[[design/arch]]") || !strings.Contains(body, "[[Kiến trúc|the design]]") {
		t.Fatalf("rewritten body: %s", body)
	}
	if info, _ := db.WikiInfo(c.ID, "plans/q1.md"); info.UpdatedBy != "rename" {
		t.Errorf("rewrite not recorded as a version by rename: %+v", info)
	}
	if _, back, _ := db.WikiLinks(c.ID, "design/arch.md"); len(back) != 1 {
		t.Fatalf("backlinks after rename: %+v", back)
	}
	if err := db.DeleteWiki(c.ID, "plans/q1.md"); err != nil {
		t.Fatal(err)
	}
	if _, back, _ := db.WikiLinks(c.ID, "design/arch.md"); len(back) != 0 {
		t.Fatalf("a deleted page still links: %+v", back)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestWikiPageGoesStaleWhenACoveredFileChanges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	db := testDB(t)
	c := wikiProject(t, db)
	dir := c.Workspace
	os.MkdirAll(filepath.Join(dir, "internal/x"), 0o755)
	os.WriteFile(filepath.Join(dir, "internal/x/a.go"), []byte("package x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "internal/x/b.go"), []byte("package x\n"), 0o644)
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-qm", "one")

	// Cited in the body (it exists), plus one given explicitly; a cited path
	// that does not exist is not a cover.
	gen := "code"
	if _, err := db.WriteWikiMeta(c.ID, "code/x.md", "# X\n\nSee `internal/x/a.go:1` and `internal/x/gone.go`.", "", "a",
		WikiMeta{Covers: []string{"internal/x/b.go"}, Generated: &gen}); err != nil {
		t.Fatal(err)
	}
	cov, _ := db.WikiCoverageOf(c.ID, "code/x.md")
	if strings.Join(cov.Covers, ",") != "internal/x/a.go,internal/x/b.go" || cov.SourceSHA == "" || cov.Generated != "code" {
		t.Fatalf("coverage: %+v", cov)
	}
	if s := db.WikiPageStale(c.ID, "code/x.md"); s != nil {
		t.Fatalf("fresh page is stale: %+v", s)
	}
	// A commit that does not touch a covered file changes nothing.
	os.WriteFile(filepath.Join(dir, "README"), []byte("x"), 0o644)
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-qm", "two")
	if s := db.WikiPageStale(c.ID, "code/x.md"); s != nil {
		t.Fatalf("unrelated commit: %+v", s)
	}
	os.WriteFile(filepath.Join(dir, "internal/x/b.go"), []byte("package x\n// changed\n"), 0o644)
	gitRun(t, dir, "commit", "-qam", "three")
	s := db.WikiPageStale(c.ID, "code/x.md")
	if s == nil || len(s.Changed) != 1 || s.Changed[0] != "internal/x/b.go" || s.Commits != 2 {
		t.Fatalf("stale: %+v", s)
	}
	if all, _ := db.WikiStaleness(c.ID); all["code/x.md"] == nil {
		t.Fatalf("staleness map: %+v", all)
	}
	// Saving the page again (an agent refreshed it) clears it, and keeps the
	// generator and covers it did not restate.
	if _, err := db.WriteWiki(c.ID, "code/x.md", "# X\n\nrefreshed", "", "a"); err != nil {
		t.Fatal(err)
	}
	if s := db.WikiPageStale(c.ID, "code/x.md"); s != nil {
		t.Fatalf("refreshed page still stale: %+v", s)
	}
	if cov, _ := db.WikiCoverageOf(c.ID, "code/x.md"); len(cov.Covers) != 2 || cov.Generated != "code" {
		t.Fatalf("kept coverage: %+v", cov)
	}
}

func TestWikiSectionsSplitAtHeadings(t *testing.T) {
	s := WikiSections("intro\n## A\none\n```\n# not a heading\n```\n### B\ntwo", "T")
	if len(s) != 3 || s[0].Heading != "T" || s[1].Heading != "A" || !strings.Contains(s[1].Text, "# not a heading") || s[2].Heading != "B" {
		t.Fatalf("%+v", s)
	}
}

// A wiki written before v30 has no search text, links or index; the one-time
// backfill gives it all three.
func TestWikiV30BackfillIndexesOldPages(t *testing.T) {
	db := testDB(t)
	c := wikiProject(t, db)
	if _, err := db.WriteWiki(c.ID, "a.md", "# A\n\nlinks [[b]] about zebras", "", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteWiki(c.ID, "b.md", "# B\n", "", "x"); err != nil {
		t.Fatal(err)
	}
	// Back to how a v29 database looks.
	for _, q := range []string{`UPDATE wiki_pages SET plain = ''`, `DELETE FROM wiki_links`,
		`INSERT INTO wiki_fts(wiki_fts) VALUES ('delete-all')`, `DELETE FROM meta WHERE key = 'wiki_v30_backfill'`} {
		if _, err := db.conn.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if hits, _ := db.SearchWiki(c.ID, "zebras", 5); len(hits) != 0 {
		t.Fatal("setup: still indexed")
	}
	if err := db.migrateWikiKnowledge(); err != nil {
		t.Fatal(err)
	}
	if hits, _ := db.SearchWiki(c.ID, "zebras", 5); len(hits) != 1 {
		t.Fatalf("not indexed after backfill: %v", hitPaths(hits))
	}
	if _, back, _ := db.WikiLinks(c.ID, "b.md"); len(back) != 1 {
		t.Fatalf("links not backfilled: %+v", back)
	}
	// Once only.
	if db.Meta(wikiBackfillKey) == "" {
		t.Fatal("backfill not marked done")
	}
}
