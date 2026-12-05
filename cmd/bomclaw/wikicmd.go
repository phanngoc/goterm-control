package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
)

// bomclaw wiki — a project's documents, from the command line. The same pages
// the dashboard's Wiki panel shows and /wiki/<channel>/ hosts: rows in the
// shared database, not files.

func wikiUsage() {
	fmt.Fprintln(os.Stderr, `usage: bomclaw wiki <command> --channel ID [flags]

  list    --channel ID                                   pages, newest first
  get     --channel ID --path P [--version N]            print one page (or an earlier version)
  put     --channel ID [--path P] (--file F | --body B | -) [--kind plan|doc] [--title T]
                                                         save a page (.md .html .txt .json .csv .svg .png .jpg)
  link    --channel ID --path P                          the page's address in the dashboard
  history --channel ID --path P                          the page's versions, newest first
  rm      --channel ID --path P                          delete a page
  mv      --channel ID --path P --to Q                   rename a page

put without --path names the page for you: --kind plan files it under plans/,
--kind doc under docs/, named from --title (else the page's own first heading
or <title>, else the file's name) — so a plan uploaded again under the same
title lands on the same page as a new version instead of beside it. put prints the link to the page; give that link
to the person rather than the path.

The wiki belongs to the project and is stored in the shared database (not in
a folder): every agent and the dashboard see the same pages. Each page is read
at <dashboard>/app/admin/wiki/<channel>/<page>, and its raw file is hosted at
/wiki/<channel>/<page>. Every save that changes a page keeps the version
before it.`)
}

func runWiki(args []string) {
	if len(args) == 0 {
		wikiUsage()
		os.Exit(1)
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("wiki "+sub, flag.ExitOnError)
	dbPath := dbFlag(fs)
	channel := fs.String("channel", "", "Room id, e.g. ch_arcade (required)")
	page := fs.String("path", "", "Page path inside the wiki, e.g. design/gdd.md")
	file := fs.String("file", "", "Read the page body from this file")
	body := fs.String("body", "", "The page body")
	to := fs.String("to", "", "New path, for mv")
	kind := fs.String("kind", "", "put without --path: plan (→ plans/) or doc (→ docs/)")
	title := fs.String("title", "", "put without --path: the page's name, slugged")
	version := fs.Int("version", 0, "get: an earlier version of the page")
	fs.Parse(rest)
	if *channel == "" {
		wikiUsage()
		os.Exit(1)
	}
	db := openCoord(*dbPath)
	defer db.Close()

	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "wiki:", err)
		os.Exit(1)
	}
	needPath := func() {
		if *page == "" {
			fail(fmt.Errorf("--path is required"))
		}
	}

	switch sub {
	case "list", "ls":
		pages, err := db.ListWiki(*channel)
		if err != nil {
			fail(err)
		}
		if len(pages) == 0 {
			fmt.Println("(chưa có trang nào)")
		}
		for _, p := range pages {
			fmt.Printf("%-40s %-5s v%-3d %7d  %s  %s\n", p.Path, p.Format, p.Version, p.Bytes, p.Mtime[:16], p.Title)
		}
	case "get", "cat":
		needPath()
		if *version > 0 {
			b, _, err := db.ReadWikiVersion(*channel, *page, *version)
			if err != nil {
				fail(err)
			}
			os.Stdout.Write(b)
			return
		}
		b, _, err := db.ReadWiki(*channel, *page)
		if err != nil {
			fail(err)
		}
		fmt.Print(b)
	case "link", "url":
		needPath()
		if _, err := db.WikiInfo(*channel, *page); err != nil {
			fail(err)
		}
		fmt.Println(db.WikiPageURL(*channel, *page))
	case "history", "log":
		needPath()
		vs, err := db.WikiHistory(*channel, *page)
		if err != nil {
			fail(err)
		}
		for _, v := range vs {
			mark := ""
			if v.Current {
				mark = "  (hiện tại)"
			}
			fmt.Printf("v%-3d %s  %-10s %7d  %s%s\n", v.Version, v.UpdatedAt[:16], v.UpdatedBy, v.Bytes, v.Title, mark)
		}
	case "put", "save":
		var content string
		switch {
		case *file != "":
			b, err := os.ReadFile(*file)
			if err != nil {
				fail(err)
			}
			content = string(b)
		case *body != "":
			content = *body
		case fs.NArg() == 1 && fs.Arg(0) == "-":
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				fail(err)
			}
			content = string(b)
		default:
			fail(fmt.Errorf("give the page with --file, --body or - (stdin)"))
		}
		if *page == "" {
			p, err := coord.SuggestWikiPath(*kind, *title, *file, []byte(content))
			if err != nil {
				fail(err)
			}
			*page = p
		} else if *kind != "" || *title != "" {
			fail(fmt.Errorf("--kind and --title name a page; with --path the page is already named"))
		}
		*page = strings.TrimPrefix(filepath.ToSlash(*page), "/")
		by := os.Getenv("BOMCLAW_AGENT_ID")
		if by == "" {
			by = "cli"
		}
		if _, err := db.WriteWiki(*channel, *page, content, "", by); err != nil {
			fail(err)
		}
		v := 1
		if info, err := db.WikiInfo(*channel, *page); err == nil {
			v = info.Version
		}
		fmt.Printf("saved %s (v%d)\n  xem: %s\n", *page, v, db.WikiPageURL(*channel, *page))
	case "rm", "delete":
		needPath()
		if err := db.DeleteWiki(*channel, *page); err != nil {
			fail(err)
		}
		fmt.Println("deleted", *page)
	case "mv", "rename":
		needPath()
		if *to == "" {
			fail(fmt.Errorf("--to is required"))
		}
		if err := db.RenameWiki(*channel, *page, *to); err != nil {
			fail(err)
		}
		fmt.Println("renamed", *page, "→", *to)
	default:
		wikiUsage()
		os.Exit(1)
	}
}
