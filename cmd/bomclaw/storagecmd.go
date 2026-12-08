package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/vault"
)

// runStorage is `bomclaw storage`: every place this agent's gateway keeps
// something, what it is, and where it goes on the Linux VPS — the list a
// move copies from (docs/workspace-folders.md, "Moving to another machine").
// It also checks what would not survive the move: a folder the database
// still names by this machine's absolute path, a vault key only the macOS
// Keychain holds, a config path written for this home. Exit 1 when any
// check fails.
func runStorage(args []string) {
	fs := flag.NewFlagSet("storage", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to config file")
	_ = fs.Parse(args)
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	home, _ := os.UserHomeDir()
	short := func(p string) string {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + rel
		}
		return p
	}

	type place struct{ what, here, kind, vps string }
	var places []place
	add := func(what, here, kind, vps string) {
		if here != "" {
			places = append(places, place{what, short(here), kind, vps})
		}
	}
	cfgAbs, _ := filepath.Abs(*configPath)
	add("config + .env", filepath.Dir(cfgAbs), "config of this agent", "/opt/bomclaw/agentN/")
	add("agent data (goterm.db, sessions, transcripts, memory)", cfg.Session.DataDir, "data", "/opt/bomclaw/agentN/data/")
	add("agent workspace (rooms with no project, operator)", cfg.Claude.Workspace, "files", "/home/bomclaw/"+filepath.Base(cfg.Claude.Workspace))

	failed := 0
	if cfg.Coord.IsEnabled() {
		if cfg.Sandbox.Enabled {
			coord.SetWorkspacesRoot(cfg.Sandbox.Root)
		}
		db, err := openCoordDB(cfg)
		if err != nil {
			log.Fatalf("coord: %v", err)
		}
		defer db.Close()
		add("coord.db, bop.db, vault key", filepath.Dir(db.Path()), "data (shared)", "/opt/bomclaw/data/")
		add("artifacts (operator)", db.ArtifactsDir(), "files (shared)", "/home/bomclaw/goterm-shared/artifacts")
		add("run folders (operator)", db.RunsDir(), "files (shared)", "/home/bomclaw/goterm-shared/runs")
		add("uploads, wiki, NOTES.md (operator)", filepath.Dir(coord.DefaultUploadsDir()), "files (shared)", "/home/bomclaw/goterm-shared/")
		add("projects (operator)", coord.DefaultProjectsDir(), "files", "/home/bomclaw/goterm-projects")
		if cfg.Sandbox.Enabled {
			add("customer workspaces", cfg.Sandbox.Root, "files, one tree each", "/srv/bomclaw/ws")
		}

		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "WHAT\tHERE\tKIND\tON THE VPS")
		for _, p := range places {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.what, p.here, p.kind, p.vps)
		}
		w.Flush()
		fmt.Println()

		// What would not survive the move.
		// The path the database opened at: coord.path is often unset (default).
		switch src := vault.KeySource(db.Path()); src {
		case "file", "env":
			fmt.Printf("✓ vault key: %s — moves with the data folder (or BOMCLAW_VAULT_KEY)\n", src)
		case "keychain":
			fmt.Println("✗ vault key: the macOS Keychain — Linux has none. Keep connector-vault.key beside coord.db (do not remove it), or export it into BOMCLAW_VAULT_KEY on the VPS")
			failed++
		default:
			fmt.Println("· vault key: none yet (created on first use, beside coord.db)")
		}
		n, err := db.MachinePaths()
		if err != nil {
			fmt.Printf("✗ stored folders: %v\n", err)
			failed++
		} else if len(n) == 0 {
			fmt.Println("✓ stored folders: every folder the database names is portable (~/…, @ws/…)")
		} else {
			fmt.Printf("✗ stored folders: %d still name this machine's absolute path:\n", len(n))
			for _, p := range n {
				fmt.Printf("    %s\n", p)
			}
			failed++
		}
	}
	if bad := absoluteConfigPaths(*configPath, home); len(bad) > 0 {
		fmt.Printf("· config: %d line(s) name this home by its absolute path (write ~/… to keep one config shape):\n", len(bad))
		for _, b := range bad {
			fmt.Printf("    %s\n", b)
		}
	} else {
		fmt.Println("✓ config: no absolute path of this home")
	}
	if failed > 0 {
		os.Exit(1)
	}
}

// absoluteConfigPaths are the config's lines that name home absolutely,
// comments left out.
func absoluteConfigPaths(path, home string) []string {
	raw, err := os.ReadFile(path)
	if err != nil || home == "" {
		return nil
	}
	var out []string
	for i, line := range strings.Split(string(raw), "\n") {
		code := line
		if j := strings.Index(code, "#"); j >= 0 {
			code = code[:j]
		}
		if strings.Contains(code, home+"/") {
			out = append(out, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(code)))
		}
	}
	return out
}
