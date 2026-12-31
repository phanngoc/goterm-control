package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/ngocp/goterm-control/internal/bop"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/mcpserver"
	"github.com/ngocp/goterm-control/internal/secrets"
)

// `bomclaw mcp` is bomclaw's own MCP server, on stdio. The bundled "publish"
// plugin starts it inside every agent turn, so publishing a project is a tool
// in the model's tool list — the same thing the dashboard's Publish button
// does, through the same EnvManager, announced in the same room.
//
// stdout is the protocol. Nothing else may be printed to it.

func runMCP(args []string) {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprintln(os.Stderr, `Usage: bomclaw mcp [connectors]

Serves bomclaw's tools over MCP (stdio), for an agent's CLI:
  publish_status   where a project's PROD is: provider, account, plan, live URL
  publish_setup    declare how a project publishes (bomclaw.json "deploy")
  publish          build and publish a project to PROD, and say so in its room

bomclaw mcp bop serves the Business Object Platform to an agent:
  bop_schema, bop_query, bop_context, bop_search, bop_create, bop_update,
  bop_transition, bop_note, bop_list, bop_runs

bomclaw mcp env looks at a project's running PROD, changing nothing:
  env_status, env_logs, env_metrics

bomclaw mcp wiki serves the room's wiki:
  wiki_list, wiki_search, wiki_read, wiki_write, wiki_backlinks

bomclaw mcp connectors serves the Connectors panel instead:
  connectors_list, connector_guide, connector_connect, connector_verify,
  connector_enable, connector_disable, connector_disconnect

The project is the "project" argument, else $BOMCLAW_PROJECT,
$BOMCLAW_TASK_CHANNEL, or the project whose folder the agent is in.`)
		return
	}
	db, err := coord.Open(coord.DefaultPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	deploy.Lookup = secrets.New(secrets.PathBeside(db.Path())).Lookup

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &mcpserver.Server{Name: "bomclaw", Version: "1", Tools: publishTools(db, gateway.NewEnvManager(db, nil), nil)}
	if len(args) > 0 && args[0] == "connectors" {
		// The operator's turn: w_default's connections, the same tools as a
		// customer's (connectiontools.go).
		sc := coord.Scope{Workspace: coord.DefaultWorkspaceID, Agent: strings.TrimSpace(os.Getenv("BOMCLAW_AGENT_ID")), Via: "turn", Env: coord.EnvPreview}
		if c, err := mcpProject(db, nil); err == nil && c != nil {
			sc.Channel = c.ID
			if c.WorkspaceID != "" {
				sc.Workspace = c.WorkspaceID
			}
		}
		gw, err := localConnectGateway(db)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp connectors: %v — connection_test unavailable\n", err)
			gw = nil
		}
		srv = &mcpserver.Server{Name: "bomclaw-connectors", Version: "1", Tools: connectionTools(db, gw, sc, publicOrigin(db))}
	}
	if len(args) > 0 && args[0] == "env" {
		srv = &mcpserver.Server{Name: "bomclaw-env", Version: "1", Instructions: envInstructions,
			Tools: envTools(db, gateway.NewEnvManager(db, nil))}
	}
	if len(args) > 0 && args[0] == "wiki" {
		srv = &mcpserver.Server{Name: "bomclaw-wiki", Version: "1", Instructions: wikiInstructions, Tools: wikiTools(db, nil)}
	}
	if len(args) > 0 && args[0] == "bop" {
		store, err := bop.Open(bop.DefaultPath(db.Path()))
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp: bop: %v\n", err)
			os.Exit(1)
		}
		defer store.Close()
		store.SetLinkChecker(gateway.BOPLinkChecker(db))
		agent := strings.TrimSpace(os.Getenv("BOMCLAW_AGENT_ID"))
		srv = &mcpserver.Server{Name: "bomclaw-business", Version: "1", Instructions: bop.AgentInstructions,
			Tools: bop.AgentTools(store, bop.AgentActor(agent, coordMembership(db)))}
	}
	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "mcp: %v\n", err)
	}
}

// coordMembership adapts coord's workspace membership to bop's lookup.
func coordMembership(db *coord.DB) bop.MemberLookup {
	return func(kind, id string) (map[string]string, error) {
		ws, err := db.WorkspacesFor(kind, id)
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(ws))
		for _, w := range ws {
			out[w.ID] = w.Role
		}
		return out, nil
	}
}

var projectArg = map[string]any{
	"type":        "string",
	"description": "Project room: ch_<name> or <name>. Optional — defaults to the project you are working in.",
}

func publishTools(db *coord.DB, envs *gateway.EnvManager, sc *coord.Scope) []mcpserver.Tool {
	agent := strings.TrimSpace(os.Getenv("BOMCLAW_AGENT_ID"))
	return []mcpserver.Tool{
		{
			Name: "publish_status",
			Description: "Where a project's PROD (public site) stands: provider, whether it is connected, account, plan, " +
				"services, live URL and last publish — and whether publishing is set up. Changes nothing.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{"project": projectArg}},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := projectIn(db, sc, raw)
				if err != nil {
					return "", err
				}
				return describeStatus(envs.Status(ctx, c.ID)), nil
			},
		},
		{
			Name: "publish_setup",
			Description: "Declare how a project publishes to PROD (writes \"deploy\" into its bomclaw.json). Needed once, " +
				"before the first publish. A site already live on Cloudflare under another name is adopted when " +
				"publish_status found it — its Worker name and domain are kept unless you pass others.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"project":  projectArg,
				"static":   map[string]any{"type": "string", "description": "Folder of built files (dist, build, out, public…). Guessed when omitted."},
				"build":    map[string]any{"type": "string", "description": "Command that builds it, e.g. npm run build"},
				"domain":   map[string]any{"type": "string", "description": "Hostname on one of the account's zones, e.g. app.bomclaw.org"},
				"name":     map[string]any{"type": "string", "description": "Worker name; default from the room"},
				"spa":      map[string]any{"type": "boolean", "description": "Serve index.html for unknown paths (client-side router)"},
				"database": map[string]any{"type": "string", "description": "Local SQLite file to host as D1, relative to the project"},
				"main":     map[string]any{"type": "string", "description": "Optional Worker script (an API in front of the files)"},
				"provider": map[string]any{"type": "string", "enum": publishTargets(),
					"description": "Where PROD lives: cloudflare (default; sites, Workers, D1), fly (Docker apps), aws (static on S3+CloudFront, or a Dockerfile on ECS Fargate), vercel (built folder, or a framework Vercel builds)"},
				"dockerfile": map[string]any{"type": "string", "description": "fly / aws: the project's Dockerfile, for an app that runs a server"},
				"port":       map[string]any{"type": "integer", "description": "fly / aws: the port the image listens on (default 8080)"},
				"region":     map[string]any{"type": "string", "description": "fly region (sin) or AWS region (ap-southeast-1)"},
				"framework":  map[string]any{"type": "string", "description": "vercel: Vercel builds the source (nextjs, vite, astro…) instead of uploading static"},
				"replace":    map[string]any{"type": "boolean", "description": "Replace a declaration that already exists"},
			}},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := projectIn(db, sc, raw)
				if err != nil {
					return "", err
				}
				var a struct {
					Static, Build, Domain, Name, Database, Main string
					Provider, Dockerfile, Region, Framework     string
					Port                                        int
					SPA, Replace                                bool
				}
				_ = json.Unmarshal(raw, &a)
				if old, err := deploy.Read(c.Workspace); err == nil && old != nil && !a.Replace {
					return "", fmt.Errorf("%s already publishes (bomclaw.json has \"deploy\"); pass replace=true to change it", c.ID)
				}
				// Adopt a site that is live without a declaration.
				st := envs.Status(ctx, c.ID)
				if st.Prod.DiscoveredFrom != "" {
					if a.Name == "" {
						a.Name = st.Prod.Name
					}
					if a.Domain == "" && len(st.Prod.Domains) > 0 {
						a.Domain = st.Prod.Domains[0]
					}
				}
				if sc != nil {
					// A customer's site is hosted by BomClaw: Cloudflare, on a
					// workers.dev address, no custom domain on BomClaw's zones.
					if a.Provider != "" && a.Provider != "cloudflare" {
						return "", fmt.Errorf("BomClaw hosts customer sites on Cloudflare; %q is not available here", a.Provider)
					}
					a.Provider, a.Domain, a.Dockerfile = "cloudflare", "", ""
				}
				target := a.Provider
				if target == "" {
					target = st.Prod.Provider
				}
				if target == "" {
					target = deploy.DefaultTarget
				}
				s := &deploy.Spec{Target: target, Static: a.Static, Build: a.Build, Domain: a.Domain,
					Name: a.Name, SPA: a.SPA, Main: a.Main, Dockerfile: a.Dockerfile, Port: a.Port,
					Region: a.Region, Framework: a.Framework}
				if s.Static == "" && s.Main == "" && s.Dockerfile == "" && s.Framework == "" {
					if s.Static = guessStatic(c.Workspace); s.Static == "" {
						return "", fmt.Errorf("no built folder found (dist/, build/, out/, public/ with an index.html) — build first, or pass static")
					}
				}
				if a.Database != "" {
					s.Database = &deploy.Database{Engine: "sqlite", File: a.Database}
				}
				raw2, _ := json.Marshal(map[string]any{"deploy": s})
				if _, err := deploy.Parse(raw2); err != nil {
					return "", err
				}
				if err := deploy.Write(c.Workspace, s); err != nil {
					return "", err
				}
				return fmt.Sprintf("Wrote \"deploy\" to %s.\n\n%s", filepath.Join(c.Workspace, deploy.Manifest),
					describeStatus(envs.Status(ctx, c.ID))), nil
			},
		},
		{
			Name: "publish",
			Description: "Build and publish a project to PROD — the dashboard's Publish button. Runs its build, uploads, " +
				"attaches its domain, and announces the result in the project's room. Takes minutes; answers when done " +
				"with the live URL and the end of the log. with_database REPLACES the PROD tables with the local file: " +
				"only when the person asked for it. dry_run builds and checks without publishing. What is published is the " +
				"last COMMIT (a clean checkout), not uncommitted edits — commit first, or pass include_uncommitted. If the " +
				"project declares a health check and the new version fails it, PROD is returned to the previous version " +
				"and this reports the failure. A project with a DEV gets the commit deployed there first. Deployments queue: one at a time per project, across people and agents.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"project":       projectArg,
				"dry_run":       map[string]any{"type": "boolean", "description": "Build and check only; nothing is published"},
				"with_database": map[string]any{"type": "boolean", "description": "Also upload the local database — replaces PROD data (a backup of PROD's is kept first)"},
				"include_uncommitted": map[string]any{"type": "boolean",
					"description": "Publish the folder as it is, uncommitted files included. Default false: a clean checkout of HEAD is published, so commit your work first"},
				"commit": map[string]any{"type": "string", "description": "Publish this commit instead of HEAD"},
			}},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := projectIn(db, sc, raw)
				if err != nil {
					return "", err
				}
				var a struct {
					DryRun             bool   `json:"dry_run"`
					WithDatabase       bool   `json:"with_database"`
					IncludeUncommitted bool   `json:"include_uncommitted"`
					Commit             string `json:"commit"`
				}
				_ = json.Unmarshal(raw, &a)
				by := mcpActor(agent)
				d, err := envs.Enqueue(gateway.ShipRequest{ChannelID: c.ID, By: by, Trigger: "agent",
					DryRun: a.DryRun, WithDB: a.WithDatabase, AllowDirty: a.IncludeUncommitted, Commit: strings.TrimSpace(a.Commit),
					TaskID: turnTask(sc), Thread: turnThread(sc)})
				if err != nil {
					return "", err
				}
				if sc == nil {
					return awaitOrLeave(ctx, db, envs, d, "Published")
				}
				return awaitDeployment(ctx, envs, d, "Published")
			},
		},
		{
			Name: "publish_history",
			Description: "A project's deployments, newest first: id, status, what (publish, rollback, preview), the commit, who " +
				"asked and how, health check, URL. Use it to see what is live, why a publish failed, and which id to roll back to.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"project": projectArg,
				"limit":   map[string]any{"type": "integer", "description": "How many (default 10)"},
			}},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := projectIn(db, sc, raw)
				if err != nil {
					return "", err
				}
				var a struct {
					Limit int `json:"limit"`
				}
				_ = json.Unmarshal(raw, &a)
				if a.Limit <= 0 {
					a.Limit = 10
				}
				list, err := db.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Limit: a.Limit})
				if err != nil {
					return "", err
				}
				if len(list) == 0 {
					return "No deployments of " + c.ID + " yet.", nil
				}
				var b strings.Builder
				for _, d := range list {
					b.WriteString(describeDeployment(&d) + "\n")
				}
				return b.String(), nil
			},
		},
		{
			Name:        "publish_logs",
			Description: "The output of one deployment (default: the newest): build, upload, health check, and the error if it failed.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"project": projectArg,
				"id":      map[string]any{"type": "string", "description": "Deployment id (dep_…) from publish_history; default the newest"},
				"lines":   map[string]any{"type": "integer", "description": "How many lines from the end (default 80)"},
			}},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := projectIn(db, sc, raw)
				if err != nil {
					return "", err
				}
				var a struct {
					ID    string `json:"id"`
					Lines int    `json:"lines"`
				}
				_ = json.Unmarshal(raw, &a)
				if a.Lines <= 0 {
					a.Lines = 80
				}
				if a.ID == "" {
					list, err := db.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Limit: 1})
					if err != nil || len(list) == 0 {
						return "No deployments of " + c.ID + " yet.", err
					}
					a.ID = list[0].ID
				}
				d, err := db.GetDeployment(a.ID)
				if err != nil {
					return "", err
				}
				if d.ChannelID != c.ID {
					return "", fmt.Errorf("%s is not a deployment of %s", a.ID, c.ID)
				}
				return describeDeployment(d) + "\n\n" + lastLines(envs.LogOf(d.ID), a.Lines), nil
			},
		},
		{
			Name: "publish_rollback",
			Description: "Return PROD to an earlier version — the one before what is live, or the deployment named by id " +
				"(from publish_history). Where the provider kept that version it is switched back in seconds, otherwise its " +
				"commit is rebuilt. Announced in the project's room. Use it when a publish broke PROD; say what you rolled back and why.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"project": projectArg,
				"id":      map[string]any{"type": "string", "description": "Deployment to return to (dep_…); default: the last good one before the live version"},
			}},
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				c, err := projectIn(db, sc, raw)
				if err != nil {
					return "", err
				}
				var a struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &a)
				d, err := envs.Enqueue(gateway.ShipRequest{ChannelID: c.ID, Kind: coord.DeployKindRollback,
					By: mcpActor(agent), Trigger: "agent", TargetID: strings.TrimSpace(a.ID),
					TaskID: turnTask(sc), Thread: turnThread(sc)})
				if err != nil {
					return "", err
				}
				return awaitDeployment(ctx, envs, d, "Rolled back")
			},
		},
	}
}

// turnTask and turnThread are where the turn is, so the outcome of what it
// publishes is said there and not as a new message in the room. The process
// environment is the turn's only on the operator's stdio server; for a
// customer's turn (sc) this is the gateway's own.
func turnTask(sc *coord.Scope) string {
	if sc != nil {
		return sc.Task
	}
	return os.Getenv("BOMCLAW_TASK_ID")
}

func turnThread(sc *coord.Scope) string {
	if sc != nil {
		return ""
	}
	return os.Getenv("BOMCLAW_MENTION_ID")
}

// publishTargets are the providers bomclaw publishes to.
func publishTargets() []string {
	var out []string
	for _, n := range deploy.Available() {
		if n != deploy.HostTarget {
			out = append(out, n)
		}
	}
	return out
}

func mcpActor(agent string) coord.Member {
	if agent == "" {
		agent = "bomclaw"
	}
	return coord.Member{Kind: coord.MemberAgent, ID: agent}
}

// awaitDeployment follows a queued deployment to its end and says how it
// went, with the end of its log.
func awaitDeployment(ctx context.Context, envs *gateway.EnvManager, d *coord.Deployment, done string) (string, error) {
	wctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	final, err := envs.Await(wctx, d.ID)
	tail := lastLines(envs.LogOf(d.ID), 30)
	if err != nil {
		return tail, fmt.Errorf("deployment %s is still %s: %w (publish_logs follows it)", d.ID, final.Status, err)
	}
	if final.Status != coord.DeploySucceeded {
		return tail, fmt.Errorf("deployment %s %s: %s", final.ID, final.Status, final.Error)
	}
	head := fmt.Sprintf("%s %s (deployment %s", done, final.ChannelID, final.ID)
	if final.Commit != "" {
		head += ", commit " + shortCommit(final.Commit)
	}
	head += ")"
	switch {
	case final.DryRun:
		head = "Dry run passed — nothing was published."
	case final.URL != "":
		head += " → " + final.URL + " (announced in the room)."
	default:
		head += " (announced in the room)."
	}
	if final.ReleaseID != "" {
		head += "\nPassed DEV as " + final.ReleaseID + "."
	}
	if final.Slot != "" {
		head = strings.Replace(head, " (announced in the room).", " (behind the dashboard login).", 1)
	}
	if final.Health != "" {
		head += "\nHealth check: " + final.Health
	}
	return head + "\n\n" + tail, nil
}

func shortCommit(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// describeDeployment is one ledger row on one line.
func describeDeployment(d *coord.Deployment) string {
	what := d.Kind
	if d.Slot != "" {
		what += " " + d.Slot
	}
	if d.SkipDev {
		what += " (DEV skipped)"
	}
	if d.DryRun {
		what += " (dry run)"
	}
	line := fmt.Sprintf("%s  %-9s %s", d.ID, d.Status, what)
	if d.Commit != "" {
		line += "  " + shortCommit(d.Commit)
		if d.Source == deploy.SourceWorkdir && d.Dirty > 0 {
			line += fmt.Sprintf("+%d uncommitted", d.Dirty)
		}
	}
	if d.Subject != "" {
		line += " " + strconv.Quote(d.Subject)
	}
	line += fmt.Sprintf("  by %s via %s  %s", d.ActorID, d.Trigger, d.Created)
	if d.Health != "" {
		line += "  health: " + d.Health
	}
	if d.URL != "" {
		line += "  " + d.URL
	}
	if d.Error != "" {
		line += "  error: " + d.Error
	}
	return line
}

// projectIn finds the project a tool call is about: anywhere on this machine
// for the operator's own stdio server (sc nil), and only among the scope's
// workspace's rooms when the gateway serves a customer's turn.
func projectIn(db *coord.DB, sc *coord.Scope, raw json.RawMessage) (*coord.Channel, error) {
	if sc == nil {
		return mcpProject(db, raw)
	}
	var a struct {
		Project string `json:"project"`
	}
	_ = json.Unmarshal(raw, &a)
	c, err := db.ScopeChannel(*sc, a.Project)
	if err != nil {
		return nil, err
	}
	if c.Workspace == "" {
		return nil, fmt.Errorf("%s is a room with no project folder", c.ID)
	}
	return c, nil
}

// mcpProject finds the project a tool call is about.
func mcpProject(db *coord.DB, raw json.RawMessage) (*coord.Channel, error) {
	var a struct {
		Project string `json:"project"`
	}
	_ = json.Unmarshal(raw, &a)
	id := strings.TrimSpace(a.Project)
	for _, env := range []string{"BOMCLAW_PROJECT", "BOMCLAW_TASK_CHANNEL"} {
		if id == "" {
			id = strings.TrimSpace(os.Getenv(env))
		}
	}
	if id != "" {
		c, err := db.GetChannel(id)
		if err != nil && !strings.HasPrefix(id, "ch_") {
			c, err = db.GetChannel("ch_" + id)
		}
		if err != nil {
			if all, lerr := db.ListChannels("", ""); lerr == nil {
				for i := range all {
					if strings.EqualFold(all[i].Name, strings.TrimPrefix(id, "#")) {
						c, err = &all[i], nil
						break
					}
				}
			}
		}
		if err != nil {
			return nil, fmt.Errorf("no project room %q", id)
		}
		if c.Workspace == "" {
			return nil, fmt.Errorf("%s is a room with no project folder", c.ID)
		}
		return c, nil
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
	return nil, fmt.Errorf("which project? pass project (ch_<name>) — not inside a project folder")
}

// describeStatus is env.status in the words a model acts on.
func describeStatus(st gateway.EnvStatus) string {
	var b strings.Builder
	p := st.Prod
	fmt.Fprintf(&b, "Project %s (%s)\n", st.ChannelID, st.ProjectDir)
	provider := orDefault(p.Title, orDefault(p.Provider, "Cloudflare"))
	if !p.Connected {
		fmt.Fprintf(&b, "%s: NOT connected — %s\n", provider, p.Error)
		return b.String()
	}
	fmt.Fprintf(&b, "%s: connected", provider)
	if a := p.Account; a != nil {
		if a.Name != "" {
			fmt.Fprintf(&b, " · account %s", a.Name)
		}
		if a.Plan != "" {
			fmt.Fprintf(&b, " · Workers plan %s", a.Plan)
		}
		for _, z := range a.Zones {
			fmt.Fprintf(&b, " · zone %s on %s", z.Zone, z.Plan)
		}
	}
	b.WriteString("\n")
	if len(p.Services) > 0 {
		fmt.Fprintf(&b, "Services: %s\n", strings.Join(p.Services, ", "))
	}
	switch {
	case p.Deployed:
		fmt.Fprintf(&b, "PROD: live at %s (Worker %s, published %s)\n", p.URL, p.Name, p.DeployedAt)
	case p.Error != "":
		fmt.Fprintf(&b, "PROD: error — %s\n", p.Error)
	default:
		b.WriteString("PROD: not published yet\n")
	}
	switch {
	case st.Declared:
		b.WriteString("Publishing is set up (bomclaw.json \"deploy\") — call publish.\n")
	case p.DiscoveredFrom != "":
		fmt.Fprintf(&b, "Live but NOT set up for publishing from here (matched by %s). Call publish_setup to adopt it, then publish.\n", p.DiscoveredFrom)
	default:
		b.WriteString("Publishing is NOT set up — call publish_setup (static folder, build command, domain), then publish.\n")
	}
	if p.WantDomain != "" && !contains(p.Domains, p.WantDomain) {
		fmt.Fprintf(&b, "Domain %s is attached on the next publish.\n", p.WantDomain)
	}
	if st.Error != "" {
		fmt.Fprintf(&b, "Note: %s\n", st.Error)
	}
	return b.String()
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = append([]string{"…"}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}
