package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
