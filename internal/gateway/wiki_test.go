package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

func TestWikiRPCAndHosting(t *testing.T) {
	db := testCoordDB(t)
	p, err := db.CreateProject("docs", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{Coord: db}
	rpc := func(params map[string]any) map[string]any {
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

	rpc(map[string]any{"op": "save", "path": "gdd.md", "body": "# Thiết kế\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n<script>alert(1)</script>"})
	rpc(map[string]any{"op": "save", "path": "page.html", "body": "<!doctype html><title>Trang</title><p>hi</p>"})
	list := rpc(map[string]any{"op": "list"})
	if pages, _ := list["pages"].([]any); len(pages) != 2 {
		t.Fatalf("list: %v", list)
	}
	if got := rpc(map[string]any{"op": "read", "path": "gdd.md"}); !strings.HasPrefix(got["body"].(string), "# Thiết kế") {
		t.Fatalf("read: %v", got)
	}

	host := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		WikiHandler(deps)(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	md := host(WikiPrefix + p.ID + "/gdd.md")
	body := md.Body.String()
	if md.Code != 200 || !strings.Contains(body, "<table>") || !strings.Contains(body, "<h1>Thiết kế</h1>") {
		t.Fatalf("md not rendered: %d %s", md.Code, body)
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatal("raw HTML in markdown passed through")
	}
	if !strings.Contains(md.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("hosted page is not sandboxed")
	}
	if raw := host(WikiPrefix + p.ID + "/gdd.md?raw=1"); !strings.HasPrefix(raw.Body.String(), "# Thiết kế") {
		t.Fatalf("raw: %s", raw.Body)
	}
	if h := host(WikiPrefix + p.ID + "/page.html"); !strings.Contains(h.Body.String(), "<p>hi</p>") {
		t.Fatalf("html: %s", h.Body)
	}
	if idx := host(WikiPrefix + p.ID + "/"); !strings.Contains(idx.Body.String(), "Trang") || !strings.Contains(idx.Body.String(), "gdd.md") {
		t.Fatalf("index: %s", idx.Body)
	}
	if bad := host(WikiPrefix + p.ID + "/../AGENTS.md"); bad.Code == 200 {
		t.Fatalf("escaped the wiki: %d", bad.Code)
	}
}

// A page is read with its byline and history, and an earlier version can be
// read back over RPC and opened hosted with ?v=N.
func TestWikiHistoryOverRPCAndHosting(t *testing.T) {
	db := testCoordDB(t)
	p, err := db.CreateProject("plans", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{Coord: db}
	rpc := func(params map[string]any) map[string]any {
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
	rpc(map[string]any{"op": "save", "path": "docs/spec.html", "body": "<!doctype html><title>Spec</title><p>one</p>"})
	saved := rpc(map[string]any{"op": "save", "path": "docs/spec.html", "body": "<!doctype html><title>Spec</title><p>two</p>"})
	if pg, _ := saved["page"].(map[string]any); pg["version"] != float64(2) {
		t.Fatalf("save did not report the version: %v", saved)
	}
	read := rpc(map[string]any{"op": "read", "path": "docs/spec.html"})
	pg, _ := read["page"].(map[string]any)
	if pg["title"] != "Spec" || pg["version"] != float64(2) || pg["created_by"] != "owner" {
		t.Fatalf("read byline: %v", read)
	}
	hist := rpc(map[string]any{"op": "history", "path": "docs/spec.html"})
	if vs, _ := hist["versions"].([]any); len(vs) != 2 {
		t.Fatalf("history: %v", hist)
	}
	v1 := rpc(map[string]any{"op": "version", "path": "docs/spec.html", "version": 1})
	if !strings.Contains(v1["body"].(string), "<p>one</p>") {
		t.Fatalf("version 1: %v", v1)
	}

	w := httptest.NewRecorder()
	WikiHandler(deps)(w, httptest.NewRequest(http.MethodGet, WikiPrefix+p.ID+"/docs/spec.html?v=1", nil))
	if !strings.Contains(w.Body.String(), "<p>one</p>") {
		t.Fatalf("hosted v1: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	WikiHandler(deps)(w, httptest.NewRequest(http.MethodGet, WikiPrefix+p.ID+"/docs/spec.html?v=7", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing version served: %d", w.Code)
	}
}

// A task's report goes into its own room's wiki whole — not the 256 KB the
// browser sees — and never into another room's.
func TestWikiImportsATaskArtifact(t *testing.T) {
	db := testCoordDB(t)
	db.SetArtifactsDir(t.TempDir())
	room, err := db.CreateProject("plans", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.CreateProject("other", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateTask(coord.NewTask{CreatedBy: "owner", Title: "viết tài liệu", ChannelID: room.ID})
	if err != nil {
		t.Fatal(err)
	}
	big := "<!doctype html><html><head><title>Kiến trúc dữ liệu</title></head><body>" +
		strings.Repeat("<p>đoạn văn</p>", 30000) + "</body></html>"
	a, err := db.PutArtifact(coord.NewArtifact{TaskID: task.ID, Kind: coord.ArtifactDocument,
		Title: "index.html", Content: []byte(big), CreatedBy: "bomclaw"})
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{Coord: db}
	call := func(ch string, params map[string]any) (map[string]any, error) {
		params["channel_id"] = ch
		raw, _ := json.Marshal(params)
		out, err := handleChannelWiki(deps, raw)
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		return m, err
	}
	got, err := call(room.ID, map[string]any{"op": "import_artifact", "artifact_id": a.ID, "kind": "doc"})
	if err != nil {
		t.Fatal(err)
	}
	if got["path"] != "docs/kien-truc-du-lieu.html" {
		t.Fatalf("named %v", got["path"])
	}
	body, _, err := db.ReadWiki(room.ID, "docs/kien-truc-du-lieu.html")
	if err != nil || len(body) != len(big) {
		t.Fatalf("page is %d bytes, artifact %d: %v", len(body), len(big), err)
	}
	if _, err := call(other.ID, map[string]any{"op": "import_artifact", "artifact_id": a.ID}); err == nil {
		t.Fatal("an artifact went into another room's wiki")
	}
}
