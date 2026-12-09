package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// A file dropped in a customer's room lands in that workspace's tree, where
// its sandboxed agents read it, and only its members fetch it back.
func TestUploadStaysInItsWorkspace(t *testing.T) {
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(dir, "ws")
	coord.SetWorkspacesRoot(root)
	defer coord.SetWorkspacesRoot("")
	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", PasswordHash: "x"})
	bo, _ := db.CreateAccount(coord.NewAccount{Username: "bo", PasswordHash: "x"})
	acme, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateWorkspace("Other", "", bo.ID); err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateChannelIn(acme.ID, "general", coord.ChannelPublic, "", an.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(dir, "shared-uploads")
	h := UploadsHandler(shared, db)
	as := func(r *http.Request, a *coord.Account) *http.Request {
		return r.WithContext(auth.WithIdentity(r.Context(), &auth.Identity{AccountID: a.ID, Username: a.Username}))
	}

	post := httptest.NewRequest(http.MethodPost, UploadsPrefix, strings.NewReader("data"))
	post.Header.Set("X-Filename", "a.txt")
	post.Header.Set("X-Channel", room.ID)
	rec := httptest.NewRecorder()
	h(rec, as(post, an))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body)
	}
	var res uploadResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if want := filepath.Join(root, acme.ID, "uploads") + string(filepath.Separator); !strings.HasPrefix(res.Path, want) {
		t.Fatalf("saved at %s, want under %s", res.Path, want)
	}
	if !strings.HasPrefix(res.URL, UploadsPrefix+"w/"+acme.ID+"/") {
		t.Fatalf("url %s", res.URL)
	}

	get := func(a *coord.Account) int {
		rec := httptest.NewRecorder()
		h(rec, as(httptest.NewRequest(http.MethodGet, res.URL, nil), a))
		return rec.Code
	}
	if c := get(an); c != http.StatusOK {
		t.Fatalf("member GET: %d", c)
	}
	if c := get(bo); c != http.StatusNotFound {
		t.Fatalf("another workspace's login fetched it: %d", c)
	}

	// Dropping into a room one is not in is refused.
	post2 := httptest.NewRequest(http.MethodPost, UploadsPrefix, strings.NewReader("x"))
	post2.Header.Set("X-Filename", "b.txt")
	post2.Header.Set("X-Channel", room.ID)
	rec = httptest.NewRecorder()
	h(rec, as(post2, bo))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("outsider POST: %d", rec.Code)
	}
}

// An agent writes its workspace's uploads/ from inside its sandbox; a link it
// leaves there must not make the dashboard serve the gateway's own files to
// the workspace's members (docs/design/byo-agents.md, H2).
func TestUploadDoesNotFollowLinksOut(t *testing.T) {
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(dir, "ws")
	coord.SetWorkspacesRoot(root)
	defer coord.SetWorkspacesRoot("")
	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", PasswordHash: "x"})
	acme, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	l, err := db.WorkspaceLayout(acme.ID)
	if err != nil || !l.Isolated() {
		t.Fatalf("layout: %+v %v", l, err)
	}
	secret := filepath.Join(dir, "secret.env")
	if err := os.WriteFile(secret, []byte("TELEGRAM_TOKEN=x"), 0o600); err != nil {
		t.Fatal(err)
	}
	day := filepath.Join(l.Uploads, "2026-12-08")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(day, "x.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(day, "ok.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := UploadsHandler(filepath.Join(dir, "shared-uploads"), db)
	get := func(name string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, UploadsPrefix+"w/"+acme.ID+"/2026-12-08/"+name, nil)
		r = r.WithContext(auth.WithIdentity(r.Context(), &auth.Identity{AccountID: an.ID, Username: an.Username}))
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec
	}
	if rec := get("ok.txt"); rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("a real upload: %d %q", rec.Code, rec.Body)
	}
	if rec := get("x.txt"); rec.Code == http.StatusOK {
		t.Fatalf("a link out was served: %q", rec.Body)
	}
	// uploads/ itself swapped for a link to the gateway's folder.
	if err := os.RemoveAll(l.Uploads); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "gw", "2026-12-08"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "gw", "2026-12-08", "coord.db"), []byte("all"), 0o600)
	if err := os.Symlink(filepath.Join(dir, "gw"), l.Uploads); err != nil {
		t.Fatal(err)
	}
	if rec := get("coord.db"); rec.Code == http.StatusOK {
		t.Fatalf("uploads/ as a link served %q", rec.Body)
	}
}
