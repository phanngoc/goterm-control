package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"text/tabwriter"

	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
)

// runWorkspaceFolders is `bomclaw workspace folders`: every customer
// workspace's files belong in its own tree, <sandbox.root>/<workspace>
// (coord/layout.go). This lists what is still outside — run folders and
// artifacts written to the shared root before the tree existed, a project
// folder elsewhere — and with --fix brings run folders (copied) and
// artifacts (moved) in. Exit status 1 while anything is left outside, so a
// check can run it.
func runWorkspaceFolders(args []string) {
	fs := flag.NewFlagSet("workspace folders", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to config file")
	fix := fs.Bool("fix", false, "copy run folders and move artifacts into each workspace's folder")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if !cfg.Sandbox.Enabled {
		log.Fatal("sandbox.enabled is false: customer workspaces have no folder of their own on this machine")
	}
	coord.SetWorkspacesRoot(cfg.Sandbox.Root)
	db, err := openCoordDB(cfg)
	if err != nil {
		log.Fatalf("coord: %v", err)
	}
	defer db.Close()
	found, err := db.AuditWorkspaceFolders(*fix)
	if err != nil {
		log.Printf("workspace folders: %v", err)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(found)
	} else if len(found) == 0 {
		fmt.Println("every customer workspace's files are inside its folder")
	} else {
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "WORKSPACE\tKIND\tWHAT\tWHERE\tFIXED\tNOTE")
		for _, f := range found {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%v\t%s\n", f.Workspace, f.Kind, f.What, f.Where, f.Fixed, f.Note)
		}
		w.Flush()
	}
	left := 0
	for _, f := range found {
		// A copied run folder is in; its old copy is a person's to remove.
		if !f.Fixed {
			left++
		}
	}
	if err != nil || left > 0 {
		os.Exit(1)
	}
}
