package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/safefs"
)

// Files dropped or pasted into a dashboard message box.
//
// Telegram already delivers a photo to an agent as a file on disk plus a line
// telling it to Read that path; the dashboard does the same. The browser
// POSTs the file here, gets back an absolute path under ~/goterm-shared/uploads
// — the one folder every agent's sandbox may read, whichever gateway took the
// upload — and the message carries that path. GET serves the same file back so
// the room can show the picture instead of only its name.

// UploadsPrefix is the route this is mounted at.
const UploadsPrefix = "/api/uploads/"

// MaxUploadBytes caps one file. A screenshot is a few MB; this leaves room for
// a phone photo without letting a stray drop of a video fill the disk.
const MaxUploadBytes = 25 << 20

// UploadsDir is where dropped files land.
func UploadsDir() string { return coord.DefaultUploadsDir() }

// uploadWorkspacePrefix marks a customer workspace's upload in a URL:
// /api/uploads/w/<workspace>/<day>/<file>. The operator's keep the old
// /api/uploads/<day>/<file>.
const uploadWorkspacePrefix = "w/"

type uploadResult struct {
	Path string `json:"path"` // absolute, for the agent
	URL  string `json:"url"`  // for the browser
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

// UploadsHandler takes POST /api/uploads/ (raw body, file name in the
// X-Filename header) and serves GET /api/uploads/<day>/<file>.
// UploadsHandler saves and serves dropped files. A file belongs to a
// workspace and lands in that workspace's tree (coord/layout.go), where only
// its own agents' sandboxes reach it; only that workspace's members (and the
// operator) can fetch it back. db nil keeps everything in dir, as before
// workspaces existed.
func UploadsHandler(dir string, db *coord.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			target, prefix, err := uploadTarget(r, dir, db)
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			saveUpload(w, r, target, prefix)
		case http.MethodGet, http.MethodHead:
			serveUpload(w, r, dir, db)
		default:
			http.Error(w, "GET or POST", http.StatusMethodNotAllowed)
		}
	}
}

// uploadTarget is the folder a dropped file goes in and the URL prefix it is
// served under: the workspace of the room it is dropped in (X-Channel), or
// the sender's own workspace.
func uploadTarget(r *http.Request, dir string, db *coord.DB) (string, string, error) {
	if db == nil {
		return dir, "", nil
	}
	id := auth.IdentityFrom(r.Context())
	ws := coord.DefaultWorkspaceID
	if ch := strings.TrimSpace(r.Header.Get("X-Channel")); ch != "" {
		w, err := db.ChannelWorkspace(ch)
		if err != nil {
			return "", "", fmt.Errorf("no room %s", ch)
		}
		if id != nil && !id.PlatformAdmin {
			ok, err := db.CanReadChannel(ch, id.AccountID)
			if err != nil || !ok {
				return "", "", fmt.Errorf("you are not in %s", ch)
			}
		}
		ws = w
	} else if id != nil && !id.PlatformAdmin && id.WorkspaceID != "" {
		ws = id.WorkspaceID
	}
	if id != nil && !id.PlatformAdmin && !uploadMember(r.Context(), db, ws, id) {
		return "", "", fmt.Errorf("you are not in workspace %s", ws)
	}
	l, err := db.WorkspaceLayout(ws)
	if err != nil {
		return "", "", err
	}
	if !l.Isolated() {
		return dir, "", nil
	}
	if err := l.Ensure(); err != nil {
		return "", "", err
	}
	return l.Uploads, uploadWorkspacePrefix + ws + "/", nil
}

// uploadMember reports whether a login belongs to workspace ws.
func uploadMember(_ context.Context, db *coord.DB, ws string, id *auth.Identity) bool {
	role, err := db.WorkspaceRole(ws, coord.MemberUser, id.AccountID)
	return err == nil && role != ""
}

func saveUpload(w http.ResponseWriter, r *http.Request, dir, prefix string) {
	name := uploadName(r.Header.Get("X-Filename"))
	if r.ContentLength > MaxUploadBytes {
		http.Error(w, "file too large (max 25 MB)", http.StatusRequestEntityTooLarge)
		return
	}
	day := time.Now().Format("2006-01-02")
	dayDir := filepath.Join(dir, day)
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	file := hex.EncodeToString(rnd[:]) + "_" + name
	full := filepath.Join(dayDir, file)

	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, MaxUploadBytes+1))
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && n > MaxUploadBytes {
		_ = os.Remove(full)
		http.Error(w, "file too large (max 25 MB)", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil || n == 0 {
		_ = os.Remove(full)
		if err == nil {
			http.Error(w, "empty file", http.StatusBadRequest)
		} else {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(uploadResult{
		Path: full,
		URL:  UploadsPrefix + prefix + day + "/" + url.PathEscape(file),
		Name: name,
		Size: n,
		Type: r.Header.Get("Content-Type"),
	})
}

func serveUpload(w http.ResponseWriter, r *http.Request, dir string, db *coord.DB) {
	rel := strings.TrimPrefix(r.URL.Path, UploadsPrefix)
	// base/sub: the file is opened as sub/<day>/<file> inside base, so a
	// link an agent left in a workspace's uploads cannot lead out of it.
	base, sub := dir, "."
	// Whose file: a customer workspace's under w/<id>/, else the operator's.
	ws := coord.DefaultWorkspaceID
	if strings.HasPrefix(rel, uploadWorkspacePrefix) {
		rest := strings.TrimPrefix(rel, uploadWorkspacePrefix)
		i := strings.IndexByte(rest, '/')
		if i <= 0 || db == nil {
			http.NotFound(w, r)
			return
		}
		ws, rel = rest[:i], rest[i+1:]
		l, err := db.WorkspaceLayout(ws)
		if err != nil || !l.Isolated() {
			http.NotFound(w, r)
			return
		}
		dir = l.Uploads
		// The workspace's root is the folder its sandbox cannot replace;
		// uploads/ below it can be swapped for a link, like any of its files.
		if rel, err := filepath.Rel(l.Root, l.Uploads); err == nil {
			base, sub = l.Root, rel
		}
	}
	if db != nil {
		if id := auth.IdentityFrom(r.Context()); id != nil && !id.PlatformAdmin && !uploadMember(r.Context(), db, ws, id) {
			// Not "forbidden": a file of another workspace does not exist
			// for this login.
			http.NotFound(w, r)
			return
		}
	}
	// Exactly <day>/<file>: no listing, no climbing out.
	parts := strings.Split(rel, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" ||
		strings.HasPrefix(parts[0], ".") || strings.HasPrefix(parts[1], ".") ||
		path.Clean(rel) != rel {
		http.NotFound(w, r)
		return
	}
	// Opened through the workspace's root, not by path: an agent can write
	// <ws>/uploads/<day>/x as a link to the gateway's own files, and the
	// dashboard would serve the target to any member (byo-agents.md, H2).
	f, st, err := safefs.Open(base, filepath.Join(sub, parts[0], parts[1]))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	// A dropped .html or .svg must not run as a page on the dashboard's origin.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, parts[1], st.ModTime(), f)
}

// uploadName keeps a sender's file name readable but harmless: no directory
// parts, no leading dot, only safe characters, and not too long.
func uploadName(s string) string {
	if dec, err := url.QueryUnescape(s); err == nil {
		s = dec
	}
	s = filepath.Base(strings.ReplaceAll(s, "\\", "/"))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('_')
		}
	}
	out := strings.TrimLeft(b.String(), "._")
	if len(out) > 80 {
		ext := filepath.Ext(out)
		if len(ext) > 10 {
			ext = ""
		}
		out = out[:80-len(ext)] + ext
	}
	if out == "" || out == "/" {
		out = "file"
	}
	return out
}
