package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/projectvars"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A commit build is a clean checkout beside the project: the folder being
// edited is not touched, ignored files it needs come along, and the same
// checkout is reused for the next commit.
func TestPrepareSourceChecksOutTheCommitAndLeavesTheFolderAlone(t *testing.T) {
	proj := t.TempDir()
	gitT(t, proj, "init", "-q", "-b", "main")
	write(t, filepath.Join(proj, Manifest), `{"deploy":{"static":"dist"}}`)
	write(t, filepath.Join(proj, "app.js"), "v1")
	write(t, filepath.Join(proj, ".gitignore"), ".env\nnode_modules\n")
	gitT(t, proj, "add", "-A")
	gitT(t, proj, "commit", "-q", "-m", "one")
	first := gitT(t, proj, "rev-parse", "HEAD")
	write(t, filepath.Join(proj, "app.js"), "half-edited")
	write(t, filepath.Join(proj, ".env"), "KEY=1")

	cache := filepath.Join(t.TempDir(), "builds", "prod")
	var log bytes.Buffer
	src, err := PrepareSource(context.Background(), proj, SourceOptions{CacheDir: cache}, &log)
	if err != nil {
		t.Fatal(err)
	}
	if src.Mode != SourceCommit || src.Commit != first || src.Dirty == 0 || !strings.Contains(src.Note, "KHÔNG lên PROD") {
		t.Fatalf("source = %+v\n%s", src, log.String())
	}
	if b, _ := os.ReadFile(filepath.Join(src.Dir, "app.js")); string(b) != "v1" {
		t.Errorf("the checkout holds %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(proj, "app.js")); string(b) != "half-edited" {
		t.Errorf("the project folder was changed: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(src.Dir, ".env")); string(b) != "KEY=1" {
		t.Errorf("the untracked .env did not come along: %q", b)
	}

	// The next commit reuses the checkout: what the last build installed stays.
	write(t, filepath.Join(src.Dir, "node_modules", "kept"), "x")
	gitT(t, proj, "commit", "-q", "-am", "two")
	second := gitT(t, proj, "rev-parse", "HEAD")
	src2, err := PrepareSource(context.Background(), proj, SourceOptions{CacheDir: cache}, io.Discard)
	if err != nil || src2.Commit != second || src2.Dir != src.Dir {
		t.Fatalf("second = %+v, %v", src2, err)
	}
	if _, err := os.Stat(filepath.Join(src.Dir, "node_modules", "kept")); err != nil {
		t.Error("the reused checkout lost its node_modules")
	}
	// An older commit by name: a rollback's rebuild.
	back, err := PrepareSource(context.Background(), proj, SourceOptions{CacheDir: cache, Commit: first}, io.Discard)
	if err != nil || back.Commit != first {
		t.Fatalf("back = %+v, %v", back, err)
	}
	if b, _ := os.ReadFile(filepath.Join(back.Dir, "app.js")); string(b) != "v1" {
		t.Errorf("rebuilt checkout holds %q", b)
	}
	if _, err := PrepareSource(context.Background(), proj, SourceOptions{CacheDir: cache, Commit: "deadbeef"}, io.Discard); err == nil {
		t.Error("an unknown commit was accepted")
	}
	// Asked for the folder, it is the folder.
	wd, err := PrepareSource(context.Background(), proj, SourceOptions{CacheDir: cache, Workdir: true}, io.Discard)
	if err != nil || wd.Mode != SourceWorkdir || wd.Dir != proj {
		t.Fatalf("workdir = %+v, %v", wd, err)
	}
}

// A project inside a bigger repository is built from its own folder of the
// checkout.
func TestPrepareSourceHandlesAProjectInsideARepository(t *testing.T) {
	repo := t.TempDir()
	gitT(t, repo, "init", "-q", "-b", "main")
	proj := filepath.Join(repo, "apps", "site")
	write(t, filepath.Join(proj, Manifest), `{"deploy":{"static":"dist"}}`)
	gitT(t, repo, "add", "-A")
	gitT(t, repo, "commit", "-q", "-m", "one")
	cache := filepath.Join(t.TempDir(), "prod")
	src, err := PrepareSource(context.Background(), proj, SourceOptions{CacheDir: cache}, io.Discard)
	if err != nil || src.Mode != SourceCommit || src.Dir != filepath.Join(cache, "apps", "site") {
		t.Fatalf("source = %+v, %v", src, err)
	}
	if _, err := os.Stat(filepath.Join(src.Dir, Manifest)); err != nil {
		t.Error(err)
	}
}

// Dependencies are installed once per lockfile, not once per deploy.
func TestInstallRunsOnlyWhenTheLockfileChanged(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "package-lock.json"), `{"v":1}`)
	r := Resolved{Spec: Spec{Build: "npm run build"}, WorkDir: dir}
	var ran []string
	run := func(_ context.Context, _ string, _ []string, _ io.Writer, name string, args ...string) error {
		ran = append(ran, args[len(args)-1])
		return nil
	}
	for i := 0; i < 2; i++ {
		if err := Install(context.Background(), r, run, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if len(ran) != 1 || ran[0] != "npm ci" {
		t.Fatalf("ran %v, want npm ci once", ran)
	}
	write(t, filepath.Join(dir, "package-lock.json"), `{"v":2}`)
	_ = Install(context.Background(), r, run, io.Discard)
	if len(ran) != 2 {
		t.Errorf("a changed lockfile did not reinstall: %v", ran)
	}
	r.Install = "none"
	_ = Install(context.Background(), r, run, io.Discard)
	r.Install, r.Build = "", ""
	_ = Install(context.Background(), r, run, io.Discard) // nothing to build, nothing to install
	if len(ran) != 2 {
		t.Errorf("installed when told not to: %v", ran)
	}
}

// The gate waits for a version that is still starting, and gives up on one
// that never answers.
func TestWaitHealthyWaitsThenGivesUp(t *testing.T) {
	old := HealthInterval
	HealthInterval = 10 * time.Millisecond
	defer func() { HealthInterval = old }()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if atomic.AddInt32(&hits, 1) < 3 {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer srv.Close()
	note, err := WaitHealthy(context.Background(), srv.URL, &Health{Path: "/healthz", Timeout: 2, Contains: `"ok"`}, io.Discard)
	if err != nil || !strings.HasPrefix(note, "ok") || atomic.LoadInt32(&hits) != 3 {
		t.Fatalf("note %q err %v hits %d", note, err, hits)
	}
	if _, err := WaitHealthy(context.Background(), srv.URL, &Health{Path: "/healthz", Timeout: 1, Contains: "never"}, io.Discard); err == nil {
		t.Error("a page without the expected text passed")
	}
	if _, err := WaitHealthy(context.Background(), srv.URL, &Health{Path: "/missing", Timeout: 1}, io.Discard); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a 404 passed: %v", err)
	}
	if note, err := WaitHealthy(context.Background(), srv.URL, nil, io.Discard); err != nil || note != "" {
		t.Error("no health declared should check nothing")
	}
}

func TestEnvStoreScopesAndRefusesMissingSecrets(t *testing.T) {
	s := EnvStoreBeside(filepath.Join(t.TempDir(), "coord.db"))
	me := projectvars.Actor{Kind: projectvars.ActorHuman, ID: "owner"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Set("ch_a", projectvars.SetInput{Name: "KEY", Value: "shared-value-123", Secret: true}, me))
	must(s.Set("ch_a", projectvars.SetInput{Name: "KEY", Value: "prod-value-456", Scope: ScopeProd, Secret: true}, me))
	must(s.Set("ch_a", projectvars.SetInput{Name: "VITE_API", Value: "https://api.shop.vn", Scope: ScopeProd}, me))
	var r Resolved
	must(s.Apply(&r, "ch_a", ScopeProd))
	if strings.Join(r.BuildVars, " ") != "VITE_API=https://api.shop.vn" || len(r.Vars) != 1 || r.Vars[0].Value != "prod-value-456" {
		t.Fatalf("prod: build %v runtime %+v", r.BuildVars, r.Vars)
	}
	if dev := strings.Join(s.DevEnv("ch_a"), " "); dev != "KEY=shared-value-123" {
		t.Fatalf("dev %q", dev)
	}
	// A required secret nobody filled stops the publish, saying what and why.
	_, err := s.Request("ch_a", projectvars.RequestInput{Name: "SESSION_SECRET", Scope: ScopeProd, Why: "ký cookie", Required: true},
		projectvars.Actor{Kind: projectvars.ActorAgent, ID: "bomclaw"})
	must(err)
	var miss *MissingError
	if err := s.Apply(&Resolved{}, "ch_a", ScopeProd); !errors.As(err, &miss) || !strings.Contains(err.Error(), "SESSION_SECRET (ký cookie)") {
		t.Fatalf("publish without the required secret: %v", err)
	}
	// Preview is another environment: the prod slot does not block it.
	must(s.Apply(&Resolved{}, "ch_a", ScopePreview))
	must(s.Generate("ch_a", "SESSION_SECRET", ScopeProd, "hex32", me))
	must(s.Apply(&Resolved{}, "ch_a", ScopeProd))
	if m := s.ManifestJSON("ch_a", ScopeProd); !strings.Contains(m, "SESSION_SECRET") || strings.Contains(m, "prod-value-456") {
		t.Fatalf("manifest %s", m)
	}
}

// Cloudflare's rollback routes all traffic to the version asked for; a
// preview's Worker can be deleted and PROD's cannot.
func TestCloudflareRollbackAndDestroy(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		fmt.Fprint(w, `{"success":true,"result":{"subdomain":"acct"}}`)
	}))
	defer srv.Close()
	c := NewClient(Creds{Token: "t", AccountID: "acc"})
	c.Base = srv.URL
	cf := &Cloudflare{Client: c}
	r := Resolved{Spec: Spec{Name: "phim"}}
	res, err := cf.Rollback(context.Background(), r, "ver-1", RollbackMessage("abc1234"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if res.URL != "https://phim.acct.workers.dev" {
		t.Errorf("url %q", res.URL)
	}
	if len(got) == 0 || !strings.HasPrefix(got[0], "POST /accounts/acc/workers/scripts/phim/deployments") ||
		!strings.Contains(got[0], `"version_id":"ver-1"`) || !strings.Contains(got[0], `"percentage":100`) ||
		!strings.Contains(got[0], "bomclaw git abc1234") {
		t.Errorf("rollback sent %v", got)
	}
	if commitIn(RollbackMessage("abc1234")) != "abc1234" {
		t.Error("a rolled-back PROD could not say which commit it runs")
	}
	if err := cf.Destroy(context.Background(), r, io.Discard); err == nil {
		t.Fatal("PROD's Worker was deleted")
	}
	got = nil
	if err := cf.Destroy(context.Background(), r.ForSlot("pr-3"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "DELETE /accounts/acc/workers/scripts/phim-pr-3") {
		t.Errorf("destroy sent %v", got)
	}
}

func TestAPreviewKeepsNoDomainAndNoDatabase(t *testing.T) {
	s := &Spec{Name: "phim", Static: "dist", Domain: "phim.bomclaw.org", Database: &Database{Engine: "sqlite", File: "app.db"}}
	r := s.Resolve("/p", "ch_phim").ForSlot("pr-12")
	if r.Name != "phim-pr-12" || r.Domain != "" || r.Database != nil || r.DBName != "" || !r.Preview {
		t.Errorf("preview = %+v", r)
	}
	if prod := s.Resolve("/p", "ch_phim").ForSlot(""); prod.Preview || prod.Domain == "" {
		t.Errorf("prod = %+v", prod)
	}
}

// A commit that cannot produce the site on its own is not published from a
// clean checkout: a served folder git never held, or a build that reads
// files git ignores, would go out broken and look like a success.
func TestACommitThatCannotStandAloneIsPublishedFromTheFolder(t *testing.T) {
	// Served folder never committed, nothing builds it.
	a := t.TempDir()
	gitT(t, a, "init", "-q", "-b", "main")
	write(t, filepath.Join(a, Manifest), `{"deploy":{"static":"public"}}`)
	gitT(t, a, "add", "-A")
	gitT(t, a, "commit", "-q", "-m", "one")
	write(t, filepath.Join(a, "public", "index.html"), "site")
	var log bytes.Buffer
	src, err := PrepareSource(context.Background(), a, SourceOptions{CacheDir: filepath.Join(t.TempDir(), "c"), Static: "public"}, &log)
	if err != nil || src.Mode != SourceWorkdir || !strings.Contains(src.Note, "public") {
		t.Fatalf("untracked static: %+v, %v\n%s", src, err, log.String())
	}
	// The same folder with a build command is the build's job: a commit build.
	src, err = PrepareSource(context.Background(), a, SourceOptions{CacheDir: filepath.Join(t.TempDir(), "c"), Static: "public", HasBuild: true}, io.Discard)
	if err != nil || src.Mode != SourceCommit {
		t.Fatalf("static with a build: %+v, %v", src, err)
	}

	// A build that reads ignored inputs. The usual ignored folders do not count.
	b := t.TempDir()
	gitT(t, b, "init", "-q", "-b", "main")
	write(t, filepath.Join(b, Manifest), `{"deploy":{"static":"dist","build":"make"}}`)
	write(t, filepath.Join(b, ".gitignore"), "node_modules\ndist\n.env\nclips/\ndata/app.db\n")
	gitT(t, b, "add", "-A")
	gitT(t, b, "commit", "-q", "-m", "one")
	write(t, filepath.Join(b, "node_modules", "x", "index.js"), "")
	write(t, filepath.Join(b, "dist", "index.html"), "")
	write(t, filepath.Join(b, ".env"), "K=1")
	write(t, filepath.Join(b, "data", "app.db"), "")
	o := SourceOptions{CacheDir: filepath.Join(t.TempDir(), "c"), Static: "dist", HasBuild: true, Outputs: []string{"data/app.db"}}
	src, err = PrepareSource(context.Background(), b, o, io.Discard)
	if err != nil || src.Mode != SourceCommit {
		t.Fatalf("only expected files ignored: %+v, %v", src, err)
	}
	write(t, filepath.Join(b, "clips", "a.mp4"), "video")
	o.CacheDir = filepath.Join(t.TempDir(), "c")
	src, err = PrepareSource(context.Background(), b, o, io.Discard)
	if err != nil || src.Mode != SourceWorkdir || !strings.Contains(src.Note, "clips/") {
		t.Fatalf("ignored build input: %+v, %v", src, err)
	}
	// Named explicitly (a push, a rollback's rebuild), the commit is what is built.
	o.Commit = gitT(t, b, "rev-parse", "HEAD")
	log.Reset()
	src, err = PrepareSource(context.Background(), b, o, &log)
	if err != nil || src.Mode != SourceCommit || !strings.Contains(log.String(), "warning") {
		t.Fatalf("explicit commit: %+v, %v\n%s", src, err, log.String())
	}
}
