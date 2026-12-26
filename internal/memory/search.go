package memory

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Hit is one entry of the memory that answers a search.
type Hit struct {
	File string // relative to the memory root: MEMORY.md, memory/2026-12-25.md
	Line int
	Text string
	Of   string // the entry it is a point of, when it is one

	score float64
}

type entry struct {
	Hit
	terms map[string]int
	n     int
	when  time.Time // of a daily note
}

// Search ranks the entries of MEMORY.md and of the daily notes by the words
// of query: BM25, with a preference for entries that have more of the words,
// for the curated file, and for newer notes. Case and Vietnamese accents do
// not count, so "tai khoan" finds "tài khoản".
//
// The files are read every time. They are under a megabyte, an agent looks a
// few times a day, and an index would be one more thing to be out of date.
func (m *Manager) Search(query string, limit int, now time.Time) ([]Hit, error) {
	if !m.Enabled() {
		return nil, fmt.Errorf("memory is disabled")
	}
	want := words(query)
	if len(want) == 0 {
		return nil, fmt.Errorf("nothing to search for")
	}
	seen := map[string]bool{}
	var q []string
	for _, w := range want {
		if !seen[w] {
			seen[w] = true
			q = append(q, w)
		}
	}
	entries, err := m.entries()
	if err != nil {
		return nil, err
	}
	total := 0
	df := map[string]int{}
	for _, e := range entries {
		total += e.n
		for _, w := range q {
			if e.count(w) > 0 {
				df[w]++
			}
		}
	}
	avg := float64(total) / math.Max(1, float64(len(entries)))
	var hits []Hit
	for _, e := range entries {
		score, matched := 0.0, 0
		for _, w := range q {
			tf := e.count(w)
			if tf == 0 {
				continue
			}
			matched++
			idf := math.Log(1 + (float64(len(entries)-df[w])+0.5)/(float64(df[w])+0.5))
			score += idf * tf * 2.2 / (tf + 1.2*(0.25+0.75*float64(e.n)/avg))
		}
		if matched == 0 {
			continue
		}
		score *= float64(matched) / float64(len(q))
		if e.when.IsZero() {
			score *= 1.3
		} else if age := now.Sub(e.when).Hours() / 24; age > 0 {
			score /= 1 + age/365
		}
		h := e.Hit
		h.score = score
		hits = append(hits, h)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// count is how often w is in the entry; a longer word that starts with it
// counts half.
func (e *entry) count(w string) float64 {
	n := float64(e.terms[w])
	if len(w) >= 4 {
		for t, c := range e.terms {
			if len(t) > len(w) && strings.HasPrefix(t, w) {
				n += float64(c) / 2
			}
		}
	}
	return n
}

func (m *Manager) entries() ([]entry, error) {
	var out []entry
	files := []string{"MEMORY.md"}
	notes, err := filepath.Glob(filepath.Join(m.NotesDir(), "*.md"))
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		files = append(files, "memory/"+filepath.Base(n))
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(m.cfg.Dir, f))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var when time.Time
		if name := strings.TrimPrefix(f, "memory/"); name != f && len(name) >= 10 {
			when, _ = time.ParseInLocation("2006-01-02", name[:10], m.loc)
		}
		out = append(out, split(f, string(data), when)...)
	}
	return out, nil
}

// split cuts a file into its entries: a bullet with the lines under it, a
// point one level down on its own (knowing whose it is), or a paragraph.
func split(file, text string, when time.Time) []entry {
	var out []entry
	var cur []string
	start := 0
	parent, heading := "", ""
	of := ""
	flush := func() {
		body := strings.TrimSpace(strings.Join(cur, "\n"))
		cur = nil
		if body == "" {
			return
		}
		e := entry{Hit: Hit{File: file, Line: start, Text: body, Of: of}, terms: map[string]int{}, when: when}
		for _, w := range words(body + " " + of + " " + heading) {
			e.terms[w]++
			e.n++
		}
		out = append(out, e)
	}
	begin := func(i int, l, owner string) {
		flush()
		cur, start, of = []string{l}, i+1, owner
	}
	text = comments.ReplaceAllStringFunc(text, func(s string) string {
		return strings.Repeat("\n", strings.Count(s, "\n")) // line numbers stay true
	})
	for i, l := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(l, " \t")
		indent := len(l) - len(trimmed)
		bullet := strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ")
		switch {
		case strings.HasPrefix(l, "#"):
			flush()
			heading, parent = strings.TrimSpace(strings.TrimLeft(l, "#")), ""
		case trimmed == "":
			if indent == 0 && parent == "" {
				flush()
			}
		case bullet && indent == 0:
			begin(i, l, "")
			parent = clip(plain(trimmed[2:]), subLen)
		case bullet && indent <= 4 && parent != "":
			begin(i, l, parent)
		case len(cur) == 0:
			begin(i, l, "")
		default:
			cur = append(cur, l)
		}
	}
	flush()
	return out
}

// Read returns lines of a memory file: from line, n of them. ref is a path
// relative to the memory root as Search prints it, and nothing outside it.
func (m *Manager) Read(ref string, line, n int) (string, error) {
	if !m.Enabled() {
		return "", fmt.Errorf("memory is disabled")
	}
	if f, l, ok := strings.Cut(ref, ":"); ok {
		v, err := strconv.Atoi(l)
		if err != nil {
			return "", fmt.Errorf("%q is not file:line", ref)
		}
		ref, line = f, v
	}
	name := filepath.ToSlash(filepath.Clean(ref))
	if name != "MEMORY.md" && (!strings.HasPrefix(name, "memory/") || filepath.Ext(name) != ".md" || strings.Contains(name, "..")) {
		return "", fmt.Errorf("%q is not a memory file: MEMORY.md or memory/<day>.md", ref)
	}
	data, err := os.ReadFile(filepath.Join(m.cfg.Dir, name))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	line = max(line, 1)
	if line > len(lines) {
		return "", fmt.Errorf("%s has %d lines", name, len(lines))
	}
	lines = lines[line-1:]
	if n > 0 && len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n"), nil
}

// words are the folded words of s; one letter alone says nothing.
func words(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(fold(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) > 1 {
			out = append(out, w)
		}
	}
	return out
}

var accents = func() map[rune]rune {
	m := map[rune]rune{}
	for base, forms := range map[rune]string{
		'a': "àáảãạăằắẳẵặâầấẩẫậ", 'e': "èéẻẽẹêềếểễệ", 'i': "ìíỉĩị",
		'o': "òóỏõọôồốổỗộơờớởỡợ", 'u': "ùúủũụưừứửữự", 'y': "ỳýỷỹỵ", 'd': "đ",
	} {
		for _, r := range forms {
			m[r] = base
		}
	}
	return m
}()

// fold lowers s and drops Vietnamese accents, written as one character or as
// a letter and its combining marks.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if b, ok := accents[r]; ok {
			return b
		}
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, s)
}
