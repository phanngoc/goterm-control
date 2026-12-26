package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const bigMemory = "# MEMORY.md\n\n<!-- a comment - not shown -->\n\n## User\n- Always answers in Vietnamese\n\n## Projects\n" +
	"- **CASTLE** (`games/castle`): deployed on Cloudflare. SECRET-DETAIL\n" +
	"  - **Deploy gotcha**: sign the binary first\n" +
	"- **COORD**: tài khoản và khoá nằm ở đây\n"

// padded makes the file too long to be given whole, and CASTLE's entry too
// long to be shown whole.
func padded() string {
	return strings.Replace(bigMemory, " SECRET-DETAIL", strings.Repeat(" filler words", 400)+" SECRET-DETAIL", 1)
}

func TestIndexNamesEntriesAndKeepsStandingSections(t *testing.T) {
	m := testManager(t, Config{})
	mustWrite(t, m.MemoryFilePath(), padded())
	now := time.Now()
	mustWrite(t, m.TodayNotePath(now), "- note of today\n")
	got := m.BuildContext(now)
	for _, want := range []string{"Always answers in Vietnamese", "- CASTLE (games/castle): deployed on Cloudflare", "  - Deploy gotcha\n", "- COORD: tài khoản", "bomclaw memory search"} {
		if !strings.Contains(got, want) {
			t.Errorf("index lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"SECRET-DETAIL", "note of today", "a comment"} {
		if strings.Contains(got, not) {
			t.Errorf("index carries %q", not)
		}
	}
	if got != m.BuildContext(now.AddDate(0, 0, 3)) {
		t.Error("the index changed with the date; it would miss the prompt cache")
	}
}

func TestIndexGivesASmallMemoryWhole(t *testing.T) {
	m := testManager(t, Config{})
	mustWrite(t, m.MemoryFilePath(), bigMemory)
	if got := m.BuildContext(time.Now()); !strings.Contains(got, "SECRET-DETAIL") {
		t.Errorf("a short MEMORY.md should be given as it is:\n%s", got)
	}
}

func TestIndexIsCapped(t *testing.T) {
	m := testManager(t, Config{})
	mustWrite(t, m.MemoryFilePath(), "## Projects\n"+strings.Repeat("- **an entry** with some words to fill the line\n", 1000))
	if n := len([]rune(m.index())); n > indexMax+300 {
		t.Errorf("index is %d characters", n)
	}
}

func TestSearch(t *testing.T) {
	m := testManager(t, Config{})
	mustWrite(t, m.MemoryFilePath(), bigMemory)
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	mustWrite(t, m.TodayNotePath(now), "- cafe\u0301 rang xay\n- unrelated\n")
	for q, want := range map[string]struct {
		file, text string
		line       int
	}{
		"tai khoan":         {"MEMORY.md", "COORD", 11},
		"KHOÁ":              {"MEMORY.md", "COORD", 11},
		"cafe":              {"memory/2026-12-26.md", "rang xay", 1},
		"castle deploy":     {"MEMORY.md", "Deploy gotcha", 10},
		"castle cloudflare": {"MEMORY.md", "SECRET-DETAIL", 9},
	} {
		hits, err := m.Search(q, 5, now)
		if err != nil || len(hits) == 0 {
			t.Errorf("%q: %v, %d hits", q, err, len(hits))
			continue
		}
		if h := hits[0]; h.File != want.file || h.Line != want.line || !strings.Contains(h.Text, want.text) {
			t.Errorf("%q: first hit %s:%d %q", q, h.File, h.Line, h.Text)
		}
	}
	if hits, _ := m.Search("zebra", 5, now); len(hits) != 0 {
		t.Errorf("zebra found %v", hits)
	}
	if _, err := m.Search("  ", 5, now); err == nil {
		t.Error("an empty search should say so")
	}
}

func TestReadStaysInTheMemory(t *testing.T) {
	m := testManager(t, Config{})
	mustWrite(t, m.MemoryFilePath(), "one\ntwo\nthree\n")
	if got, err := m.Read("MEMORY.md:2", 1, 1); err != nil || got != "two" {
		t.Errorf("got %q, %v", got, err)
	}
	for _, ref := range []string{"/etc/passwd", "../x.md", "memory/../../x.md", "config.yaml", "memory/x.env", "MEMORY.md:9"} {
		if got, err := m.Read(ref, 1, 0); err == nil {
			t.Errorf("%s was read: %q", ref, got)
		}
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
