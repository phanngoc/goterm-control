package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/agent"
	"github.com/ngocp/goterm-control/internal/coord"
)

// fakeOneShot answers every prompt with a fixed reply and keeps the prompt.
type fakeOneShot struct {
	reply  string
	prompt string
	usage  *agent.Usage
}

// ToolFree: like the claude one-shot, it has no tools.
func (f *fakeOneShot) ToolFree() bool { return true }

// toolOneShot is a one-shot that keeps the CLI's tools (codex read-only).
type toolOneShot struct{ fakeOneShot }

func (toolOneShot) ToolFree() bool { return false }

func (f *fakeOneShot) Stream(ctx context.Context, p agent.StreamParams) (<-chan agent.StreamEvent, error) {
	f.prompt = p.Messages[0].Content
	ch := make(chan agent.StreamEvent, 2)
	ch <- agent.StreamEvent{Type: "text", Text: f.reply}
	ch <- agent.StreamEvent{Type: "end", Usage: f.usage}
	close(ch)
	return ch, nil
}

func TestWikiAskAnswersFromNumberedPassages(t *testing.T) {
	db := testCoordDB(t)
	p, err := db.CreateProject("ask", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	db.WriteWiki(p.ID, "docs/deploy.md", "# Triển khai\n\nGiới thiệu chung.\n\n## Rollback\n\nKhi bản mới lỗi, health gate tự rollback về bản trước.\n\n## DNS\n\nKhông liên quan.", "", "a")
	db.WriteWiki(p.ID, "docs/other.md", "# Khác\n\nchuyện khác", "", "a")
	fake := &fakeOneShot{reply: "Health gate tự rollback [1]."}
	deps := Deps{Coord: db, OneShot: fake, OneShotModel: "m"}

	ans, err := AskWiki(context.Background(), deps, p.ID, "rollback hoạt động thế nào?", "an")
	if err != nil {
		t.Fatal(err)
	}
	if ans.Answer != fake.reply || len(ans.Sources) == 0 {
		t.Fatalf("answer: %+v", ans)
	}
	first := ans.Sources[0]
	if first.N != 1 || first.Path != "docs/deploy.md" || first.Heading != "Rollback" || !strings.Contains(first.URL, "docs/deploy.md") {
		t.Fatalf("source: %+v", first)
	}
	// The model is given the matching section, numbered, and the question.
	if !strings.Contains(fake.prompt, "[1] Triển khai — Rollback") || !strings.Contains(fake.prompt, "health gate tự rollback") ||
		!strings.Contains(fake.prompt, "Question: rollback") {
		t.Fatalf("prompt:\n%s", fake.prompt)
	}
	if strings.Contains(fake.prompt, "Không liên quan") {
		t.Errorf("an unrelated section was sent:\n%s", fake.prompt)
	}

	// Nothing in the wiki: said without asking a model.
	fake.prompt = ""
	ans, err = AskWiki(context.Background(), deps, p.ID, "kubernetes", "an")
	if err != nil || len(ans.Sources) != 0 || fake.prompt != "" {
		t.Fatalf("no match: %+v %v (prompt %q)", ans, err, fake.prompt)
	}
	// No model: Ask is off, with a reason.
	if _, err := AskWiki(context.Background(), Deps{Coord: db}, p.ID, "rollback", "an"); !errors.Is(err, ErrNoAskModel) {
		t.Fatalf("no model: %v", err)
	}
}

func TestWikiSearchAndLinksOverRPC(t *testing.T) {
	db := testCoordDB(t)
	p, _ := db.CreateProject("rpc", "", "owner", t.TempDir(), nil)
	deps := Deps{Coord: db}
	call := func(params map[string]any) map[string]any {
		t.Helper()
		params["channel_id"] = p.ID
		raw, _ := json.Marshal(params)
		out, err := handleChannelWiki(deps, raw)
		if err != nil {
			t.Fatalf("%v: %v", params["op"], err)
		}
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		return m
	}
	call(map[string]any{"op": "save", "path": "a.md", "body": "# A\n\nxem [[b]] về ngân sách"})
	call(map[string]any{"op": "save", "path": "b.md", "body": "# B\n\nngân sách quý"})
	res := call(map[string]any{"op": "search", "q": "ngan sach"})
	if hits, _ := res["results"].([]any); len(hits) != 2 {
		t.Fatalf("search: %v", res)
	}
	links := call(map[string]any{"op": "links", "path": "b.md"})
	if back, _ := links["back"].([]any); len(back) != 1 {
		t.Fatalf("links: %v", links)
	}

	// Hosted: the link is a link, and a diagram brings its script.
	call(map[string]any{"op": "save", "path": "c.md", "body": "# C\n\n[[b|Trang B]] [[nope]]\n\n```mermaid\ngraph TD; A-->B\n```\n"})
	rec := httptest.NewRecorder()
	WikiHandler(deps)(rec, httptest.NewRequest("GET", WikiPrefix+p.ID+"/c.md", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `href="`+WikiPrefix+p.ID+`/b.md"`) || !strings.Contains(body, "<del>nope</del>") {
		t.Fatalf("hosted links:\n%s", body)
	}
	if !strings.Contains(body, "mermaid@11.17.2") {
		t.Fatalf("no mermaid script:\n%s", body)
	}
	rec = httptest.NewRecorder()
	WikiHandler(deps)(rec, httptest.NewRequest("GET", WikiPrefix+p.ID+"/a.md", nil))
	if strings.Contains(rec.Body.String(), "mermaid") {
		t.Errorf("a page without a diagram loads mermaid")
	}
}

func wikiGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestWikiCodeTaskAndCommitHook(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	db := testCoordDB(t)
	dir := t.TempDir()
	p, _ := db.CreateProject("code", "", "owner", dir, nil)
	dir = p.Workspace
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "bomclaw.json"), []byte(`{"wiki":{"code":"auto","notes":"skip vendor/"}}`), 0o644)
	wikiGit(t, dir, "init", "-q")
	wikiGit(t, dir, "add", ".")
	wikiGit(t, dir, "commit", "-qm", "one")

	task, _, err := WikiCodeTask(db, p.ID, false, "an")
	if err != nil || task == nil {
		t.Fatalf("code task: %v %v", task, err)
	}
	if !strings.Contains(task.Body, "skip vendor/") || !strings.Contains(task.Body, "code/overview.md") || task.ChannelID != p.ID {
		t.Fatalf("task body:\n%s", task.Body)
	}
	// A second ask while the first is open adds nothing.
	if again, msg, _ := WikiCodeTask(db, p.ID, false, "an"); again != nil || !strings.Contains(msg, task.ID) {
		t.Fatalf("duplicate: %v %q", again, msg)
	}
	db.CancelTask(task.ID, "test")

	// The agent wrote a page; nothing is stale, so a commit hook does nothing.
	gen := "code"
	db.WriteWikiMeta(p.ID, "code/overview.md", "# Overview\n\n`main.go:1`", "", "bomclaw", coord.WikiMeta{Generated: &gen})
	if msg, err := WikiOnCommit(db, p.ID); err != nil || msg == "" || !strings.Contains(msg, "Không có trang") {
		t.Fatalf("nothing stale: %q %v", msg, err)
	}
	// A commit that changes main.go makes it stale; the hook queues one refresh.
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	wikiGit(t, dir, "commit", "-qam", "two")
	WikiOnDeploy(db)(&coord.Deployment{ID: "d1", ChannelID: p.ID, Kind: coord.DeployKindDeploy, Status: coord.DeploySucceeded}, "")
	msg, err := WikiOnCommit(db, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := db.ListTasks(coord.TaskFilter{ChannelID: p.ID})
	refreshes := 0
	for _, x := range tasks {
		if x.Title == wikiRefreshTitle {
			refreshes++
			if !strings.Contains(x.Body, "code/overview.md — changed since it was written: main.go") {
				t.Errorf("refresh body:\n%s", x.Body)
			}
		}
	}
	if refreshes != 1 {
		t.Fatalf("refresh tasks: %d (hook said %q)", refreshes, msg)
	}

	// manual (the default) never queues on a commit.
	os.WriteFile(filepath.Join(dir, "bomclaw.json"), []byte(`{}`), 0o644)
	for _, x := range tasks {
		db.CancelTask(x.ID, "test")
	}
	if msg, _ := WikiOnCommit(db, p.ID); msg != "" {
		t.Fatalf("manual project queued: %q", msg)
	}
}

func TestWikiCodeGenIsForTheRoomsManagers(t *testing.T) {
	f := newWSFixture(t)
	params := map[string]any{"channel_id": f.acmeGe, "op": "code_gen"}
	raw, _ := json.Marshal(params)
	if err := Authorize(f.deps, f.binh, "channels.wiki", raw); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a member queued code generation: %v", err)
	}
	if err := Authorize(f.deps, f.an, "channels.wiki", raw); err != nil {
		t.Fatalf("the workspace owner: %v", err)
	}
	raw, _ = json.Marshal(map[string]any{"channel_id": f.acmeGe, "op": "search", "q": "x"})
	if err := Authorize(f.deps, f.binh, "channels.wiki", raw); err != nil {
		t.Fatalf("a member searching: %v", err)
	}
}

func TestWikiAskIsChargedToTheRoomsWorkspace(t *testing.T) {
	f := newWSFixture(t)
	db := f.deps.Coord
	if err := db.SetWorkspacePlan(f.acme.ID, coord.PlanPro, time.Time{}, "", "test"); err != nil {
		t.Fatal(err)
	}
	db.WriteWiki(f.acmeGe, "docs/deploy.md", "# Deploy\n\n## Rollback\n\nhealth gate rolls back", "", "an")
	// 100k input + 10k output on haiku: $0.010 + $0.005.
	fake := &fakeOneShot{reply: "It rolls back [1].", usage: &agent.Usage{InputTokens: 100_000, OutputTokens: 10_000}}
	deps := f.deps
	deps.OneShot, deps.OneShotModel = fake, "claude-haiku-5-5"

	ans, err := AskWiki(context.Background(), deps, f.acmeGe, "rollback", "an")
	if err != nil {
		t.Fatal(err)
	}
	want := 0.015 * coord.CreditsPerUSD
	if d := ans.Credits - want; d > 0.01 || d < -0.01 {
		t.Fatalf("answer credits %.4f, want %.4f", ans.Credits, want)
	}
	b, _ := db.CreditBalanceOf(f.acme.ID)
	if d := b.SpentThisMonth - want; d > 0.01 || d < -0.01 {
		t.Fatalf("workspace spent %.4f, want %.4f", b.SpentThisMonth, want)
	}
	turns, _, _ := db.CreditActivity(f.acme.ID, 10)
	if len(turns) != 1 || turns[0].Kind != "ask" || turns[0].ChannelID != f.acmeGe || turns[0].Requester != "an" {
		t.Fatalf("activity: %+v", turns)
	}

	// Nothing matched: no model, nothing charged.
	if ans, err := AskWiki(context.Background(), deps, f.acmeGe, "kubernetes", "an"); err != nil || ans.Credits != 0 {
		t.Fatalf("no match: %+v %v", ans, err)
	}

	// A workspace out of credit is refused before the model is asked.
	if err := db.GrantCredits(f.acme.ID, coord.CreditAdjust, -1000, "test", "op"); err != nil {
		t.Fatal(err)
	}
	fake.prompt = ""
	if _, err := AskWiki(context.Background(), deps, f.acmeGe, "rollback", "an"); !errors.Is(err, coord.ErrPlanLimit) || fake.prompt != "" {
		t.Fatalf("out of credit: %v (model asked: %v)", err, fake.prompt != "")
	}
}

// A customer's question is answered on the host, outside any sandbox: only a
// one-shot with no tools may do it (docs/design/byo-agents.md, M4).
func TestWikiAskRefusesAToolUsingOneShotForACustomer(t *testing.T) {
	f := newWSFixture(t)
	db := f.deps.Coord
	if err := db.SetWorkspacePlan(f.acme.ID, coord.PlanPro, time.Time{}, "", "test"); err != nil {
		t.Fatal(err)
	}
	db.WriteWiki(f.acmeGe, "docs/deploy.md", "# Deploy\n\n## Rollback\n\nhealth gate rolls back", "", "an")
	deps := f.deps
	deps.OneShot, deps.OneShotModel = &toolOneShot{fakeOneShot{reply: "x"}}, "m"
	if _, err := AskWiki(context.Background(), deps, f.acmeGe, "rollback", "an"); err == nil {
		t.Fatal("a one-shot with tools answered a customer workspace")
	}
}
