package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
)

// `bomclaw bop` — the Business Object Platform from the operator's shell.
// It acts as the operator (owner) in one workspace. Pipelines it queues are
// executed by the dashboard process, which holds the deploy runner.

const bopUsage = `Usage: bomclaw bop [--workspace <id>] <command> …

  apps                         bundled apps and what is installed
  install <app|bundle.json>    install an app (idempotent)
  schema                       objects, workflows, lists, pipelines, views
  query '<json query>'         e.g. '{"object":"ticket","filter":{"attr":"status","op":"category","value":"todo"}}'
  get <record>                 a record's whole context
  create <object> '<json>'     create a record
  update <record> '<json>'     change values (null clears)
  transition <record> [<key> ['<json input>']]
                               run a transition, or list the available ones
  view <slug>                  run a saved view
  search <words>               full-text search
  runs [<record>]              pipeline runs; run <id> for one with job logs
  run <id>
  work                         execute queued pipeline runs once, here
                               (the dashboard does this continuously)

--workspace defaults to the operator's default workspace.`

func runBOP(args []string) {
	fs := flag.NewFlagSet("bop", flag.ExitOnError)
	ws := fs.String("workspace", coord.DefaultWorkspaceID, "Workspace id")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, bopUsage) }
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" {
		fmt.Fprintln(os.Stderr, bopUsage)
		return
	}
	s, err := bop.Open(bop.DefaultPath(coord.DefaultPath()))
	if err != nil {
		bopFail("bop: %v", err)
	}
	defer s.Close()
	a := bop.Actor{Workspace: *ws, Kind: "user", ID: coord.OwnerUserID, Role: coord.RoleOwner}
	out, err := bopCommand(s, a, rest[0], rest[1:])
	if err != nil {
		bopFail("bop %s: %v", rest[0], err)
	}
	if out != nil {
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
	}
}

func bopFail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

func jsonArg(args []string, i int, v any) error {
	if len(args) <= i {
		return nil
	}
	if err := json.Unmarshal([]byte(args[i]), v); err != nil {
		return fmt.Errorf("argument %d is not JSON: %w", i+1, err)
	}
	return nil
}

func need(args []string, n int, what string) error {
	if len(args) < n {
		return fmt.Errorf("usage: %s", what)
	}
	return nil
}

func bopCommand(s *bop.Store, a bop.Actor, cmd string, args []string) (any, error) {
	switch cmd {
	case "apps":
		tpl, err := bop.Templates()
		if err != nil {
			return nil, err
		}
		installed, err := s.InstalledApps(a)
		if err != nil {
			return nil, err
		}
		type row struct {
			Slug, Name, Description, Installed string
		}
		have := map[string]string{}
		for _, x := range installed {
			have[x.Slug] = "v" + x.Version + " " + x.InstalledAt[:10]
		}
		var rows []row
		for _, t := range tpl {
			rows = append(rows, row{t.Slug, t.Name, t.Description, have[t.Slug]})
		}
		return rows, nil
	case "install":
		if err := need(args, 1, "install <app|bundle.json>"); err != nil {
			return nil, err
		}
		var app *bop.App
		var err error
		if strings.HasSuffix(args[0], ".json") {
			b, rerr := os.ReadFile(args[0])
			if rerr != nil {
				return nil, rerr
			}
			app, err = bop.ParseApp(b)
		} else {
			app, err = bop.Template(args[0])
		}
		if err != nil {
			return nil, err
		}
		return s.InstallApp(a, *app)
	case "schema":
		return s.Schema(a)
	case "query":
		var q bop.Query
		if err := need(args, 1, "query '<json>'"); err != nil {
			return nil, err
		}
		if err := jsonArg(args, 0, &q); err != nil {
			return nil, err
		}
		return s.Query(a, q)
	case "get":
		if err := need(args, 1, "get <record>"); err != nil {
			return nil, err
		}
		return s.Context(a, args[0])
	case "create", "update":
		if err := need(args, 2, cmd+" <object|record> '<json>'"); err != nil {
			return nil, err
		}
		var v map[string]any
		if err := jsonArg(args, 1, &v); err != nil {
			return nil, err
		}
		if cmd == "create" {
			return s.CreateRecord(a, args[0], v)
		}
		return s.UpdateRecord(a, args[0], v)
	case "transition":
		if err := need(args, 1, "transition <record> [<key> ['<json input>']]"); err != nil {
			return nil, err
		}
		if len(args) == 1 {
			return s.AvailableTransitions(a, args[0])
		}
		req := bop.TransitionRequest{Record: args[0], Transition: args[1]}
		if err := jsonArg(args, 2, &req.Input); err != nil {
			return nil, err
		}
		return s.Transition(a, req)
	case "view":
		if err := need(args, 1, "view <slug>"); err != nil {
			return nil, err
		}
		return s.RunView(a, args[0], 50, 0)
	case "search":
		return s.Search(a, strings.Join(args, " "), "", 20)
	case "runs":
		rec := ""
		if len(args) > 0 {
			rec = args[0]
		}
		return s.Runs(a, rec, 20)
	case "run":
		if err := need(args, 1, "run <id>"); err != nil {
			return nil, err
		}
		return s.Run(a, args[0])
	case "work":
		return map[string]int{"ran": s.RunPending(context.Background(), "cli")}, nil
	}
	return nil, fmt.Errorf("unknown command %q\n\n%s", cmd, bopUsage)
}
