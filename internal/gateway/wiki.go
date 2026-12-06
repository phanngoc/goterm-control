package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// A project's wiki: listed, read and saved over channels.wiki, hosted over
// /wiki/<channel>/<page>. The pages are rows in the shared database — see
// coord/wiki.go.

// WikiPrefix is the route hosted pages are served under.
const WikiPrefix = "/wiki/"

type wikiParams struct {
	ChannelID string  `json:"channel_id"`
	Op        string  `json:"op"` // list | read | save | delete | rename | history | version | import_artifact
	Path      string  `json:"path,omitempty"`
	To        string  `json:"to,omitempty"`
	Body      *string `json:"body,omitempty"`
	BaseMtime string  `json:"base_mtime,omitempty"`
	Version   int     `json:"version,omitempty"` // for op version
	// For op import_artifact: the artifact whose bytes become the page, and
	// the kind (plan | doc) that names it when Path is empty.
	ArtifactID string `json:"artifact_id,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Title      string `json:"title,omitempty"`
	// For op save: the files the page describes (see coord.WikiMeta).
	Covers []string `json:"covers,omitempty"`
	// For ops search and ask: what was typed.
	Q string `json:"q,omitempty"`
	// For op code_gen: only refresh the generated pages that are out of date.
	Refresh bool `json:"refresh,omitempty"`
}

func handleChannelWiki(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	return handleChannelWikiCtx(context.Background(), deps, params)
}

func handleChannelWikiCtx(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p wikiParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ChannelID == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	switch p.Op {
	case "", "list":
		pages, err := deps.Coord.ListWiki(p.ChannelID)
		if err != nil {
			return nil, err
		}
		markStale(deps, p.ChannelID, pages)
		return json.Marshal(map[string]any{"pages": pages, "storage": "database", "base_url": WikiPrefix + p.ChannelID + "/"})
	case "read":
		body, mtime, err := deps.Coord.ReadWiki(p.ChannelID, p.Path)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"path": p.Path, "body": body, "mtime": mtime, "format": coord.WikiFormat(p.Path)}
		// Who made it, who changed it last, which version: the byline a page
		// is read under.
		if info, err := deps.Coord.WikiInfo(p.ChannelID, p.Path); err == nil {
			out["page"] = info
		}
		if st := deps.Coord.WikiPageStale(p.ChannelID, p.Path); st != nil {
			out["stale"] = st
		}
		return json.Marshal(out)
	case "history":
		versions, err := deps.Coord.WikiHistory(p.ChannelID, p.Path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.Path, "versions": versions})
	case "version":
		body, v, err := deps.Coord.ReadWikiVersion(p.ChannelID, p.Path, p.Version)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.Path, "body": string(body), "version": v, "format": coord.WikiFormat(p.Path)})
	case "save":
		if p.Body == nil {
			return nil, fmt.Errorf("body is required to save")
		}
		mtime, err := deps.Coord.WriteWikiMeta(p.ChannelID, p.Path, *p.Body, p.BaseMtime, wikiAuthor(ctx), coord.WikiMeta{Covers: p.Covers})
		if err != nil {
			return nil, err
		}
		out := map[string]any{"path": p.Path, "mtime": mtime, "saved": true}
		if info, err := deps.Coord.WikiInfo(p.ChannelID, p.Path); err == nil {
			out["page"] = info
		}
		return json.Marshal(out)
	case "import_artifact":
		// A task's report kept in its room's wiki. Copied here rather than in
		// the browser because the browser only ever sees the first 256 KB of
		// an artifact, and an HTML doc with its pictures inlined is bigger.
		a, err := deps.Coord.GetArtifact(p.ArtifactID)
		if err != nil {
			return nil, err
		}
		if a.Kind == coord.ArtifactLink {
			return nil, fmt.Errorf("%s is a link, not a document", a.ID)
		}
		// Only into the room the work was done for: whoever may write this
		// room's wiki may not thereby read another room's output.
		t, err := deps.Coord.GetTask(a.TaskID)
		if err != nil || t.ChannelID != p.ChannelID {
			return nil, fmt.Errorf("%s belongs to another room's task", a.ID)
		}
		body, err := deps.Coord.ReadArtifact(a.ID)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
			// A picture, a video, a spreadsheet: it stays an artifact.
			return nil, fmt.Errorf("%s is not a text document (md, html…) — it stays an artifact", a.ID)
		}
		page := p.Path
		if page == "" {
			// The artifact's title names the page — unless it is only a file
			// name ("index.html"), when the page's own heading says more.
			title, name := p.Title, a.Title
			if title == "" && coord.WikiFormat(a.Title) == "other" {
				title = a.Title
			}
			if path.Ext(name) == "" && path.Ext(a.Path) != "" {
				name = a.Path
			}
			if page, err = coord.SuggestWikiPath(p.Kind, title, name, body); err != nil {
				return nil, err
			}
		}
		mtime, err := deps.Coord.WriteWiki(p.ChannelID, page, string(body), "", "owner")
		if err != nil {
			return nil, err
		}
		out := map[string]any{"path": page, "mtime": mtime, "saved": true}
		if info, err := deps.Coord.WikiInfo(p.ChannelID, page); err == nil {
			out["page"] = info
		}
		return json.Marshal(out)
	case "delete":
		if err := deps.Coord.DeleteWiki(p.ChannelID, p.Path); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.Path, "done": true})
	case "rename":
		if err := deps.Coord.RenameWiki(p.ChannelID, p.Path, p.To); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"path": p.To, "done": true})
	case "search", "ask", "links", "code_gen":
		return handleWikiKnowledge(ctx, deps, p)
	}
	return nil, fmt.Errorf("unknown op %q", p.Op)
}

var wikiMarkdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// WikiHandler hosts a room's pages: /wiki/<channel>/ is an index, a .md page
// is rendered to HTML (?raw=1 for the source), anything else is served as is.
//
// Every response is sandboxed (CSP sandbox, no same-origin): a page an agent
// wrote can run its own scripts, but cannot act as the person signed in to
// the dashboard on this origin.
func WikiHandler(deps Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if deps.Coord == nil {
			http.Error(w, "no coordination database", http.StatusServiceUnavailable)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, WikiPrefix)
		channelID, rel, _ := strings.Cut(rest, "/")
		if channelID == "" {
			http.Error(w, "usage: "+WikiPrefix+"<channel-id>/<page>", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Security-Policy",
			"sandbox allow-scripts allow-popups allow-forms allow-modals allow-downloads; frame-ancestors 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if rel == "" || strings.HasSuffix(rel, "/") {
			serveWikiIndex(w, r, deps, channelID, rel)
			return
		}
		body, mtime, err := deps.Coord.ReadWikiBytes(channelID, rel)
		if v, verr := strconv.Atoi(r.URL.Query().Get("v")); verr == nil && v > 0 && err == nil {
			// An earlier version, for the page's history: read as it was.
			var ver coord.WikiVersion
			body, ver, err = deps.Coord.ReadWikiVersion(channelID, rel, v)
			mtime = ver.UpdatedAt
		}
		if errors.Is(err, coord.ErrWikiNotFound) {
			// A folder of pages, asked for without its slash.
			if pages, lerr := deps.Coord.ListWiki(channelID); lerr == nil {
				for _, p := range pages {
					if strings.HasPrefix(p.Path, strings.Trim(rel, "/")+"/") {
						http.Redirect(w, r, r.URL.Path+"/", http.StatusFound)
						return
					}
				}
			}
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if coord.WikiFormat(rel) == "md" && r.URL.Query().Get("raw") == "" {
			var out bytes.Buffer
			body = []byte(hostedWikiLinks(deps.Coord, channelID, string(body)))
			if err := wikiMarkdown.Convert(body, &out); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			title := strings.TrimSuffix(rel[strings.LastIndex(rel, "/")+1:], ".md")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, wikiPageHead, html.EscapeString(title))
			w.Write(out.Bytes())
			if bytes.Contains(out.Bytes(), []byte(`class="language-mermaid"`)) {
				fmt.Fprint(w, mermaidScript)
			}
			fmt.Fprint(w, `</article></body></html>`)
			return
		}
		ctype := mime.TypeByExtension(path.Ext(rel))
		switch coord.WikiFormat(rel) {
		case "md", "txt", "csv":
			ctype = "text/plain; charset=utf-8"
		case "html":
			ctype = "text/html; charset=utf-8"
		case "json":
			ctype = "application/json; charset=utf-8"
		}
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ctype)
		modified, _ := time.Parse(time.RFC3339Nano, mtime)
		http.ServeContent(w, r, path.Base(rel), modified, bytes.NewReader(body))
	}
}

func serveWikiIndex(w http.ResponseWriter, r *http.Request, deps Deps, channelID, rel string) {
	pages, err := deps.Coord.ListWiki(channelID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	prefix := strings.Trim(rel, "/")
	if prefix != "" {
		prefix += "/"
	}
	name := channelID
	if c, err := deps.Coord.GetChannel(channelID); err == nil && c.Name != "" {
		name = c.Name
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, wikiPageHead, "Wiki · "+html.EscapeString(name))
	fmt.Fprintf(w, "<h1>Wiki · %s</h1><ul>", html.EscapeString(name))
	n := 0
	for _, p := range pages {
		if !strings.HasPrefix(p.Path, prefix) || p.Format == "other" {
			continue
		}
		n++
		fmt.Fprintf(w, `<li><a href="%s%s/%s">%s</a> <small>%s · %s</small></li>`,
			WikiPrefix, channelID, escapePath(p.Path), html.EscapeString(p.Title),
			html.EscapeString(p.Path), p.Mtime[:10])
	}
	if n == 0 {
		fmt.Fprint(w, "<li><em>Chưa có trang nào.</em></li>")
	}
	fmt.Fprint(w, `</ul></article></body></html>`)
}

// hostedWikiLinks turns [[links]] into markdown links to the hosted pages;
// one to a page that does not exist yet is struck through.
func hostedWikiLinks(db *coord.DB, channelID, body string) string {
	return coord.RewriteWikiLinks(body, func(target, label string) string {
		anchor := ""
		if i := strings.IndexByte(target, '#'); i >= 0 {
			anchor = target[i:]
		}
		if label == "" {
			label = strings.TrimSuffix(target, anchor)
		}
		label = strings.NewReplacer("[", `\[`, "]", `\]`).Replace(label)
		dst, ok := db.ResolveWikiLink(channelID, target)
		if !ok || dst == "" {
			return "~~" + label + "~~"
		}
		return "[" + label + "](" + WikiPrefix + channelID + "/" + escapePath(dst) + anchor + ")"
	})
}

// mermaidScript draws the page's ```mermaid blocks, with a pinned build (the
// dashboard's is the same version). The page is sandboxed with no origin, so
// the script can only draw.
const mermaidScript = `<script type="module">
import mermaid from 'https://cdn.jsdelivr.net/npm/mermaid@11.17.2/dist/mermaid.esm.min.mjs';
for (const c of document.querySelectorAll('pre > code.language-mermaid')) {
  const d = document.createElement('pre'); d.className = 'mermaid'; d.textContent = c.textContent; c.parentElement.replaceWith(d);
}
mermaid.initialize({startOnLoad: false, securityLevel: 'strict',
  theme: matchMedia('(prefers-color-scheme: light)').matches ? 'default' : 'dark'});
await mermaid.run();
</script>`

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = strings.ReplaceAll(html.EscapeString(s), " ", "%20")
	}
	return strings.Join(segs, "/")
}

const wikiPageHead = `<!doctype html><html lang="vi"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>
<style>
:root{color-scheme:dark}
body{margin:0;background:#0b0f17;color:#e5e7eb;font:16px/1.65 -apple-system,"Segoe UI",Roboto,sans-serif}
article{max-width:860px;margin:0 auto;padding:32px 20px 80px}
h1,h2,h3{line-height:1.3;color:#f3f4f6}h1{font-size:1.8em}h2{border-bottom:1px solid #1f2937;padding-bottom:.3em}
a{color:#7dd3fc}code{background:#1f2937;padding:.1em .35em;border-radius:4px;font-size:.9em;color:#c4b5fd}
pre{background:#111827;padding:12px 14px;border-radius:8px;overflow:auto}pre code{background:none;padding:0;color:#e5e7eb}
table{border-collapse:collapse;display:block;overflow:auto}th,td{border:1px solid #374151;padding:6px 10px}th{background:#111827}
blockquote{margin:0;padding:0 1em;border-left:3px solid #4b5563;color:#9ca3af}img{max-width:100%%}
small{color:#6b7280}li{margin:.3em 0}hr{border:0;border-top:1px solid #1f2937}
@media (prefers-color-scheme:light){:root{color-scheme:light}body{background:#fff;color:#1f2937}
h1,h2,h3{color:#111827}h2{border-color:#e5e7eb}a{color:#0369a1}code{background:#f3f4f6;color:#6d28d9}
pre{background:#f9fafb}pre code{color:#1f2937}th,td{border-color:#d1d5db}th{background:#f3f4f6}hr{border-color:#e5e7eb}}
</style></head><body><article>`
