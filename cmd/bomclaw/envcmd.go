package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/projectvars"
	"github.com/ngocp/goterm-control/internal/secrets"
)

// `bomclaw env` is a project's two environments from the agent's shell: DEV
// (this machine — Preview, build, local database) and PROD (Cloudflare). It
// runs in-process, the same code the dashboard's Environments panel calls, so
// an agent can check and publish without a browser.

func runEnv(args []string) {
	if len(args) == 0 {
		envUsage()
		os.Exit(1)
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "status":
		fs := flag.NewFlagSet("env status", flag.ExitOnError)
		dbPath := dbFlag(fs)
		asJSON := fs.Bool("json", false, "Print the status as JSON")
		id, _ := parseLeading(fs, rest)
		c := envProject(*dbPath, id)
		envStatus(c, *asJSON, *dbPath)

	case "init":
		fs := flag.NewFlagSet("env init", flag.ExitOnError)
		dbPath := dbFlag(fs)
		static := fs.String("static", "", "Folder of built files to publish (dist, build, public…)")
		build := fs.String("build", "", "Command that builds it (npm run build)")
		cwd := fs.String("cwd", "", "Folder build runs in and static is found, relative to the project")
		domain := fs.String("domain", "", "Hostname on a Cloudflare zone (phim.bomclaw.org); optional")
		name := fs.String("name", "", "Worker name; default from the channel")
		spa := fs.Bool("spa", false, "Serve index.html for unknown paths (client-side router)")
		dbFile := fs.String("database", "", "Local SQLite file to host as Cloudflare D1, relative to the project")
		main := fs.String("main", "", "Optional Worker script (an API in front of the files)")
		target := fs.String("provider", deploy.DefaultTarget, "Where PROD lives: "+strings.Join(publishTargets(), ", "))
		dockerfile := fs.String("dockerfile", "", "Fly.io / AWS (ECS): the project's Dockerfile, for an app that runs a server")
		port := fs.Int("port", 0, "Fly.io / AWS (ECS): the port the image listens on (default 8080)")
		region := fs.String("region", "", "Fly.io region (default $FLY_REGION or sin) or AWS region (default $AWS_REGION or ap-southeast-1)")
		framework := fs.String("framework", "", "Vercel: have Vercel build the source (nextjs, vite, astro…) instead of uploading --static")
		force := fs.Bool("force", false, "Replace a deploy that is already declared")
		id, _ := parseLeading(fs, rest)
		c := envProject(*dbPath, id)
		if old, err := deploy.Read(c.Workspace); err == nil && old != nil && !*force {
			fmt.Fprintf(os.Stderr, "env init: %s already declares a PROD environment; edit bomclaw.json, or pass --force\n", c.ID)
			os.Exit(1)
		}
		s := &deploy.Spec{Target: *target, Static: *static, Build: *build, Cwd: *cwd,
			Domain: *domain, Name: *name, SPA: *spa, Main: *main,
			Dockerfile: *dockerfile, Port: *port, Region: *region, Framework: *framework}
		if s.Static == "" && s.Main == "" && s.Dockerfile == "" && s.Framework == "" {
			s.Static = guessStatic(c.Workspace)
			if s.Static == "" {
				fmt.Fprintln(os.Stderr, "env init: pass --static <built folder> (no dist/, build/, out/ or public/ with an index.html here)")
				os.Exit(1)
			}
			fmt.Printf("static: %s (guessed)\n", s.Static)
		}
		if *dbFile != "" {
			s.Database = &deploy.Database{Engine: "sqlite", File: *dbFile}
		}
		raw, _ := json.Marshal(map[string]any{"deploy": s})
		if _, err := deploy.Parse(raw); err != nil {
			fmt.Fprintf(os.Stderr, "env init: %v\n", err)
			os.Exit(1)
		}
		if err := deploy.Write(c.Workspace, s); err != nil {
			fmt.Fprintf(os.Stderr, "env init: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("wrote %s/%s\n\n", c.Workspace, deploy.Manifest)
		envStatus(c, false, *dbPath)

	case "deploy":
		fs := flag.NewFlagSet("env deploy", flag.ExitOnError)
		dbPath := dbFlag(fs)
		withDB := fs.Bool("with-db", false, "Also upload the local database — REPLACES the PROD tables (PROD's is backed up first)")
		dry := fs.Bool("dry-run", false, "Build and say what would be published; send nothing to the provider")
		dirty := fs.Bool("dirty", false, "Publish the folder as it is, uncommitted files included (default: a clean checkout of HEAD)")
		commit := fs.String("commit", "", "Publish this commit instead of the newest")
		dev := fs.Bool("dev", false, "Deploy to DEV on this machine instead of PROD (with --with-db: fill DEV's database again)")
		skipDev := fs.Bool("skip-dev", false, "PROD without DEV first, for a hotfix; the ledger records it")
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		slot := ""
		if *dev {
			slot = coord.DevSlot
		}
		d, err := m.Enqueue(gateway.ShipRequest{ChannelID: c.ID, Slot: slot, Trigger: "cli", By: cliActor(),
			WithDB: *withDB, DryRun: *dry, AllowDirty: *dirty, SkipDev: *skipDev, Commit: *commit,
			TaskID: os.Getenv("BOMCLAW_TASK_ID"), Thread: os.Getenv("BOMCLAW_MENTION_ID")})
		envFollow(m, d, err, "env deploy")

	case "rollback":
		fs := flag.NewFlagSet("env rollback", flag.ExitOnError)
		dbPath := dbFlag(fs)
		to := fs.String("to", "", "Deployment to return to (dep_…); default: the last good one before the live version")
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		d, err := m.Enqueue(gateway.ShipRequest{ChannelID: c.ID, Kind: coord.DeployKindRollback, Trigger: "cli",
			By: cliActor(), TargetID: *to, TaskID: os.Getenv("BOMCLAW_TASK_ID"), Thread: os.Getenv("BOMCLAW_MENTION_ID")})
		envFollow(m, d, err, "env rollback")

	case "metrics":
		fs := flag.NewFlagSet("env metrics", flag.ExitOnError)
		dbPath := dbFlag(fs)
		window := fs.Duration("window", 24*time.Hour, "Over how long")
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		pm, err := m.Metrics(context.Background(), c.ID, *window)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env metrics: %v\n", err)
			os.Exit(1)
		}
		fmt.Print(describeMetrics(c.ID, pm))

	case "history":
		fs := flag.NewFlagSet("env history", flag.ExitOnError)
		dbPath := dbFlag(fs)
		limit := fs.Int("n", 15, "How many")
		asJSON := fs.Bool("json", false, "Print as JSON")
		id, _ := parseLeading(fs, rest)
		c, _, done := envEngine(*dbPath, id)
		db := openCoord(*dbPath)
		list, err := db.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Limit: *limit})
		db.Close()
		done()
		if err != nil {
			fmt.Fprintf(os.Stderr, "env history: %v\n", err)
			os.Exit(1)
		}
		if *asJSON {
			b, _ := json.MarshalIndent(list, "", "  ")
			fmt.Println(string(b))
			return
		}
		if len(list) == 0 {
			fmt.Printf("%s has no deployments yet\n", c.ID)
		}
		for i := range list {
			fmt.Println(describeDeployment(&list[i]))
		}

	case "logs":
		fs := flag.NewFlagSet("env logs", flag.ExitOnError)
		dbPath := dbFlag(fs)
		dep := fs.String("id", "", "Deployment (dep_…); default: the newest")
		dev := fs.Bool("dev", false, "What DEV's app printed since it started")
		app := fs.Bool("app", false, "What the running PROD logged, not a deployment's output")
		since := fs.Duration("since", deploy.DefaultLogSince, "--app: how far back (30m, 6h; at most 168h)")
		onlyErr := fs.Bool("errors", false, "--app: only errors")
		grep := fs.String("grep", "", "--app: only lines holding this text")
		service := fs.String("service", "", "--app, PROD on this machine: one process (gateway-1)")
		n := fs.Int("n", deploy.DefaultLogLimit, "--app: how many of the newest lines")
		id, _ := parseLeading(fs, rest)
		if *dev {
			c, m, done := envEngine(*dbPath, id)
			defer done()
			text, err := m.DevLogs(c.ID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "env logs: %v\n", err)
				os.Exit(1)
			}
			fmt.Print(text)
			return
		}
		if *app {
			c, m, done := envEngine(*dbPath, id)
			defer done()
			logs, err := m.AppLogs(context.Background(), c.ID, deploy.LogQuery{Since: *since, Errors: *onlyErr, Contains: *grep, Service: *service, Limit: *n})
			if err != nil {
				fmt.Fprintf(os.Stderr, "env logs: %v\n", err)
				os.Exit(1)
			}
			fmt.Print(describeLogs(c.ID, logs))
			return
		}
		c, m, done := envEngine(*dbPath, id)
		defer done()
		if *dep == "" {
			fmt.Print(m.Logs(c.ID))
			return
		}
		fmt.Print(m.LogOf(*dep))

	case "cancel":
		fs := flag.NewFlagSet("env cancel", flag.ExitOnError)
		dbPath := dbFlag(fs)
		dep := fs.String("id", "", "Deployment to cancel (dep_…)")
		id, _ := parseLeading(fs, rest)
		_, m, done := envEngine(*dbPath, id)
		defer done()
		d, err := m.Cancel(*dep)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env cancel: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(describeDeployment(d))

	case "vars":
		fs := flag.NewFlagSet("env vars", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		vars, err := m.Vars.List(c.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env vars: %v\n", err)
			os.Exit(1)
		}
		if len(vars) == 0 {
			fmt.Printf("%s has no variables of its own (bomclaw env set %s NAME=value --scope prod)\n", c.ID, c.ID)
		}
		for _, v := range vars {
			when := ""
			if v.Build {
				when += " build"
			}
			if v.Runtime {
				when += " runtime"
			}
			val := v.Value
			if v.Kind == projectvars.KindSecret {
				val = "secret · " + firstNonEmpty(v.Digest, "chưa điền")
				if v.Required && !v.Filled {
					val += " · BẮT BUỘC"
				}
			}
			by := ""
			if v.ActorKind != "" {
				by = "  (" + v.ActorKind + " " + v.UpdatedBy + ")"
			}
			fmt.Printf("%-8s %s=%s  [%s]%s\n", v.Scope, v.Name, val, strings.TrimSpace(when), by)
		}
		if props, _ := m.Vars.Proposals(c.ID); len(props) > 0 {
			fmt.Println("\nchờ người duyệt:")
			for _, p := range props {
				fmt.Printf("  %s  %s %s=%s (%s) by %s\n", p.ID, map[bool]string{true: "unset", false: "set"}[p.Unset], p.Name, p.Value, p.Scope, p.ProposedBy)
			}
		}

	case "set", "unset":
		fs := flag.NewFlagSet("env "+cmd, flag.ExitOnError)
		dbPath := dbFlag(fs)
		defScope := "all"
		if cmd == "unset" {
			defScope = ""
		}
		scope := fs.String("scope", defScope, "Which environment: all, dev, preview, prod")
		build := fs.Bool("build", false, "Available to the build (compiled into the bundle — public)")
		runtime := fs.Bool("runtime", false, "Handed to the running app (default when --build is not given)")
		secret := fs.Bool("secret", false, "A secret: sealed, write-only, never shown again (a person's value; agents use `env request`)")
		id, args := parseMixed(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		if len(args) == 0 {
			fmt.Fprintf(os.Stderr, "env %s: give %s\n", cmd, map[string]string{"set": "NAME=value", "unset": "NAME"}[cmd])
			os.Exit(1)
		}
		by := cliActor()
		actor := varActor(by)
		db := openCoord(*dbPath)
		// An agent's change that reaches PROD (its own scope, or "all") is a
		// proposal a person approves, when the workspace's policy says so.
		propose := by.Kind == coord.MemberAgent && (*scope == "prod" || *scope == "all" || *scope == "") &&
			db.AgentProdApprovalRequired(c.WorkspaceID)
		db.Close()
		for _, kv := range args {
			name, value, ok := kv, "", true
			if cmd == "set" {
				name, value, ok = strings.Cut(kv, "=")
				if !ok {
					fmt.Fprintf(os.Stderr, "env set: %q is not NAME=value\n", kv)
					os.Exit(1)
				}
			}
			in := projectvars.SetInput{Name: name, Value: value, Scope: *scope, Build: *build, Runtime: *runtime, Secret: *secret}
			if propose {
				if in.Scope == "" {
					in.Scope = "all"
				}
				p, err := m.Vars.Propose(c.ID, in, cmd == "unset", actor)
				if err != nil {
					fmt.Fprintf(os.Stderr, "env %s: %v\n", cmd, err)
					os.Exit(1)
				}
				notifyRoom(*dbPath, c.ID, by.ID, fmt.Sprintf("Đề xuất đổi biến PROD: %s %s (%s) — chờ người duyệt ở tab Ship → Biến môi trường (%s).", cmd, name, in.Scope, p.ID))
				fmt.Printf("proposed %s %s (%s) as %s — it applies when a person approves it\n", cmd, name, in.Scope, p.ID)
				continue
			}
			var err error
			if cmd == "set" {
				err = m.Vars.Set(c.ID, in, actor)
			} else {
				err = m.Vars.Unset(c.ID, name, *scope)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "env %s: %v\n", cmd, err)
				os.Exit(1)
			}
			fmt.Printf("%s %s for %s (%s)\n", cmd, name, c.ID, firstNonEmpty(*scope, "every scope"))
		}
		if !propose {
			fmt.Println("DEV picks it up when the preview restarts; PROD on the next publish (or `bomclaw env apply` for server-side values).")
		}

	case "request":
		fs := flag.NewFlagSet("env request", flag.ExitOnError)
		dbPath := dbFlag(fs)
		scope := fs.String("scope", "all", "Which environment needs it: all, dev, preview, prod")
		why := fs.String("why", "", "What the app uses it for — the person filling it in reads this")
		required := fs.Bool("required", true, "A publish refuses to go out without it")
		gen := fs.String("generate", "", "Fill it now with a random value nobody sees: hex32 or base64url32")
		id, args := parseMixed(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "env request: give one NAME")
			os.Exit(1)
		}
		by := cliActor()
		needs, err := m.Vars.Request(c.ID, projectvars.RequestInput{Name: args[0], Scope: *scope, Why: *why,
			Required: *required, Generate: *gen}, varActor(by))
		if err != nil {
			fmt.Fprintf(os.Stderr, "env request: %v\n", err)
			os.Exit(1)
		}
		if !needs {
			fmt.Printf("%s (%s) has a value — generated or already filled; the app gets it as an environment variable\n", args[0], *scope)
			return
		}
		notifyRoom(*dbPath, c.ID, by.ID, fmt.Sprintf("Cần một secret cho app: %s (%s) — %s. Điền ở tab Ship → Biến môi trường; giá trị không hiện cho agent.", args[0], *scope, *why))
		fmt.Printf("asked for %s (%s): a person fills it in on the Ship tab; you will never see the value\n", args[0], *scope)

	case "generate":
		fs := flag.NewFlagSet("env generate", flag.ExitOnError)
		dbPath := dbFlag(fs)
		scope := fs.String("scope", "all", "Which environment's slot")
		method := fs.String("method", "hex32", "hex32 or base64url32")
		id, args := parseMixed(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		for _, name := range args {
			if err := m.Vars.Generate(c.ID, name, *scope, *method, varActor(cliActor())); err != nil {
				fmt.Fprintf(os.Stderr, "env generate: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("generated %s (%s) — sealed, shown to nobody\n", name, *scope)
		}

	case "apply":
		fs := flag.NewFlagSet("env apply", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		res, err := m.ApplyVars(context.Background(), c.ID, cliActor(), os.Stdout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env apply: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("applied %d server-side value(s) to PROD without a rebuild\n", len(res.Applied))
		if len(res.NeedsBuild) > 0 {
			fmt.Printf("still needs a publish (build variables): %s\n", strings.Join(res.NeedsBuild, ", "))
		}

	case "approve", "reject":
		fs := flag.NewFlagSet("env "+cmd, flag.ExitOnError)
		dbPath := dbFlag(fs)
		id, args := parseMixed(fs, rest)
		_, m, done := envEngine(*dbPath, id)
		defer done()
		by := cliActor()
		if by.Kind != coord.MemberUser {
			fmt.Fprintln(os.Stderr, "env "+cmd+": only a person decides a proposal")
			os.Exit(1)
		}
		for _, pid := range args {
			p, err := m.Vars.Decide(pid, cmd == "approve", varActor(by))
			if err != nil {
				fmt.Fprintf(os.Stderr, "env %s: %v\n", cmd, err)
				os.Exit(1)
			}
			fmt.Printf("%s %s: %s %s (%s)\n", p.State, p.ID, map[bool]string{true: "unset", false: "set"}[p.Unset], p.Name, p.Scope)
		}

	case "policy":
		fs := flag.NewFlagSet("env policy", flag.ExitOnError)
		dbPath := dbFlag(fs)
		set := fs.String("set", "-", "required, off, or default")
		id, _ := parseLeading(fs, rest)
		c := envProject(*dbPath, id)
		db := openCoord(*dbPath)
		defer db.Close()
		if *set != "-" {
			if cliActor().Kind != coord.MemberUser {
				fmt.Fprintln(os.Stderr, "env policy: an agent does not change its own limits")
				os.Exit(1)
			}
			mode := *set
			if mode == "default" {
				mode = ""
			}
			if err := db.SetAgentProdPolicy(c.WorkspaceID, mode); err != nil {
				fmt.Fprintf(os.Stderr, "env policy: %v\n", err)
				os.Exit(1)
			}
		}
		mode, _ := db.AgentProdPolicy(c.WorkspaceID)
		fmt.Printf("workspace %s: agent publishes to PROD %s (setting: %s)\n", firstNonEmpty(c.WorkspaceID, coord.DefaultWorkspaceID),
			map[bool]string{true: "wait for a person", false: "on their own"}[db.AgentProdApprovalRequired(c.WorkspaceID)], firstNonEmpty(mode, "default"))

	case "backup":
		fs := flag.NewFlagSet("env backup", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		f, err := m.Backup(ctx, c.ID, os.Stdout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env backup: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("kept %s (%d KB)\n", f.Path, f.Bytes/1024)

	case "backups":
		fs := flag.NewFlagSet("env backups", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id, _ := parseLeading(fs, rest)
		c, _, done := envEngine(*dbPath, id)
		defer done()
		list := deploy.Backups(filepath.Join(filepath.Dir(coordPath(*dbPath)), "backups", deploy.DefaultName(c.ID)))
		if len(list) == 0 {
			fmt.Printf("no copies of %s's PROD database are kept yet (bomclaw env backup %s)\n", c.ID, c.ID)
		}
		for _, f := range list {
			fmt.Printf("%s  %6d KB  %s\n", f.Name, f.Bytes/1024, f.At)
		}

	case "restore":
		fs := flag.NewFlagSet("env restore", flag.ExitOnError)
		dbPath := dbFlag(fs)
		yes := fs.Bool("yes", false, "Really replace PROD's database")
		id, args := parseMixed(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		if len(args) != 1 {
			fmt.Fprintf(os.Stderr, "env restore: name one backup (bomclaw env backups %s)\n", c.ID)
			os.Exit(1)
		}
		if !*yes {
			fmt.Fprintf(os.Stderr, "env restore REPLACES %s's PROD database with %s (what is there now is backed up first). Pass --yes to do it.\n", c.ID, args[0])
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		if err := m.Restore(ctx, c.ID, args[0], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "env restore: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("restored")

	case "github":
		fs := flag.NewFlagSet("env github", flag.ExitOnError)
		dbPath := dbFlag(fs)
		install := fs.Bool("install", false, "Create (or update) the webhook on the repository")
		id, _ := parseLeading(fs, rest)
		c, m, done := envEngine(*dbPath, id)
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		info := m.GitHub(ctx, c.ID)
		fmt.Printf("repository:   %s\nwebhook URL:  %s\nsecret:       %s\nevents:       push, pull_request (content type application/json)\n",
			orDefault(info.Repo, "(the folder is not a GitHub checkout)"), orDefault(info.WebhookURL, "(unknown)"), info.Secret)
		fmt.Printf("auto-deploy:  %v%s\npreviews:     %v%s\n", info.Auto, map[bool]string{true: " (branch " + orDefault(info.Branch, "default") + ")"}[info.Auto],
			info.Previews, map[bool]string{true: "", false: " — the provider cannot host them"}[info.PreviewsSupported || !info.Previews])
		if info.Note != "" {
			fmt.Println(info.Note)
		}
		if !info.Auto && !info.Previews {
			fmt.Printf("Nothing happens on a push until %s says so: \"deploy\": {\"auto\": {\"branch\": \"main\"}, \"previews\": true}\n", deploy.Manifest)
		}
		if *install {
			msg, err := m.InstallHook(ctx, c.ID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "env github: %v\n", err)
				os.Exit(1)
			}
			fmt.Println(msg)
		}

	default:
		envUsage()
		os.Exit(1)
	}
}

func envStatus(c *coord.Channel, asJSON bool, dbPath string) {
	st := gateway.EnvStatus{ChannelID: c.ID, ProjectDir: c.Workspace}
	if p, err := gateway.ReadPreviewSpec(c.Workspace); err == nil && p != nil {
		st.Dev.Preview = &gateway.PreviewStatus{ChannelID: c.ID, Declared: true}
	}
	spec, err := deploy.Read(c.Workspace)
	if err != nil {
		st.Error = err.Error()
	}
	if spec != nil {
		st.Declared, st.Spec = true, spec
		r := spec.Resolve(c.Workspace, c.ID)
		dev := deploy.Dev(r)
		st.Dev.Build = &dev
		if prov, err := deploy.For(spec.Target); err != nil {
			st.Prod = deploy.ProdStatus{Declared: true, Provider: spec.Target, Error: err.Error()}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			st.Prod = prov.Status(ctx, r)
			cancel()
		}
	}
	if asJSON {
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Println(string(b))
		return
	}

	fmt.Printf("%s  (%s)\n\n", c.ID, c.Workspace)
	fmt.Println("DEV — this machine")
	if st.Dev.Preview != nil {
		fmt.Printf("  preview:  declared — dashboard %s\n", gateway.PreviewBasePath(c.ID))
	} else {
		fmt.Println("  preview:  not declared (bomclaw preview init)")
	}
	if !st.Declared {
		if st.Error != "" {
			fmt.Printf("\n%s\n", st.Error)
		}
		fmt.Println("\nPROD — not declared. Publish to Cloudflare with:\n  bomclaw env init " + c.ID + " --static dist [--build \"npm run build\"] [--domain x.bomclaw.org] [--database data/app.db]")
		return
	}
	b := st.Dev.Build
	if b.StaticDir != "" {
		if b.Built {
			fmt.Printf("  build:    %d files in %s (newest %s)\n", b.Files, b.StaticDir, b.BuiltAt)
		} else {
			fmt.Printf("  build:    %s is empty — run the build\n", b.StaticDir)
		}
	}
	if d := b.Database; d != nil {
		fmt.Printf("  database: %s\n", describeDB(d))
	}

	if spec.Development != nil {
		db := openCoord(dbPath)
		if dev := gateway.NewEnvManager(db, nil).Status(context.Background(), c.ID).Development; dev != nil {
			fmt.Print("\n" + describeDev(dev))
		}
		db.Close()
	}

	p := st.Prod
	fmt.Printf("\nPROD — %s %q\n", orDefault(p.Title, p.Provider), p.Name)
	switch {
	case !p.Connected:
		fmt.Printf("  not connected: %s\n", p.Error)
	case p.Error != "":
		fmt.Printf("  error: %s\n", p.Error)
	case !p.Deployed:
		fmt.Println("  not deployed yet (bomclaw env deploy " + c.ID + ")")
	default:
		fmt.Printf("  live:     %s (deployed %s)\n", p.URL, p.DeployedAt)
		if p.WorkersDev != "" && p.WorkersDev != p.URL {
			fmt.Printf("  also:     %s\n", p.WorkersDev)
		}
	}
	if p.WantDomain != "" && !contains(p.Domains, p.WantDomain) {
		fmt.Printf("  domain:   %s — attached on the next deploy\n", p.WantDomain)
	}
	if d := p.Database; d != nil {
		fmt.Printf("  database: %s\n", describeDB(d))
	}
	for _, pr := range p.Processes {
		fmt.Println("  " + describeProcess(pr))
	}
}

func describeDB(d *deploy.DBStatus) string {
	switch {
	case d.Error != "":
		return d.Name + " — " + d.Error
	case !d.Exists && d.Engine == "d1":
		return "D1 " + d.Name + " — not created yet (bomclaw env deploy --with-db)"
	case !d.Exists:
		return d.Name + " — missing"
	}
	return fmt.Sprintf("%s %s — %d tables, %d KB", strings.ToUpper(d.Engine), d.Name, d.Tables, d.Bytes/1024)
}

func guessStatic(dir string) string {
	for _, d := range []string{"dist", "build", "out", "public", "site", "."} {
		if _, err := os.Stat(dir + "/" + d + "/index.html"); err == nil {
			return d
		}
	}
	return ""
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func orEmpty(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func envProject(dbPath, id string) *coord.Channel {
	if id == "" {
		id = os.Getenv("BOMCLAW_PROJECT")
	}
	if id == "" {
		envUsage()
		os.Exit(1)
	}
	db := openCoord(dbPath)
	defer db.Close()
	// The Connections page's credentials, ahead of the environment.
	deploy.Lookup = secrets.New(secrets.PathBeside(db.Path())).Lookup
	c, err := db.GetChannel(id)
	if err != nil && !strings.HasPrefix(id, "ch_") {
		c, err = db.GetChannel("ch_" + id)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "env: no channel %s (bomclaw ch list)\n", id)
		os.Exit(1)
	}
	if c.Workspace == "" {
		fmt.Fprintf(os.Stderr, "env: %s is a room with no project folder, so it has no environments\n", c.ID)
		os.Exit(1)
	}
	return c
}

func envUsage() {
	fmt.Fprintln(os.Stderr, `Usage: bomclaw env <command> <channel>

A project's two environments: DEV is this machine (Preview, build, local
SQLite), PROD is a hosting provider, picked by bomclaw.json "deploy.target":
  cloudflare  a Worker serving the built files, optional custom domain,
              optional D1 database (from the local SQLite file)
  fly         Fly.io Machines: the built files behind nginx, or the project's
              own Dockerfile for an app that runs a server; <name>.fly.dev
              plus an optional custom domain
  aws         static: a private S3 bucket behind CloudFront (HTTPS, ACM
              certificate for a custom domain); dockerfile: the image in ECR,
              run on Fargate (ECS Express). Month-to-date cost on Admin → Infra
  vercel      static: the built folder uploaded as is; framework: the source,
              built by Vercel (Next.js server routes included); <name>.vercel.app
A custom domain on a Cloudflare zone is pointed at AWS or Vercel through
Cloudflare DNS when the Cloudflare token can edit it.

  status <channel> [--json]   DEV and PROD side by side
  init   <channel>            Declare PROD: --static dist [--build "npm run build"]
                              [--domain x.bomclaw.org] [--spa] [--database data/app.db]
                              [--main worker.js] [--name n] [--force]
                              [--provider fly --dockerfile Dockerfile --port 3000 --region sin]
                              [--provider aws --static dist | --dockerfile Dockerfile]
                              [--provider vercel --static dist | --framework nextjs]
  deploy <channel>            Build and publish PROD, through the same queue the
                              Publish button uses. Publishes a clean checkout of
                              HEAD; --dirty takes the folder as it is, --commit
                              another commit. --dry-run sends nothing; --with-db
                              also uploads the local database, which REPLACES the
                              PROD tables (after backing PROD's up) — never implied.
                              A project with "environments.development" goes
                              through DEV first; --dev deploys there only,
                              --skip-dev leaves it out
  history <channel>           Every publish, rollback and preview, newest first
  logs    <channel> [--id]    A deployment's output
  logs    <channel> --app     What the running PROD logged: --since 1h --errors
                              --grep text [--service gateway-1] [-n 100]
  logs    <channel> --dev     What DEV's app printed since it started
  metrics <channel>           The running PROD: requests and errors, or the
                              machine and its processes [--window 24h]
  rollback <channel> [--to]   Return PROD to the version before, or to a deployment
  cancel  <channel> --id      Stop a queued or running deployment
  vars | set | unset          The project's own variables per environment:
                              set <channel> NAME=value --scope dev|preview|prod|all
                              [--build] [--runtime] [--secret]. VITE_/NEXT_PUBLIC_…
                              names are build (public) values; a secret is sealed and
                              never shown again, and can never be a build value.
                              An agent's change to PROD (or "all") is a proposal a
                              person approves when the workspace's policy says so.
  request <channel> NAME      An agent asking for a secret: --why "…" [--scope prod]
                              [--required=false] [--generate hex32]. A person fills it
                              in on the Ship tab; nobody shows it to the agent.
  generate <channel> NAME     Fill a secret slot with a random value nobody sees
  apply <channel>             Push PROD's server-side values to the running app
                              without a rebuild (Cloudflare Workers, Fly.io)
  approve | reject <id>       Decide an agent's proposed change (people only)
  policy <channel> [--set required|off|default]
                              Does an agent's PROD publish wait for a person in this
                              project's workspace? Default: yes for customers, no for
                              the operator's own
  backup | backups | restore  Copies of the PROD database kept on this machine
  github  <channel>           The webhook for publish-on-push and PR previews
                              (--install creates it on the repository)

bomclaw.json "deploy" also takes: "health": {"path": "/"} (a new version that
does not answer is rolled back), "auto": {"branch": "main"} (publish on push),
"previews": true (a copy per pull request), "source": "workdir".

Credentials, in the gateway's .env:
  cloudflare  CLOUDFLARE_API_TOKEN, CLOUDFLARE_ACCOUNT_ID
  fly         FLY_API_TOKEN (FLY_ORG, FLY_REGION optional), and flyctl installed
  aws         AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY (AWS_REGION optional), or
              this machine's AWS CLI profile; docker installed for Dockerfile apps
  vercel      VERCEL_TOKEN (VERCEL_TEAM_ID optional)
<channel> is ch_<name> or <name>; defaults to $BOMCLAW_PROJECT.`)
}

// envEngine opens the ship engine for a project, as this process: it enqueues
// into the same ledger the dashboard serves, and runs its own deployment only
// when no dashboard is serving the queue.
func envEngine(dbPath, id string) (*coord.Channel, *gateway.EnvManager, func()) {
	c := envProject(dbPath, id)
	db := openCoord(dbPath)
	return c, gateway.NewEnvManager(db, nil), func() { db.Close() }
}

func coordPath(dbPath string) string {
	if dbPath != "" {
		return dbPath
	}
	return coord.DefaultPath()
}

// varActor is cliActor as the project variables record it.
func varActor(m coord.Member) projectvars.Actor {
	if m.Kind == coord.MemberAgent {
		return projectvars.Actor{Kind: projectvars.ActorAgent, ID: m.ID}
	}
	return projectvars.Actor{Kind: projectvars.ActorHuman, ID: m.ID}
}

// notifyRoom posts a line in the project's room so the people in it see what
// an agent is waiting for. Best effort: the request stands either way.
func notifyRoom(dbPath, channelID, author, body string) {
	db := openCoord(dbPath)
	defer db.Close()
	kind := coord.MemberAgent
	if !strings.HasPrefix(author, "bomclaw") {
		kind = coord.MemberUser
	}
	if _, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: channelID, AuthorKind: kind, AuthorID: author, Body: body}); err != nil {
		fmt.Fprintf(os.Stderr, "(could not post in the room: %v)\n", err)
	}
}

// cliActor is who a command acts as: the agent whose shell this is, else the
// operator.
func cliActor() coord.Member {
	if a := strings.TrimSpace(os.Getenv("BOMCLAW_AGENT_ID")); a != "" {
		return coord.Member{Kind: coord.MemberAgent, ID: a}
	}
	return coord.Member{Kind: coord.MemberUser, ID: coord.OwnerUserID}
}

// envFollow prints a deployment's log as it grows and exits non-zero when it
// does not succeed.
func envFollow(m *gateway.EnvManager, d *coord.Deployment, err error, what string) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
		os.Exit(1)
	}
	fmt.Printf("%s queued\n", d.ID)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	stop := make(chan struct{})
	printed := make(chan struct{})
	go func() {
		defer close(printed)
		seen := 0
		flush := func() {
			if text := m.LogOf(d.ID); len(text) > seen {
				fmt.Print(text[seen:])
				seen = len(text)
			} else if len(text) < seen {
				seen = len(text) // the stored log was trimmed at its head
			}
		}
		for {
			select {
			case <-stop:
				flush()
				return
			case <-time.After(500 * time.Millisecond):
				flush()
			}
		}
	}()
	final, err := m.Await(ctx, d.ID)
	close(stop)
	<-printed
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
		os.Exit(1)
	}
	if final.Status != coord.DeploySucceeded {
		fmt.Fprintf(os.Stderr, "\n%s: %s %s — %s\n", what, final.ID, final.Status, final.Error)
		os.Exit(1)
	}
	if final.URL != "" && !final.DryRun {
		where := "PROD"
		if final.Slot == coord.DevSlot {
			where = "DEV"
		}
		fmt.Printf("\n%s: %s\n", where, final.URL)
	}
}

// parseMixed is parseLeading for commands that take more words after the
// channel: flags may come between or after them (env set room A=1 --scope prod).
func parseMixed(fs *flag.FlagSet, args []string) (first string, rest []string) {
	var words []string
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			break
		}
		words = append(words, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(words) == 0 {
		return "", nil
	}
	return words[0], words[1:]
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
