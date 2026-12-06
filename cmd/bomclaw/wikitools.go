package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/mcpserver"
)

// `bomclaw mcp wiki`: a room's wiki as tools in the agent's tool list —
// search it before writing, read only the section needed, save with the
// files a page describes so it can be flagged when they change. The same
// rows the dashboard and `bomclaw wiki` read.

const wikiInstructions = `The project's wiki: plans, design docs, reports and the generated code/ section, shared by people and agents.
Search it (wiki_search) before answering a question about the project or writing a new page — update an existing page rather than writing a second one.
Read a long page one section at a time (wiki_read with section).
When a page describes code, save it with covers = the files it describes, so it is flagged when they change.
Link pages with [[path]] or [[path|label]]; wiki_backlinks lists who links to a page.`

var wikiRoomArg = map[string]any{
	"type":        "string",
	"description": "Room: ch_<name> or <name>. Optional — defaults to the room you are working for.",
}

// wikiRoom finds the room a wiki tool call is about. In a sandboxed turn
// (sc set) it is the turn's own room and no other: a model passing another
// room's id must not reach that room's documents.
func wikiRoom(db *coord.DB, sc *coord.Scope, raw json.RawMessage) (*coord.Channel, error) {
	var a struct {
		Channel string `json:"channel"`
	}
	_ = json.Unmarshal(raw, &a)
	ref := strings.TrimPrefix(strings.TrimSpace(a.Channel), "#")
	if sc != nil {
		c, err := db.ScopeChannel(*sc, ref)
		if err != nil {
			return nil, err
		}
		if sc.Channel != "" && c.ID != sc.Channel {
			return nil, fmt.Errorf("this turn works for %s; the wiki of %s is not reachable from it", sc.Channel, c.ID)
		}
		return c, nil
	}
	for _, env := range []string{"BOMCLAW_PROJECT", "BOMCLAW_TASK_CHANNEL"} {
		if ref == "" {
			ref = strings.TrimSpace(os.Getenv(env))
		}
	}
	if ref != "" {
		for _, id := range []string{ref, "ch_" + ref} {
			if c, err := db.GetChannel(id); err == nil {
				return c, nil
			}
		}
		if all, err := db.ListChannels("", ""); err == nil {
			for i := range all {
				if strings.EqualFold(all[i].Name, ref) {
					return &all[i], nil
				}
			}
		}
		return nil, fmt.Errorf("no room %q", ref)
	}
	// The project whose folder we are standing in.
	wd, _ := os.Getwd()
	if all, err := db.ListChannels("", ""); err == nil {
		best := -1
		for i, c := range all {
			if c.Workspace == "" {
				continue
			}
			ws := filepath.Clean(c.Workspace)
			if (wd == ws || strings.HasPrefix(wd, ws+string(filepath.Separator))) && (best < 0 || len(ws) > len(all[best].Workspace)) {
				best = i
			}
		}
		if best >= 0 {
			return &all[best], nil
		}
	}
	return nil, fmt.Errorf("which room? pass channel (ch_<name>)")
}

func wikiTools(db *coord.DB, sc *coord.Scope) []mcpserver.Tool {
	by := strings.TrimSpace(os.Getenv("BOMCLAW_AGENT_ID"))
	if sc != nil && sc.Agent != "" {
		by = sc.Agent
	}
	if by == "" {
		by = "agent"
	}
	obj := func(props map[string]any, required ...string) map[string]any {
		props["channel"] = wikiRoomArg
		s := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	}
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	return []mcpserver.Tool{
		{
			Name:        "wiki_list",
			Description: "Every page of the room's wiki, newest first: path, title, version, and whether it is generated or possibly out of date.",
			Schema:      obj(map[string]any{}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := wikiRoom(db, sc, raw)
				if err != nil {
					return "", err
				}
				pages, err := db.ListWiki(c.ID)
				if err != nil {
					return "", err
				}
				stale, _ := db.WikiStaleness(c.ID)
				if len(pages) == 0 {
					return "The wiki of " + c.ID + " has no pages yet.", nil
				}
				var b strings.Builder
				for _, p := range pages {
					fmt.Fprintf(&b, "%s — %s (v%d, %s", p.Path, p.Title, p.Version, p.Mtime[:10])
					if p.Generated != "" {
						b.WriteString(", generated " + p.Generated)
					}
					if s := stale[p.Path]; s != nil {
						fmt.Fprintf(&b, ", OUT OF DATE: %s changed", strings.Join(s.Changed, ", "))
					}
					b.WriteString(")\n")
				}
				return b.String(), nil
			},
		},
		{
			Name:        "wiki_search",
			Description: "Full-text search of the room's wiki (accents optional). Returns the best pages with the matching passage.",
			Schema:      obj(map[string]any{"query": str("Words to find")}, "query"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Query string `json:"query"`
				}
				_ = json.Unmarshal(raw, &a)
				c, err := wikiRoom(db, sc, raw)
				if err != nil {
					return "", err
				}
				hits, err := db.SearchWiki(c.ID, a.Query, 10)
				if err != nil {
					return "", err
				}
				if len(hits) == 0 {
					return "Nothing in the wiki of " + c.ID + " matches.", nil
				}
				var b strings.Builder
				r := strings.NewReplacer(coord.MarkOpen, "**", coord.MarkClose, "**", "\n", " ")
				for _, h := range hits {
					fmt.Fprintf(&b, "%s — %s\n  %s\n", h.Path, h.Title, r.Replace(h.Snippet))
				}
				return b.String(), nil
			},
		},
		{
			Name: "wiki_read",
			Description: "Read one wiki page. With section, only the part under that heading (a long page costs less that way); " +
				"without it, the whole page and the list of its sections. Says when the page may be out of date.",
			Schema: obj(map[string]any{"path": str("Page path, e.g. docs/arch.md"), "section": str("Optional heading to read under")}, "path"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Path    string `json:"path"`
					Section string `json:"section"`
				}
				_ = json.Unmarshal(raw, &a)
				c, err := wikiRoom(db, sc, raw)
				if err != nil {
					return "", err
				}
				body, mtime, err := db.ReadWikiBytes(c.ID, a.Path)
				if err != nil {
					return "", err
				}
				info, _ := db.WikiInfo(c.ID, a.Path)
				var b strings.Builder
				fmt.Fprintf(&b, "%s — %s (v%d, base_mtime %s)\n", a.Path, info.Title, info.Version, mtime)
				if s := db.WikiPageStale(c.ID, a.Path); s != nil {
					fmt.Fprintf(&b, "WARNING: possibly out of date — %d commit(s) since it was written changed %s\n", s.Commits, strings.Join(s.Changed, ", "))
				}
				format := coord.WikiFormat(a.Path)
				if format == "other" {
					return b.String() + "(a picture — not readable as text)", nil
				}
				text := string(body)
				if format == "html" {
					text = coord.WikiPlainText(body, format)
				}
				secs := coord.WikiSections(text, info.Title)
				if a.Section != "" {
					want := coord.FoldText(strings.TrimSpace(a.Section))
					for _, s := range secs {
						if coord.FoldText(s.Heading) == want || strings.Contains(coord.FoldText(s.Heading), want) {
							return b.String() + "\n## " + s.Heading + "\n" + s.Text, nil
						}
					}
					return "", fmt.Errorf("no section %q in %s", a.Section, a.Path)
				}
				if len(secs) > 1 {
					b.WriteString("Sections:")
					for _, s := range secs {
						b.WriteString(" · " + s.Heading)
					}
					b.WriteString("\n")
				}
				const max = 60 << 10
				if len(text) > max {
					text = text[:max] + "\n… (cut — read one section at a time)"
				}
				return b.String() + "\n" + text, nil
			},
		},
		{
			Name: "wiki_write",
			Description: "Save a wiki page (markdown .md or .html), keeping the version before it. Pass base_mtime from wiki_read " +
				"when editing, so a page someone else changed meanwhile is not overwritten. covers: the files the page describes " +
				"(paths it cites in backticks are added automatically). Returns the page's link — give the person that link.",
			Schema: obj(map[string]any{
				"path":       str("Page path, e.g. docs/arch.md or code/overview.md"),
				"body":       str("The whole page"),
				"base_mtime": str("Optional: base_mtime from wiki_read"),
				"covers":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Files the page describes, relative to the project folder"},
				"generated":  str(`Optional: "code" for a page of the generated code section`),
			}, "path", "body"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Path      string   `json:"path"`
					Body      string   `json:"body"`
					BaseMtime string   `json:"base_mtime"`
					Covers    []string `json:"covers"`
					Generated *string  `json:"generated"`
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return "", err
				}
				c, err := wikiRoom(db, sc, raw)
				if err != nil {
					return "", err
				}
				if _, err := db.WriteWikiMeta(c.ID, a.Path, a.Body, a.BaseMtime, by,
					coord.WikiMeta{Covers: a.Covers, Generated: a.Generated}); err != nil {
					return "", err
				}
				info, _ := db.WikiInfo(c.ID, a.Path)
				return fmt.Sprintf("saved %s (v%d)\nlink: %s", a.Path, info.Version, db.WikiPageURL(c.ID, a.Path)), nil
			},
		},
		{
			Name:        "wiki_backlinks",
			Description: "The pages a wiki page links to with [[…]], and the pages that link to it.",
			Schema:      obj(map[string]any{"path": str("Page path")}, "path"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(raw, &a)
				c, err := wikiRoom(db, sc, raw)
				if err != nil {
					return "", err
				}
				out, back, err := db.WikiLinks(c.ID, a.Path)
				if err != nil {
					return "", err
				}
				var b strings.Builder
				b.WriteString("Links to:\n")
				for _, l := range out {
					missing := ""
					if !l.Exists {
						missing = " (no such page yet)"
					}
					fmt.Fprintf(&b, "  %s%s\n", l.Dst, missing)
				}
				b.WriteString("Linked from:\n")
				for _, l := range back {
					fmt.Fprintf(&b, "  %s — %s\n", l.Path, l.Title)
				}
				return b.String(), nil
			},
		},
	}
}
