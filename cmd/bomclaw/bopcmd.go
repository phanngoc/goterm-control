package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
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
  rules                        automation rules
  rule <slug>                  one rule; rule-define '<json>' creates or replaces
  rule-define '<json rule>'    e.g. '{"slug":"won","object":"deal","when":{"event":"transition","state":"won"},
                               "do":[{"type":"uses","uses":"post","with":{"channel":"sales","text":"🎉 ${record.name}"}}]}'
  rule-runs [<slug>]           what rules did, newest first
  rule-trigger <slug> <record> run a rule on a record now, to try it
  rule-delete <slug>
  import <object> <file.csv|file.json> [--upsert <attr>] [--dry-run]
                               create/update records from a CSV (header row =
                               attribute slugs or names) or a JSON array of objects
  hooks                        inbound webhooks
  hook-define '<json>'         e.g. '{"slug":"site","object":"lead","upsert_by":"email"}'
                               (prints the secret once; "rotate":true makes a new one)
  hook-delete <slug>
  links <record>               the record's rooms, tasks and messages
  link <record> <kind> <ref>   link it (kind: room, task, message)
  unlink <record> <kind> <ref>
  linked <room-id>             the records of a room
  work                         execute queued pipeline and rule runs once,
                               here (the dashboard does this continuously)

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
	if cdb, err := coord.Open(coord.DefaultPath()); err == nil {
		defer cdb.Close()
		s.SetLinkChecker(gateway.BOPLinkChecker(cdb))
	}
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
	case "import":
		if err := need(args, 2, "import <object> <file.csv|file.json> [--upsert <attr>] [--dry-run]"); err != nil {
			return nil, err
		}
		var opt bop.ImportOptions
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--upsert":
				if i+1 < len(args) {
					opt.UpsertBy = args[i+1]
					i++
				}
			case "--dry-run":
				opt.DryRun = true
			}
		}
		rows, err := readImportFile(args[1])
		if err != nil {
			return nil, err
		}
		return s.ImportRecords(a, args[0], rows, opt)
	case "hooks":
		return s.Hooks(a)
	case "hook-define":
		if err := need(args, 1, "hook-define '<json>'"); err != nil {
			return nil, err
		}
		var h bop.HookSpec
		if err := jsonArg(args, 0, &h); err != nil {
			return nil, err
		}
		return s.DefineHook(a, h)
	case "hook-delete":
		if err := need(args, 1, "hook-delete <slug>"); err != nil {
			return nil, err
		}
		return nil, s.DeleteHook(a, args[0])
	case "rules":
		return s.Rules(a)
	case "rule":
		if err := need(args, 1, "rule <slug>"); err != nil {
			return nil, err
		}
		return s.Rule(a, args[0])
	case "rule-define":
		if err := need(args, 1, "rule-define '<json>'"); err != nil {
			return nil, err
		}
		var r bop.Rule
		if err := jsonArg(args, 0, &r); err != nil {
			return nil, err
		}
		return s.DefineRule(a, r)
	case "rule-runs":
		slug := ""
		if len(args) > 0 {
			slug = args[0]
		}
		return s.RuleRuns(a, slug, "", 50)
	case "rule-trigger":
		if err := need(args, 2, "rule-trigger <slug> <record>"); err != nil {
			return nil, err
		}
		id, err := s.TriggerRule(a, args[0], args[1])
		return map[string]string{"run": id}, err
	case "rule-delete":
		if err := need(args, 1, "rule-delete <slug>"); err != nil {
			return nil, err
		}
		return nil, s.DeleteRule(a, args[0])
	case "links":
		if err := need(args, 1, "links <record>"); err != nil {
			return nil, err
		}
		return s.Links(a, args[0])
	case "link", "unlink":
		if err := need(args, 3, cmd+" <record> <kind> <ref>"); err != nil {
			return nil, err
		}
		if cmd == "link" {
			if err := s.AddLink(a, args[0], args[1], args[2], ""); err != nil {
				return nil, err
			}
		} else if err := s.RemoveLink(a, args[0], args[1], args[2]); err != nil {
			return nil, err
		}
		return s.Links(a, args[0])
	case "linked":
		if err := need(args, 1, "linked <room-id>"); err != nil {
			return nil, err
		}
		return s.LinkedRecords(a, bop.LinkRoom, args[0], 100)
	case "work":
		return map[string]int{"ran": s.RunPending(context.Background(), "cli")}, nil
	}
	return nil, fmt.Errorf("unknown command %q\n\n%s", cmd, bopUsage)
}

// readImportFile reads a CSV (first row = header) or a JSON array of objects
// into text rows, the form ImportRecords converts by attribute type.
func readImportFile(path string) ([]map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = []byte(strings.TrimPrefix(string(b), "\ufeff")) // Excel's BOM
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		var list []map[string]any
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("%s: want a JSON array of objects: %w", path, err)
		}
		rows := make([]map[string]string, 0, len(list))
		for _, o := range list {
			r := map[string]string{}
			for k, v := range o {
				switch x := v.(type) {
				case nil:
				case string:
					r[k] = x
				case []any:
					parts := make([]string, 0, len(x))
					for _, p := range x {
						parts = append(parts, fmt.Sprint(p))
					}
					r[k] = strings.Join(parts, ";")
				default:
					r[k] = fmt.Sprint(x)
				}
			}
			rows = append(rows, r)
		}
		return rows, nil
	}
	cr := csv.NewReader(strings.NewReader(string(b)))
	cr.FieldsPerRecord = -1
	if first := strings.SplitN(string(b), "\n", 2)[0]; strings.Count(first, ";") > strings.Count(first, ",") {
		cr.Comma = ';' // Excel in a Vietnamese locale
	}
	all, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(all) < 2 {
		return nil, fmt.Errorf("%s: no data rows under the header", path)
	}
	head := all[0]
	rows := make([]map[string]string, 0, len(all)-1)
	for _, rec := range all[1:] {
		r := map[string]string{}
		for i, v := range rec {
			if i < len(head) && head[i] != "" {
				r[head[i]] = v
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}
