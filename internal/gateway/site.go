package gateway

import (
	_ "embed"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
)

// The public site and the app, on one host.
//
//	/            landing: what BomClaw is, how work goes, pricing, sign up
//	/pricing     the same page, scrolled to the prices
//	/app/…       the dashboard SPA (built with base /app/)
//	/admin/…     the SPA's addresses before /app: 301 to /app/…, so a
//	             link already sent — in a room, a wiki page, Telegram, an
//	             invite email — still opens
//	/app/admin/… the panes before they moved up a level: 301 to /app/…
//
// Everything a program calls stays where it was: /api, /ws, /wiki, /project,
// /preview, the webhooks. The CLI, the browser extension, the tray and the
// agents never see the move.

// AppPrefix is where the dashboard lives.
const AppPrefix = "/app"

//go:embed site/landing.html
var landingHTML string

var landingTmpl = template.Must(template.New("landing").Funcs(template.FuncMap{
	"vnd": func(n int) string {
		if n == 0 {
			return "0đ"
		}
		s := strconv.Itoa(n)
		var b strings.Builder
		for i, c := range s {
			if i > 0 && (len(s)-i)%3 == 0 {
				b.WriteByte('.')
			}
			b.WriteRune(c)
		}
		return b.String() + "đ"
	},
}).Parse(landingHTML))

// legacyAppPath reports whether p is one of the SPA's addresses from before
// /app.
func legacyAppPath(p string) bool {
	for _, pre := range []string{"/admin", "/files/", "/invite/", "/reset/", "/chat"} {
		if p == strings.TrimSuffix(pre, "/") || strings.HasPrefix(p, pre) {
			return true
		}
	}
	return p == "/status" || p == "/login" || p == "/signup"
}

// SiteHandler serves the landing page, the SPA under /app, and the redirects.
func SiteHandler(dashboardDir string) http.Handler {
	files := http.FileServer(http.Dir(dashboardDir))
	exists := func(rel string) bool {
		if rel == "" || strings.Contains(rel, "..") {
			return false
		}
		st, err := os.Stat(filepath.Join(dashboardDir, filepath.FromSlash(rel)))
		return err == nil && !st.IsDir()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/" || p == "/pricing":
			var public []coord.Plan
			for _, pl := range coord.Plans {
				if pl.Public {
					public = append(public, pl)
				}
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if err := landingTmpl.Execute(w, map[string]any{"Plans": public, "App": AppPrefix}); err != nil {
				log.Printf("site: landing: %v", err)
			}
		case p == AppPrefix:
			http.Redirect(w, r, AppPrefix+"/", http.StatusMovedPermanently)
		case strings.HasPrefix(p, AppPrefix+"/admin/"):
			http.Redirect(w, r, withQuery(AppPrefix+strings.TrimPrefix(p, AppPrefix+"/admin"), r), http.StatusMovedPermanently)
		case strings.HasPrefix(p, AppPrefix+"/"):
			rel := strings.TrimPrefix(p, AppPrefix+"/")
			r2 := r.Clone(r.Context())
			if exists(rel) {
				r2.URL.Path = "/" + rel
			} else {
				// Client-side route: the SPA reads the address itself.
				r2.URL.Path = "/"
				w.Header().Set("Cache-Control", "no-cache")
			}
			files.ServeHTTP(w, r2)
		case legacyAppPath(p):
			target := AppPrefix + p
			if strings.HasPrefix(p, "/admin/") {
				target = AppPrefix + strings.TrimPrefix(p, "/admin")
			}
			http.Redirect(w, r, withQuery(target, r), http.StatusMovedPermanently)
		case exists(strings.TrimPrefix(p, "/")):
			// favicon.ico, robots.txt and the like at the root.
			files.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

// withQuery keeps a redirected address's query string.
func withQuery(target string, r *http.Request) string {
	if r.URL.RawQuery != "" {
		return target + "?" + r.URL.RawQuery
	}
	return target
}
