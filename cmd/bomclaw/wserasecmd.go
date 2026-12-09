package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/storage"
)

// runWorkspaceEraseSessions is `bomclaw workspace erase-sessions <ws-id>`:
// what one agent keeps of a customer workspace's conversations outside the
// workspace's folder — its sessions and messages in the agent's goterm.db,
// their transcripts — erased, leaving every other workspace's and the
// operator's. Each agent has its own store, so it is run once per agent
// (--config). Without --yes it only lists (docs/design/byo-agents.md, N1).
func runWorkspaceEraseSessions(args []string) {
	fs := flag.NewFlagSet("workspace erase-sessions", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to the agent's config file")
	yes := fs.Bool("yes", false, "erase; without it, only list what would go")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: bomclaw workspace erase-sessions <workspace-id> [--config path] [--yes]")
	}
	ws := strings.TrimSpace(fs.Arg(0))
	if ws == "" || coord.Trusted(ws) {
		log.Fatalf("%q is not a customer workspace", ws)
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	db, err := storage.Open(filepath.Join(cfg.Session.DataDir, "goterm.db"))
	if err != nil {
		log.Fatalf("storage: %v", err)
	}
	defer db.Close()
	store := storage.NewSessionStore(db)
	transcripts := filepath.Join(cfg.Session.DataDir, "transcripts")
	if !*yes {
		ids, err := store.WorkspaceSessions(ws)
		if err != nil {
			log.Fatal(err)
		}
		for _, id := range ids {
			fmt.Println(id)
		}
		fmt.Printf("%d session(s) of %s in %s's store — run again with --yes to erase them\n", len(ids), ws, cfg.Agent.ID)
		return
	}
	ids, err := store.PurgeWorkspace(ws)
	if err != nil {
		log.Fatal(err)
	}
	gone := 0
	for _, id := range ids {
		// Session ids are the store's own (chat_<n>…), but a name read back
		// from a database is still checked before it becomes a path.
		if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
			continue
		}
		if err := os.Remove(filepath.Join(transcripts, id+".jsonl")); err == nil {
			gone++
		}
	}
	fmt.Printf("erased %d session(s) of %s from %s's store, %d transcript(s)\n", len(ids), ws, cfg.Agent.ID, gone)
}
