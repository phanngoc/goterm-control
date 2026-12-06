package coord

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Every project has a wiki: documents — markdown, HTML, plain text, and the
// pictures they show — that people and agents keep, read in the dashboard and
// open as hosted pages.
//
// The pages are rows in the shared database, owned by the project (its room).
// They used to be files in <project>/wiki/, which meant a wiki existed only on
// the disk of whoever had that folder, could not be listed or searched with
// the rest of the project, and was overwritten by a stray `git checkout`.
// Rows are read the same way by every agent and the dashboard, and a save
// that races another is caught instead of silently lost.
//
// A wiki that still has files from before is imported the first time it is
// opened. The files are left where they were; the database is the wiki now.

// DashboardURLKey is the meta key the dashboard records its public address
// under, e.g. "https://bot.bomclaw.org", so a link to a page can be printed by
// a process that has no config of its own to read it from.
const DashboardURLKey = "dashboard_url"

// WikiPageURL is where a person reads a page in the dashboard:
// <dashboard>/app/admin/wiki/<room>/<path>. Relative when the dashboard has not
// said where it is.
func (db *DB) WikiPageURL(channelID, rel string) string {
	base := strings.TrimRight(os.Getenv("BOMCLAW_DASHBOARD_URL"), "/")
	if base == "" {
		base = strings.TrimRight(db.Meta(DashboardURLKey), "/")
	}
	u := base + "/app/admin/wiki/" + url.PathEscape(channelID)
	if rel = strings.Trim(rel, "/"); rel != "" {
		segs := strings.Split(rel, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		u += "/" + strings.Join(segs, "/")
	}
	return u
}

// WikiFolder is where a project kept its wiki before the database did.
const WikiFolder = "wiki"

// wikiMaxBytes bounds one page. A long report is ~100 KB; a page past 2 MB is
// something else (a data dump, a bundle) and belongs in artifacts.
const wikiMaxBytes = 2 << 20

// WikiPage is one document in a project's wiki.
type WikiPage struct {
	Path      string `json:"path"`   // slash-separated, e.g. design/gdd.md
	Title     string `json:"title"`  // first heading or <title>, else the file name
	Format    string `json:"format"` // md | html | txt | json | csv | other
	Bytes     int64  `json:"bytes"`
	Mtime     string `json:"mtime"` // when it last changed; the save-conflict token
	UpdatedBy string `json:"updated_by,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	// Version counts the saves that changed the page: 1 when it is created,
	// one more each time its body changes. Earlier versions are kept (see
	// WikiHistory), so a plan re-uploaded over itself can still be compared
	// with what it said yesterday.
	Version int `json:"version"`
	// Generated names the generator that owns the page ("code"); empty for
	// a page people and agents write.
	Generated string `json:"generated,omitempty"`
	// Stale is set by whoever lists the wiki with a checkout to compare
	// against (see wikigit.go); the database does not store it.
	Stale *WikiStale `json:"stale,omitempty"`
}

// WikiVersion is one saved state of a page, for its history.
type WikiVersion struct {
	Version   int    `json:"version"`
	Title     string `json:"title"`
	Bytes     int64  `json:"bytes"`
	UpdatedBy string `json:"updated_by,omitempty"`
	UpdatedAt string `json:"updated_at"`
	Current   bool   `json:"current,omitempty"`
}

// wikiKeepVersions bounds a page's history. A plan revised every day for two
// months still has all of it; a page an agent rewrites in a loop does not
// grow the database without end.
const wikiKeepVersions = 50

// wikiExts are the formats a page may be saved as. Pictures are allowed so a
// page can show one from its own wiki; they are listed as format "other".
var wikiExts = map[string]string{
	".md": "md", ".markdown": "md", ".html": "html", ".htm": "html",
	".txt": "txt", ".json": "json", ".csv": "csv", ".svg": "other",
	".png": "other", ".jpg": "other", ".jpeg": "other", ".gif": "other", ".webp": "other",
}

var wikiSchema = []string{
	`CREATE TABLE IF NOT EXISTS wiki_pages (
		channel_id TEXT NOT NULL,
		path       TEXT NOT NULL,
		format     TEXT NOT NULL,
		title      TEXT NOT NULL DEFAULT '',
		body       BLOB NOT NULL,
		bytes      INTEGER NOT NULL,
		created_by TEXT NOT NULL DEFAULT '',
		updated_by TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (channel_id, path)
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS idx_wiki_pages_recent ON wiki_pages(channel_id, updated_at)`,
	// v24: what a page said before each save that changed it. The current
	// state stays in wiki_pages; a row here is a state it was replaced from.
	`CREATE TABLE IF NOT EXISTS wiki_versions (
		channel_id TEXT NOT NULL,
		path       TEXT NOT NULL,
		version    INTEGER NOT NULL,
		format     TEXT NOT NULL,
		title      TEXT NOT NULL DEFAULT '',
		body       BLOB NOT NULL,
		bytes      INTEGER NOT NULL,
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (channel_id, path, version)
	) STRICT`,
}

// wikiPageCols is what a listing reads of each page.
const wikiPageCols = `path, title, format, bytes, updated_at, updated_by, created_by, created_at, version, generated`

func scanWikiPage(sc interface{ Scan(...any) error }) (WikiPage, error) {
	var p WikiPage
	err := sc.Scan(&p.Path, &p.Title, &p.Format, &p.Bytes, &p.Mtime, &p.UpdatedBy, &p.CreatedBy, &p.CreatedAt, &p.Version, &p.Generated)
	return p, err
}

// SharedWikiRoot is where rooms without a project folder kept their wiki
// files, read once to import them. A variable so tests use a temp folder.
var SharedWikiRoot = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "goterm-shared", "wiki")
}

var safeChannelID = regexp.MustCompile(`^[A-Za-z0-9_.@-]+$`)

// cleanWikiPath checks a page path: relative, no "..", no hidden segments.
func cleanWikiPath(rel string) (string, error) {
	rel = strings.Trim(strings.TrimSpace(filepath.ToSlash(rel)), "/")
	if rel == "" || rel == "." {
		return "", fmt.Errorf("coord: a page path is required")
	}
	if strings.HasPrefix(strings.TrimSpace(filepath.ToSlash(rel)), "/") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("coord: %q must be relative to the wiki", rel)
	}
	segs := strings.Split(rel, "/")
	if len(segs) > 4 {
		return "", fmt.Errorf("coord: %q is nested too deep", rel)
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.ContainsAny(seg, "\\\x00") {
			return "", fmt.Errorf("coord: %q is not a wiki page path", rel)
		}
	}
	return rel, nil
}

// checkWikiPath is cleanWikiPath for a path as typed, so "/etc/passwd.md"
// is refused rather than quietly made relative.
func checkWikiPath(rel string) (string, error) {
	r := strings.TrimSpace(filepath.ToSlash(rel))
	if strings.HasPrefix(r, "/") || filepath.IsAbs(r) {
		return "", fmt.Errorf("coord: %q must be relative to the wiki", rel)
	}
	return cleanWikiPath(r)
}

// WikiFormat names a page's format from its extension.
func WikiFormat(name string) string {
	if f, ok := wikiExts[strings.ToLower(path.Ext(name))]; ok {
		return f
	}
	return "other"
}

// wikiOwner checks the room exists; a wiki belongs to one.
func (db *DB) wikiOwner(channelID string) (*Channel, error) {
	if channelID == "" {
		return nil, fmt.Errorf("coord: a wiki belongs to a project — channel is required")
	}
	return db.GetChannel(channelID)
}

// ListWiki is every page in a project's wiki, newest first.
func (db *DB) ListWiki(channelID string) ([]WikiPage, error) {
	if _, err := db.wikiOwner(channelID); err != nil {
		return nil, err
	}
	db.importWikiFiles(channelID)
	rows, err := db.conn.Query(`SELECT `+wikiPageCols+`
		FROM wiki_pages WHERE channel_id = ? ORDER BY updated_at DESC LIMIT 1000`, channelID)
	if err != nil {
		return nil, fmt.Errorf("coord: list wiki: %w", err)
	}
	defer rows.Close()
	pages := []WikiPage{}
	for rows.Next() {
		p, err := scanWikiPage(rows)
		if err != nil {
			return nil, err
		}
		pages = append(pages, p)
	}
	return pages, rows.Err()
}

// WikiInfo is one page's details without its body: who made it, who changed
// it last, which version it is at.
func (db *DB) WikiInfo(channelID, rel string) (WikiPage, error) {
	if _, err := db.wikiOwner(channelID); err != nil {
		return WikiPage{}, err
	}
	rel, err := checkWikiPath(rel)
	if err != nil {
		return WikiPage{}, err
	}
	db.importWikiFiles(channelID)
	p, err := scanWikiPage(db.conn.QueryRow(`SELECT `+wikiPageCols+`
		FROM wiki_pages WHERE channel_id = ? AND path = ?`, channelID, rel))
	if errors.Is(err, sql.ErrNoRows) {
		return WikiPage{}, fmt.Errorf("%w: %s", ErrWikiNotFound, rel)
	}
	return p, err
}

// WikiHistory is a page's versions, newest first, the current one included.
func (db *DB) WikiHistory(channelID, rel string) ([]WikiVersion, error) {
	cur, err := db.WikiInfo(channelID, rel)
	if err != nil {
		return nil, err
	}
	out := []WikiVersion{{Version: cur.Version, Title: cur.Title, Bytes: cur.Bytes,
		UpdatedBy: cur.UpdatedBy, UpdatedAt: cur.Mtime, Current: true}}
	rows, err := db.conn.Query(`SELECT version, title, bytes, updated_by, updated_at FROM wiki_versions
		WHERE channel_id = ? AND path = ? ORDER BY version DESC`, channelID, cur.Path)
	if err != nil {
		return nil, fmt.Errorf("coord: wiki history: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v WikiVersion
		if err := rows.Scan(&v.Version, &v.Title, &v.Bytes, &v.UpdatedBy, &v.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ReadWikiVersion is what a page said at one version. The current version
// reads the page itself.
func (db *DB) ReadWikiVersion(channelID, rel string, version int) ([]byte, WikiVersion, error) {
	cur, err := db.WikiInfo(channelID, rel)
	if err != nil {
		return nil, WikiVersion{}, err
	}
	if version <= 0 || version == cur.Version {
		b, _, err := db.ReadWikiBytes(channelID, cur.Path)
		return b, WikiVersion{Version: cur.Version, Title: cur.Title, Bytes: cur.Bytes,
			UpdatedBy: cur.UpdatedBy, UpdatedAt: cur.Mtime, Current: true}, err
	}
	var v WikiVersion
	var body []byte
	err = db.conn.QueryRow(`SELECT version, title, bytes, updated_by, updated_at, body FROM wiki_versions
		WHERE channel_id = ? AND path = ? AND version = ?`, channelID, cur.Path, version).
		Scan(&v.Version, &v.Title, &v.Bytes, &v.UpdatedBy, &v.UpdatedAt, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, WikiVersion{}, fmt.Errorf("%w: %s version %d", ErrWikiNotFound, cur.Path, version)
	}
	return body, v, err
}

var (
	mdHeading = regexp.MustCompile(`(?m)^#{1,2}\s+(.+?)\s*#*\s*$`)
	htmlTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	htmlH1    = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	htmlTag   = regexp.MustCompile(`<[^>]+>`)
)

// wikiTitle reads a page's title from its first 8 KB.
func wikiTitle(body []byte, format, name string) string {
	base := path.Base(name)
	fallback := strings.TrimSuffix(base, path.Ext(base))
	if format != "md" && format != "html" {
		return fallback
	}
	head := string(body)
	if len(head) > 8<<10 {
		head = head[:8<<10]
	}
	var m []string
	if format == "md" {
		m = mdHeading.FindStringSubmatch(head)
	} else if m = htmlTitle.FindStringSubmatch(head); m == nil {
		m = htmlH1.FindStringSubmatch(head)
	}
	if m == nil {
		return fallback
	}
	t := strings.Join(strings.Fields(htmlTag.ReplaceAllString(m[1], "")), " ")
	if t == "" {
		return fallback
	}
	if r := []rune(t); len(r) > 120 {
		t = string(r[:119]) + "…"
	}
	return t
}

// ErrWikiNotFound is a page that does not exist.
var ErrWikiNotFound = errors.New("coord: no such wiki page")

// ReadWikiBytes returns one page's raw bytes and when it last changed.
func (db *DB) ReadWikiBytes(channelID, rel string) (body []byte, mtime string, err error) {
	if _, err := db.wikiOwner(channelID); err != nil {
		return nil, "", err
	}
	rel, err = checkWikiPath(rel)
	if err != nil {
		return nil, "", err
	}
	db.importWikiFiles(channelID)
	err = db.conn.QueryRow(`SELECT body, updated_at FROM wiki_pages WHERE channel_id = ? AND path = ?`,
		channelID, rel).Scan(&body, &mtime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("%w: %s", ErrWikiNotFound, rel)
	}
	return body, mtime, err
}

// ReadWiki returns one page as text and when it last changed.
func (db *DB) ReadWiki(channelID, rel string) (body, mtime string, err error) {
	b, m, err := db.ReadWikiBytes(channelID, rel)
	return string(b), m, err
}

// ErrWikiConflict is a save refused because the page changed since it was
// opened — an agent writes to the same wiki.
var ErrWikiConflict = errors.New("conflict: the page changed since it was opened")

// WriteWiki saves a page. baseMtime, when set, is the mtime the editor opened
// it at; a page that has moved on since is not overwritten. by is who saved.
func (db *DB) WriteWiki(channelID, rel, body, baseMtime, by string) (mtime string, err error) {
	return db.WriteWikiMeta(channelID, rel, body, baseMtime, by, WikiMeta{})
}

// WriteWikiMeta is WriteWiki that also says which files the page describes
// and who generated it.
func (db *DB) WriteWikiMeta(channelID, rel, body, baseMtime, by string, meta WikiMeta) (mtime string, err error) {
	if _, err := db.wikiOwner(channelID); err != nil {
		return "", err
	}
	rel, err = checkWikiPath(rel)
	if err != nil {
		return "", err
	}
	if _, ok := wikiExts[strings.ToLower(path.Ext(rel))]; !ok {
		return "", fmt.Errorf("coord: a wiki page is .md, .html, .txt, .json, .csv, .svg or a picture — not %q", path.Ext(rel))
	}
	if len(body) > wikiMaxBytes {
		return "", fmt.Errorf("coord: page is %d bytes, over the %d a page may be", len(body), wikiMaxBytes)
	}
	db.importWikiFiles(channelID)
	return db.putWiki(channelID, rel, []byte(body), baseMtime, by, time.Now(), meta)
}

func (db *DB) putWiki(channelID, rel string, body []byte, baseMtime, by string, at time.Time, meta WikiMeta) (string, error) {
	format := WikiFormat(rel)
	title := wikiTitle(body, format, rel)
	var prevCovers, prevGenerated string
	_ = db.conn.QueryRow(`SELECT covers, generated FROM wiki_pages WHERE channel_id = ? AND path = ?`,
		channelID, rel).Scan(&prevCovers, &prevGenerated)
	pm := db.pageMeta(channelID, rel, body, meta, prevCovers, prevGenerated)
	tx, err := db.conn.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var (
		cur, curFormat, curTitle, curBy string
		curBody                         []byte
		curVersion                      int
	)
	err = tx.QueryRow(`SELECT updated_at, format, title, body, updated_by, version FROM wiki_pages WHERE channel_id = ? AND path = ?`,
		channelID, rel).Scan(&cur, &curFormat, &curTitle, &curBody, &curBy, &curVersion)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if baseMtime != "" && exists && cur != baseMtime {
		return "", ErrWikiConflict
	}
	if exists && bytes.Equal(curBody, body) {
		// The same bytes again — an upload repeated, a save with nothing
		// changed. Not a new version: a history of identical entries hides
		// the ones that differ. What the save says about the page (covers,
		// generator) and the commit it was checked against still count.
		if _, err := tx.Exec(`UPDATE wiki_pages SET covers = ?, source_sha = ?, generated = ? WHERE channel_id = ? AND path = ?`,
			pm.covers, pm.sourceSHA, pm.generated, channelID, rel); err != nil {
			return "", err
		}
		return cur, tx.Commit()
	}
	now := ts(at)
	if exists && now <= cur {
		// Two saves inside one clock tick must still give two tokens, or a
		// conflict between them could not be seen.
		now = ts(parseTS(cur).Add(time.Nanosecond))
	}
	if exists {
		// What the page said until now becomes its previous version.
		if _, err := tx.Exec(`INSERT OR REPLACE INTO wiki_versions (channel_id, path, version, format, title, body, bytes, updated_by, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, channelID, rel, curVersion, curFormat, curTitle, curBody, len(curBody), curBy, cur); err != nil {
			return "", fmt.Errorf("coord: keep version of %s: %w", rel, err)
		}
		if _, err := tx.Exec(`DELETE FROM wiki_versions WHERE channel_id = ? AND path = ? AND version <= ?`,
			channelID, rel, curVersion-wikiKeepVersions); err != nil {
			return "", err
		}
		_, err = tx.Exec(`UPDATE wiki_pages SET format = ?, title = ?, body = ?, bytes = ?, updated_by = ?, updated_at = ?, version = ?,
			plain = ?, covers = ?, source_sha = ?, generated = ?
			WHERE channel_id = ? AND path = ?`, format, title, body, len(body), by, now, curVersion+1,
			pm.plain, pm.covers, pm.sourceSHA, pm.generated, channelID, rel)
	} else {
		// A page made where one was deleted starts a history of its own.
		if _, err := tx.Exec(`DELETE FROM wiki_versions WHERE channel_id = ? AND path = ?`, channelID, rel); err != nil {
			return "", err
		}
		_, err = tx.Exec(`INSERT INTO wiki_pages (channel_id, path, format, title, body, bytes, created_by, updated_by, created_at, updated_at, version,
			plain, covers, source_sha, generated)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)`, channelID, rel, format, title, body, len(body), by, by, now, now,
			pm.plain, pm.covers, pm.sourceSHA, pm.generated)
	}
	if err != nil {
		return "", fmt.Errorf("coord: save wiki %s: %w", rel, err)
	}
	if err := writeWikiLinks(tx, channelID, rel, format, body); err != nil {
		return "", fmt.Errorf("coord: links of %s: %w", rel, err)
	}
	return now, tx.Commit()
}

// DeleteWiki removes one page.
func (db *DB) DeleteWiki(channelID, rel string) error {
	if _, err := db.wikiOwner(channelID); err != nil {
		return err
	}
	rel, err := checkWikiPath(rel)
	if err != nil {
		return err
	}
	db.importWikiFiles(channelID)
	res, err := db.conn.Exec(`DELETE FROM wiki_pages WHERE channel_id = ? AND path = ?`, channelID, rel)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrWikiNotFound, rel)
	}
	if _, err = db.conn.Exec(`DELETE FROM wiki_links WHERE channel_id = ? AND src = ?`, channelID, rel); err != nil {
		return err
	}
	_, err = db.conn.Exec(`DELETE FROM wiki_versions WHERE channel_id = ? AND path = ?`, channelID, rel)
	return err
}

// RenameWiki moves a page, keeping it a page.
func (db *DB) RenameWiki(channelID, from, to string) error {
	if _, err := db.wikiOwner(channelID); err != nil {
		return err
	}
	from, err := checkWikiPath(from)
	if err != nil {
		return err
	}
	to, err = checkWikiPath(to)
	if err != nil {
		return err
	}
	if _, ok := wikiExts[strings.ToLower(path.Ext(to))]; !ok {
		return fmt.Errorf("coord: %q is not a wiki page name", to)
	}
	db.importWikiFiles(channelID)
	var n int
	if err := db.conn.QueryRow(`SELECT count(*) FROM wiki_pages WHERE channel_id = ? AND path = ?`, channelID, to).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("coord: %s already exists", to)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE wiki_pages SET path = ?, format = ?, updated_at = ? WHERE channel_id = ? AND path = ?`,
		to, WikiFormat(to), ts(time.Now()), channelID, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrWikiNotFound, from)
	}
	// Its history goes with it.
	if _, err := tx.Exec(`DELETE FROM wiki_versions WHERE channel_id = ? AND path = ?`, channelID, to); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE wiki_versions SET path = ? WHERE channel_id = ? AND path = ?`, to, channelID, from); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE wiki_links SET src = ? WHERE channel_id = ? AND src = ?`, to, channelID, from); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	db.relinkAfterRename(channelID, from, to)
	return nil
}

// relinkAfterRename rewrites the [[links]] that meant a renamed page so they
// still reach it, each linking page saved as a new version by "rename". Best
// effort: a page that cannot be rewritten keeps a link that now shows as
// missing, which is visible, not silent.
func (db *DB) relinkAfterRename(channelID, from, to string) {
	rows, err := db.conn.Query(`SELECT src FROM wiki_links WHERE channel_id = ? AND dst = ?`, channelID, from)
	if err != nil {
		return
	}
	var srcs []string
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil {
			srcs = append(srcs, s)
		}
	}
	rows.Close()
	fromNoExt := strings.TrimSuffix(from, path.Ext(from))
	// A link by title still works after a move and is left as written; only
	// one that names the old path is rewritten.
	matches := func(t string) bool {
		t = strings.Trim(strings.TrimSpace(t), "/")
		return t == from || t == fromNoExt
	}
	for _, src := range srcs {
		body, mtime, err := db.ReadWikiBytes(channelID, src)
		if err != nil {
			continue
		}
		nb, changed := rewriteWikiLinks(string(body), to, matches)
		if !changed {
			// The link reached the page by its title, which did not change:
			// only the stored destination moves.
			_, _ = db.conn.Exec(`UPDATE wiki_links SET dst = ? WHERE channel_id = ? AND src = ? AND dst = ?`, to, channelID, src, from)
			continue
		}
		_, _ = db.putWiki(channelID, src, []byte(nb), mtime, "rename", time.Now(), WikiMeta{})
	}
}

// importWikiFiles brings a wiki that lived in files into the database, once
// per project. Best effort: a file that cannot be read is skipped, and a page
// already in the database is never overwritten by its older file.
func (db *DB) importWikiFiles(channelID string) {
	key := "wiki_imported:" + channelID
	var done string
	if db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&done) == nil {
		return
	}
	defer db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, key, ts(time.Now()))

	c, err := db.GetChannel(channelID)
	if err != nil {
		return
	}
	var dirs []string
	if c.Workspace != "" {
		dirs = append(dirs, filepath.Join(c.Workspace, WikiFolder))
	}
	if safeChannelID.MatchString(c.ID) && !strings.HasPrefix(c.ID, ".") {
		dirs = append(dirs, filepath.Join(SharedWikiRoot(), c.ID))
	}
	for _, root := range dirs {
		if real, err := filepath.EvalSymlinks(root); err == nil {
			root = real
		} else {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if p != root && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return nil
			}
			rel, err = cleanWikiPath(rel)
			if err != nil {
				return nil
			}
			if _, ok := wikiExts[strings.ToLower(path.Ext(rel))]; !ok {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() > wikiMaxBytes {
				return nil
			}
			var n int
			if db.conn.QueryRow(`SELECT count(*) FROM wiki_pages WHERE channel_id = ? AND path = ?`, channelID, rel).Scan(&n); n > 0 {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			_, _ = db.putWiki(channelID, rel, b, "", "import", info.ModTime(), WikiMeta{})
			return nil
		})
	}
}

// Kinds of page a person uploads, each with its folder: a plan (what will be
// done) under plans/, a doc (how something is) under docs/. Confluence calls
// these page templates; here they are where the page lands and the badge it
// is shown with.
var wikiKindFolders = map[string]string{"plan": "plans", "doc": "docs"}

var htmlStart = regexp.MustCompile(`(?i)^\s*(<!doctype html|<html[\s>]|<head[\s>]|<body[\s>])`)

// WikiSlug is a page's file name from its title: ascii, dashes, short.
// "Kế hoạch ra mắt Q1" → "ke-hoach-ra-mat-q1".
func WikiSlug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range fold(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 60 {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "trang"
	}
	return s
}

// SuggestWikiPath names a page being uploaded: kind picks the folder (plan,
// doc, or none); the title — else the page's own heading, else the file's
// name — the slug; and the file's extension — else what the body looks
// like — the format.
func SuggestWikiPath(kind, title, fileName string, body []byte) (string, error) {
	folder, ok := wikiKindFolders[strings.ToLower(strings.TrimSpace(kind))]
	if kind != "" && !ok {
		return "", fmt.Errorf("coord: kind is plan or doc, not %q", kind)
	}
	ext := strings.ToLower(path.Ext(fileName))
	if _, known := wikiExts[ext]; !known {
		ext = ".md"
		if htmlStart.Match(body) {
			ext = ".html"
		}
	}
	if ext == ".markdown" {
		ext = ".md"
	}
	if ext == ".htm" {
		ext = ".html"
	}
	// The page's own heading before the file's name: a plan from Claude Code
	// is saved as "fluffy-giggling-pancake.md" and an artifact downloaded
	// from Claude as "index.html", neither of which says what it is.
	name := strings.TrimSpace(title)
	if name == "" {
		base := path.Base(filepath.ToSlash(fileName))
		if base == "." || base == "/" || base == "" {
			base = "trang" + ext
		}
		name = wikiTitle(body, WikiFormat("x"+ext), base)
	}
	p := WikiSlug(name) + ext
	if folder != "" {
		p = folder + "/" + p
	}
	return p, nil
}
