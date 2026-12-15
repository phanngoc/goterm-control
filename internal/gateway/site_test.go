package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheSiteServesTheLandingTheAppAndRedirectsOldLinks(t *testing.T) {
	dist := t.TempDir()
	os.WriteFile(filepath.Join(dist, "index.html"), []byte("<html>app</html>"), 0o644)
	os.MkdirAll(filepath.Join(dist, "assets"), 0o755)
	os.WriteFile(filepath.Join(dist, "assets", "x.js"), []byte("js"), 0o644)
	h := SiteHandler(dist)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	if w := get("/"); w.Code != 200 || !strings.Contains(w.Body.String(), "/app/signup") || !strings.Contains(w.Body.String(), "490.000đ") {
		t.Errorf("landing: %d, signup link or prices missing", w.Code)
	}
	if w := get("/app/messages/ch_x"); w.Code != 200 || !strings.Contains(w.Body.String(), "app") {
		t.Errorf("an app route did not get the SPA: %d", w.Code)
	}
	if w := get("/app/assets/x.js"); w.Body.String() != "js" {
		t.Errorf("an asset under /app was not served: %q", w.Body.String())
	}
	for from, to := range map[string]string{
		"/admin/wiki/ch_a/docs/p.html": "/app/wiki/ch_a/docs/p.html",
		"/app/admin/tasks/t_1?x=1":     "/app/tasks/t_1?x=1",
		"/files/ch_a/x.go?code=1":      "/app/files/ch_a/x.go?code=1",
		"/invite/tok":                  "/app/invite/tok",
		"/reset/tok":                   "/app/reset/tok",
		"/app":                         "/app/",
	} {
		w := get(from)
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != to {
			t.Errorf("%s → %d %s, want 301 %s", from, w.Code, w.Header().Get("Location"), to)
		}
	}
	if w := get("/nothing-here"); w.Code != http.StatusNotFound {
		t.Errorf("an unknown path: %d, want 404", w.Code)
	}
}
