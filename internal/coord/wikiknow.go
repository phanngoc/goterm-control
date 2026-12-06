package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"html"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// What the wiki knows beyond its pages (schema v30): the text each page is
// searched by, the pages each one links to, and the code a page describes.
//
//   - Search. wiki_fts is an FTS5 index over wiki_pages(title, plain). plain is
//     computed in Go when a page is saved — SQLite cannot strip HTML, and a
//     body is a BLOB — and triggers keep the index in step with the table, so
//     a page removed by a statement that is not ours (a workspace deleted in
//     plans.go) leaves the index too. Diacritics are folded: "tim" finds
//     "tìm", which is how people type on a phone.
//   - Links. [[path]] and [[path|label]] in a markdown page are rows in
//     wiki_links, rewritten in the same transaction as the page, so the
//     "linked from" list of a page is one indexed query.
//   - Covers. The files a page describes (given, or the paths it cites that
//     exist in the project folder) and the commit the project was at when the
//     page was written. A later commit that touched one of them makes the
//     page possibly out of date; see wikigit.go.

var wikiV30Schema = []string{
	`CREATE VIRTUAL TABLE IF NOT EXISTS wiki_fts USING fts5(
		title, plain, content='wiki_pages', content_rowid='rowid',
		tokenize='unicode61 remove_diacritics 2'
	)`,
	`CREATE TRIGGER IF NOT EXISTS wiki_pages_ai AFTER INSERT ON wiki_pages BEGIN
		INSERT INTO wiki_fts(rowid, title, plain) VALUES (new.rowid, new.title, new.plain);
	END`,
	`CREATE TRIGGER IF NOT EXISTS wiki_pages_ad AFTER DELETE ON wiki_pages BEGIN
		INSERT INTO wiki_fts(wiki_fts, rowid, title, plain) VALUES ('delete', old.rowid, old.title, old.plain);
	END`,
	`CREATE TRIGGER IF NOT EXISTS wiki_pages_au AFTER UPDATE OF title, plain ON wiki_pages BEGIN
		INSERT INTO wiki_fts(wiki_fts, rowid, title, plain) VALUES ('delete', old.rowid, old.title, old.plain);
		INSERT INTO wiki_fts(rowid, title, plain) VALUES (new.rowid, new.title, new.plain);
	END`,
	`CREATE TABLE IF NOT EXISTS wiki_links (
		channel_id TEXT NOT NULL,
		src        TEXT NOT NULL,
		dst        TEXT NOT NULL,
		label      TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (channel_id, src, dst)
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS idx_wiki_links_dst ON wiki_links(channel_id, dst)`,
}

var wikiV30Columns = []struct{ name, decl string }{
	{"plain", "TEXT NOT NULL DEFAULT ''"},
	{"covers", "TEXT NOT NULL DEFAULT ''"},
	{"source_sha", "TEXT NOT NULL DEFAULT ''"},
	{"generated", "TEXT NOT NULL DEFAULT ''"},
}

const wikiBackfillKey = "wiki_v30_backfill"

// migrateWikiKnowledge adds v30 and, once, fills it in for the pages saved
// before it: their search text, their links, then a rebuild of the index.
func (db *DB) migrateWikiKnowledge() error {
	for _, c := range wikiV30Columns {
		if err := db.ensureColumn("wiki_pages", c.name, c.decl); err != nil {
			return err
		}
	}
	for _, stmt := range wikiV30Schema {
		if _, err := db.conn.Exec(stmt); err != nil {
			return fmt.Errorf("wiki v30: %s: %w", firstLine(stmt), err)
		}
	}
	if db.Meta(wikiBackfillKey) != "" {
		return nil
	}
	type row struct {
		rowid         int64
		channel, path string
		format        string
		body          []byte
	}
	rows, err := db.conn.Query(`SELECT rowid, channel_id, path, format, body FROM wiki_pages`)
	if err != nil {
		return fmt.Errorf("wiki v30 backfill: %w", err)
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.rowid, &r.channel, &r.path, &r.format, &r.body); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The update trigger would tell the index to forget each row as it was —
	// rows the index never held, which FTS5 reports as a corrupt index. It is
	// off for the backfill and put back after the rebuild.
	if _, err := tx.Exec(`DROP TRIGGER IF EXISTS wiki_pages_au`); err != nil {
		return err
	}
	for _, r := range all {
		if _, err := tx.Exec(`UPDATE wiki_pages SET plain = ? WHERE rowid = ?`, wikiPlain(r.body, r.format), r.rowid); err != nil {
			return err
		}
	}
	// Links are resolved against every page, so they are written after all
	// the pages are known.
	for _, r := range all {
		if err := writeWikiLinks(tx, r.channel, r.path, r.format, r.body); err != nil {
			return err
		}
	}
	// A rebuild reads the table afresh: the one index state that is
	// certainly right, whatever the index held before.
	if _, err := tx.Exec(`INSERT INTO wiki_fts(wiki_fts) VALUES ('rebuild')`); err != nil {
		return fmt.Errorf("wiki v30: rebuild index: %w", err)
	}
	if _, err := tx.Exec(wikiV30Schema[3]); err != nil {
		return fmt.Errorf("wiki v30: update trigger: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, wikiBackfillKey, "done"); err != nil {
		return err
	}
	return tx.Commit()
}

// --- search text ---------------------------------------------------------------

var (
	htmlDropBlocks = regexp.MustCompile(`(?is)<(script|style|svg|head)\b[^>]*>.*?</(script|style|svg|head)>`)
	htmlBreaks     = regexp.MustCompile(`(?i)<(br|/p|/div|/li|/h[1-6]|/tr|/section|/article)\b[^>]*>`)
	blankRuns      = regexp.MustCompile(`\n{3,}`)
)

// wikiPlainMax bounds what one page puts in the index; past it is a dump.
const wikiPlainMax = 512 << 10

// wikiPlain is the text a page is searched by: markdown and plain text as
// they are, HTML without its tags, scripts and styles, a picture nothing.
func wikiPlain(body []byte, format string) string {
	var s string
	switch format {
	case "md", "txt", "csv", "json":
		s = string(body)
	case "html":
		s = htmlDropBlocks.ReplaceAllString(string(body), " ")
		s = htmlBreaks.ReplaceAllString(s, "\n")
		s = htmlTag.ReplaceAllString(s, " ")
		s = html.UnescapeString(s)
		s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\r' }), "")
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			lines[i] = strings.Join(strings.Fields(l), " ")
		}
		s = blankRuns.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	default:
		return ""
	}
	if !isUTF8Text(s) {
		return ""
	}
	if len(s) > wikiPlainMax {
		s = s[:wikiPlainMax]
	}
	return strings.TrimSpace(s)
}

func isUTF8Text(s string) bool { return !strings.ContainsRune(s, '\x00') }

// WikiHit is one page a search found.
type WikiHit struct {
	Path      string `json:"path"`
	Title     string `json:"title"`
	Format    string `json:"format"`
	Snippet   string `json:"snippet"` // matches between \x02 and \x03
	UpdatedAt string `json:"updated_at"`
	Generated string `json:"generated,omitempty"`
}

// Snippet markers: control characters rather than HTML, so a client marks
// the match up itself and a page's own text is never taken as markup.
const (
	MarkOpen  = "\x02"
	MarkClose = "\x03"
)

var wikiWord = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// wikiMatch turns what a person typed into an FTS5 query: each word quoted
// (a bare string may hold FTS operators and fail, or mean something else),
// joined by AND or OR. The last word is a prefix, so a search updates as it
// is typed.
func wikiMatch(q string, any bool) string {
	words := wikiWord.FindAllString(q, 24)
	if len(words) == 0 {
		return ""
	}
	for i, w := range words {
		words[i] = `"` + w + `"`
	}
	if !any {
		words[len(words)-1] += "*"
	}
	op := " AND "
	if any {
		op = " OR "
	}
	return strings.Join(words, op)
}

// SearchWiki finds pages of one wiki by their words, best first. All words
// must match; when no page has them all, any word will do.
func (db *DB) SearchWiki(channelID, q string, limit int) ([]WikiHit, error) {
	if _, err := db.wikiOwner(channelID); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	db.importWikiFiles(channelID)
	for _, any := range []bool{false, true} {
		m := wikiMatch(q, any)
		if m == "" {
			return []WikiHit{}, nil
		}
		hits, err := db.searchWiki(channelID, m, limit)
		if err != nil || len(hits) > 0 || any {
			return hits, err
		}
	}
	return []WikiHit{}, nil
}

func (db *DB) searchWiki(channelID, match string, limit int) ([]WikiHit, error) {
	rows, err := db.conn.Query(`SELECT p.path, p.title, p.format, p.updated_at, p.generated,
			snippet(wiki_fts, 1, ?, ?, '…', 16)
		FROM wiki_fts JOIN wiki_pages p ON p.rowid = wiki_fts.rowid
		WHERE wiki_fts MATCH ? AND p.channel_id = ?
		ORDER BY bm25(wiki_fts, 5.0, 1.0) LIMIT ?`, MarkOpen, MarkClose, match, channelID, limit)
	if err != nil {
		return nil, fmt.Errorf("coord: search wiki: %w", err)
	}
	defer rows.Close()
	out := []WikiHit{}
	for rows.Next() {
		var h WikiHit
		if err := rows.Scan(&h.Path, &h.Title, &h.Format, &h.UpdatedAt, &h.Generated, &h.Snippet); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// --- links ---------------------------------------------------------------------

// wikiLinkRe is [[target]] or [[target|label]]; a target holds no brackets,
// pipes or newlines.
var wikiLinkRe = regexp.MustCompile(`\[\[([^\[\]|\n]{1,200})(?:\|([^\[\]\n]{1,200}))?\]\]`)

// WikiLinkRef is one [[link]] as written.
type WikiLinkRef struct {
	Target string
	Label  string
}

// ParseWikiLinks lists the [[links]] of a markdown page, first one of each
// target, code spans and fenced blocks skipped.
func ParseWikiLinks(body string) []WikiLinkRef {
	var out []WikiLinkRef
	seen := map[string]bool{}
	for _, chunk := range proseChunks(body) {
		for _, m := range wikiLinkRe.FindAllStringSubmatch(chunk, -1) {
			t := strings.TrimSpace(m[1])
			if t == "" || seen[strings.ToLower(t)] {
				continue
			}
			seen[strings.ToLower(t)] = true
			out = append(out, WikiLinkRef{Target: t, Label: strings.TrimSpace(m[2])})
		}
	}
	return out
}

var inlineCode = regexp.MustCompile("`[^`\n]*`")

// proseChunks is a markdown body without its fenced blocks and code spans:
// [[x]] inside an example is not a link.
func proseChunks(body string) []string {
	var out []string
	var cur strings.Builder
	fence := ""
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if fence == "" && (strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")) {
			fence = t[:3]
			continue
		}
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		cur.WriteString(inlineCode.ReplaceAllString(line, ""))
		cur.WriteByte('\n')
	}
	return append(out, cur.String())
}

// wikiQuerier is what link resolution reads through: the DB or a transaction.
type wikiQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
}

// resolveWikiTarget finds the page a [[target]] means: the path as written,
// then with .md, then a page of that title. Unresolved, it is the path the
// page would have — so creating that page later makes the link work.
func resolveWikiTarget(q wikiQuerier, channelID, target string) (dst string, exists bool) {
	t := strings.Trim(strings.TrimSpace(target), "/")
	if i := strings.IndexByte(t, '#'); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	if t == "" {
		return "", false
	}
	for _, cand := range []string{t, t + ".md"} {
		if p, err := cleanWikiPath(cand); err == nil {
			var n int
			if q.QueryRow(`SELECT count(*) FROM wiki_pages WHERE channel_id = ? AND path = ?`, channelID, p).Scan(&n); n > 0 {
				return p, true
			}
		}
	}
	var p string
	if q.QueryRow(`SELECT path FROM wiki_pages WHERE channel_id = ? AND lower(title) = lower(?) ORDER BY updated_at DESC LIMIT 1`,
		channelID, t).Scan(&p) == nil {
		return p, true
	}
	// Not a page yet. A path-looking target keeps its shape; a title becomes
	// the slug a page of that title would be saved under.
	if path.Ext(t) == "" {
		if strings.Contains(t, "/") {
			t += ".md"
		} else {
			t = WikiSlug(t) + ".md"
		}
	}
	if p, err := cleanWikiPath(t); err == nil {
		return p, false
	}
	return "", false
}

// writeWikiLinks replaces the links of one page.
func writeWikiLinks(q wikiQuerier, channelID, src, format string, body []byte) error {
	if _, err := q.Exec(`DELETE FROM wiki_links WHERE channel_id = ? AND src = ?`, channelID, src); err != nil {
		return err
	}
	if format != "md" {
		return nil
	}
	for _, l := range ParseWikiLinks(string(body)) {
		dst, _ := resolveWikiTarget(q, channelID, l.Target)
		if dst == "" || dst == src {
			continue
		}
		if _, err := q.Exec(`INSERT OR IGNORE INTO wiki_links (channel_id, src, dst, label) VALUES (?, ?, ?, ?)`,
			channelID, src, dst, l.Label); err != nil {
			return err
		}
	}
	return nil
}

// ResolveWikiLink is the page a [[target]] in a room's wiki means, and
// whether that page exists yet.
func (db *DB) ResolveWikiLink(channelID, target string) (string, bool) {
	return resolveWikiTarget(db.conn, channelID, target)
}

// RewriteWikiLinks replaces each [[target]] / [[target|label]] outside code
// with what link returns for it, for a renderer that does not know the
// syntax.
func RewriteWikiLinks(body string, link func(target, label string) string) string {
	lines := strings.Split(body, "\n")
	fence := ""
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if fence == "" && (strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")) {
			fence = t[:3]
			continue
		}
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		if !strings.Contains(line, "[[") {
			continue
		}
		// Even segments are prose, odd ones are inside `code`.
		segs := strings.Split(line, "`")
		for j := 0; j < len(segs); j += 2 {
			segs[j] = wikiLinkRe.ReplaceAllStringFunc(segs[j], func(m string) string {
				sm := wikiLinkRe.FindStringSubmatch(m)
				return link(strings.TrimSpace(sm[1]), strings.TrimSpace(sm[2]))
			})
		}
		lines[i] = strings.Join(segs, "`")
	}
	return strings.Join(lines, "\n")
}

// WikiLinkOut is a link from a page.
type WikiLinkOut struct {
	Dst    string `json:"dst"`
	Label  string `json:"label,omitempty"`
	Title  string `json:"title,omitempty"`
	Exists bool   `json:"exists"`
}

// WikiBacklink is a page that links here.
type WikiBacklink struct {
	Path  string `json:"path"`
	Title string `json:"title"`
}

// WikiLinks is where one page links to, and which pages link to it.
func (db *DB) WikiLinks(channelID, rel string) (out []WikiLinkOut, back []WikiBacklink, err error) {
	if _, err := db.wikiOwner(channelID); err != nil {
		return nil, nil, err
	}
	if rel, err = checkWikiPath(rel); err != nil {
		return nil, nil, err
	}
	out, back = []WikiLinkOut{}, []WikiBacklink{}
	rows, err := db.conn.Query(`SELECT l.dst, l.label, coalesce(p.title, ''), p.path IS NOT NULL
		FROM wiki_links l LEFT JOIN wiki_pages p ON p.channel_id = l.channel_id AND p.path = l.dst
		WHERE l.channel_id = ? AND l.src = ? ORDER BY l.dst`, channelID, rel)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var l WikiLinkOut
		if err := rows.Scan(&l.Dst, &l.Label, &l.Title, &l.Exists); err != nil {
			rows.Close()
			return nil, nil, err
		}
		out = append(out, l)
	}
	rows.Close()
	rows, err = db.conn.Query(`SELECT p.path, p.title FROM wiki_links l
		JOIN wiki_pages p ON p.channel_id = l.channel_id AND p.path = l.src
		WHERE l.channel_id = ? AND l.dst = ? ORDER BY p.updated_at DESC`, channelID, rel)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b WikiBacklink
		if err := rows.Scan(&b.Path, &b.Title); err != nil {
			return nil, nil, err
		}
		back = append(back, b)
	}
	return out, back, rows.Err()
}

// rewriteWikiLinks points the [[links]] of one body that mean `from` at `to`.
// matches reports whether a written target meant `from`.
func rewriteWikiLinks(body, to string, matches func(target string) bool) (string, bool) {
	changed := false
	newTarget := strings.TrimSuffix(to, ".md")
	out := wikiLinkRe.ReplaceAllStringFunc(body, func(m string) string {
		sm := wikiLinkRe.FindStringSubmatch(m)
		target := strings.TrimSpace(sm[1])
		anchor := ""
		if i := strings.IndexByte(target, '#'); i >= 0 {
			target, anchor = strings.TrimSpace(target[:i]), target[i:]
		}
		if !matches(target) {
			return m
		}
		changed = true
		if sm[2] != "" {
			return "[[" + newTarget + anchor + "|" + sm[2] + "]]"
		}
		return "[[" + newTarget + anchor + "]]"
	})
	return out, changed
}

// --- covers --------------------------------------------------------------------

// WikiMeta is what a save says about a page beyond its body.
type WikiMeta struct {
	// Covers are the files the page describes, relative to the project
	// folder. Nil keeps what the page had; paths the body cites that exist in
	// the folder are added either way.
	Covers []string
	// Generated marks a page a generator owns ("code"). Nil keeps it.
	Generated *string
}

// wikiCoversMax bounds the files one page claims to describe.
const wikiCoversMax = 40

// codePathRe finds a path a page cites: in backticks or a link, with an
// extension, optionally a line (`internal/coord/wiki.go:120`, `main.go:1`).
// Only a path that exists in the project folder counts, so a file name that
// happens to look like one costs nothing.
var codePathRe = regexp.MustCompile("(?:`|\\(|/blob/[^/\\s]+/)((?:[A-Za-z0-9_.@-]+/)*[A-Za-z0-9_@-][A-Za-z0-9_.@-]*\\.[A-Za-z0-9]{1,8})(?::\\d+(?:-\\d+)?|#L\\d+(?:-L\\d+)?)?[`)\\s]")

// citedPaths are the files a body cites that exist in dir.
func citedPaths(body, dir string) []string {
	if dir == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range codePathRe.FindAllStringSubmatch(body, 400) {
		p := path.Clean(m[1])
		if seen[p] || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			continue
		}
		seen[p] = true
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err == nil && !st.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

// cleanCovers normalises a list of covered paths: relative, no "..", sorted,
// unique, bounded.
func cleanCovers(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(filepath.ToSlash(p))
		if i := strings.IndexByte(p, ':'); i > 0 {
			p = p[:i]
		}
		p = strings.TrimPrefix(path.Clean(p), "./")
		if p == "" || p == "." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	if len(out) > wikiCoversMax {
		out = out[:wikiCoversMax]
	}
	return out
}

func splitCovers(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// wikiPageMeta is what putWiki records beside a body: computed from it and
// from the project the room belongs to.
type wikiPageMeta struct {
	plain, covers, sourceSHA, generated string
}

// pageMeta works out the search text, covers and commit of a page being
// saved. prev is what the page had (empty for a new one).
func (db *DB) pageMeta(channelID, rel string, body []byte, meta WikiMeta, prevCovers, prevGenerated string) wikiPageMeta {
	format := WikiFormat(rel)
	m := wikiPageMeta{plain: wikiPlain(body, format), generated: prevGenerated}
	if meta.Generated != nil {
		m.generated = strings.TrimSpace(*meta.Generated)
	}
	var dir string
	if c, err := db.GetChannel(channelID); err == nil {
		dir = c.Workspace
	}
	covers := meta.Covers
	if covers == nil {
		covers = splitCovers(prevCovers)
	}
	if format == "md" || format == "html" || format == "txt" {
		covers = append(append([]string{}, covers...), citedPaths(string(body), dir)...)
	}
	cs := cleanCovers(covers)
	m.covers = strings.Join(cs, "\n")
	if len(cs) > 0 && dir != "" {
		m.sourceSHA = GitHead(dir)
	}
	return m
}

// WikiCoverage is what a page says it describes and when it was written.
type WikiCoverage struct {
	Covers    []string `json:"covers,omitempty"`
	SourceSHA string   `json:"source_sha,omitempty"`
	Generated string   `json:"generated,omitempty"`
}

// WikiCoverageOf reads one page's covers.
func (db *DB) WikiCoverageOf(channelID, rel string) (WikiCoverage, error) {
	rel, err := checkWikiPath(rel)
	if err != nil {
		return WikiCoverage{}, err
	}
	var covers string
	var c WikiCoverage
	err = db.conn.QueryRow(`SELECT covers, source_sha, generated FROM wiki_pages WHERE channel_id = ? AND path = ?`,
		channelID, rel).Scan(&covers, &c.SourceSHA, &c.Generated)
	if errors.Is(err, sql.ErrNoRows) {
		return c, fmt.Errorf("%w: %s", ErrWikiNotFound, rel)
	}
	c.Covers = splitCovers(covers)
	return c, err
}

// WikiCoverages is every page of a wiki that describes files, by path.
func (db *DB) WikiCoverages(channelID string) (map[string]WikiCoverage, error) {
	rows, err := db.conn.Query(`SELECT path, covers, source_sha, generated FROM wiki_pages
		WHERE channel_id = ? AND (covers != '' OR generated != '')`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]WikiCoverage{}
	for rows.Next() {
		var p, covers string
		var c WikiCoverage
		if err := rows.Scan(&p, &covers, &c.SourceSHA, &c.Generated); err != nil {
			return nil, err
		}
		c.Covers = splitCovers(covers)
		out[p] = c
	}
	return out, rows.Err()
}

// --- sections, for answers ------------------------------------------------------

// WikiSection is one part of a page under a heading.
type WikiSection struct {
	Heading string
	Text    string
}

var mdAnyHeading = regexp.MustCompile(`^(#{1,4})\s+(.+?)\s*#*\s*$`)

// WikiSections splits a page's search text at its markdown headings. A page
// with none is one section under its title.
func WikiSections(plain, title string) []WikiSection {
	var out []WikiSection
	cur := WikiSection{Heading: title}
	var b strings.Builder
	fence := false
	flush := func() {
		cur.Text = strings.TrimSpace(b.String())
		if cur.Text != "" || cur.Heading != title {
			out = append(out, cur)
		}
		b.Reset()
	}
	for _, line := range strings.Split(plain, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = !fence
		}
		if !fence {
			if m := mdAnyHeading.FindStringSubmatch(t); m != nil {
				flush()
				cur = WikiSection{Heading: strings.TrimSpace(m[2])}
				continue
			}
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	flush()
	return out
}

// QueryWords are the words of a question worth matching on: two letters or
// more, diacritics folded.
func QueryWords(q string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range wikiWord.FindAllString(q, 40) {
		f := fold(w)
		if len([]rune(f)) < 2 || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// WikiPlainText is the text a page is searched and quoted by.
func WikiPlainText(body []byte, format string) string { return wikiPlain(body, format) }

// FoldText lowercases and strips Vietnamese diacritics, as search does.
func FoldText(s string) string { return fold(s) }
