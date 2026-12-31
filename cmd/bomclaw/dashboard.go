package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/sandbox"
	"github.com/ngocp/goterm-control/internal/secrets"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ngocp/goterm-control/internal/bot"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/daemon"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/storage"
)

// --- dashboard command ---
//
// The web dashboard, served by a process that is not an agent. It used to be
// part of agent 1's gateway, so restarting agent 1 — a deploy, a model change,
// the restart button on the dashboard itself — took the page down with it.
// See internal/gateway/relay.go for what it answers itself and what it hands
// to an agent.

const defaultDashboardPort = 18780

func runDashboardCommand(args []string) {
	if len(args) > 0 {
		switch args[0] {
		case "install":
			runDashboardInstall(args[1:])
			return
		case "uninstall":
			runDashboardService(args[1:], "uninstall")
			return
		case "restart":
			runDashboardService(args[1:], "restart")
			return
		case "status":
			runDashboardService(args[1:], "status")
			return
		}
	}
	runDashboard(args)
}

func runDashboard(args []string) {
	fs := flag.NewFlagSet("dashboard", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Config of the agent the dashboard acts as (agent 1): coord path, login, identity")
	envPath := fs.String("env", ".env", "Path to .env file")
	bind := fs.String("bind", "127.0.0.1", "Bind address")
	port := fs.Int("port", defaultDashboardPort, "Dashboard port")
	agentURL := fs.String("agent-url", "", "WebSocket address of the agent that answers chat (default: the one --config names, as registered in coord)")
	fs.Parse(args)

	loadEnv(*envPath)

	// Load, not Validate: Validate asks for the agent's model credentials,
	// which this process never uses.
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("dashboard: shutting down...")
		cancel()
	}()

	// The login lives in the agent's own database. Opening the same file
	// means the same accounts and the same sessions: nobody logs in again,
	// and the cookie the browser carries is one the agent accepts too, which
	// is what lets the relay forward it upstream.
	db, err := storage.Open(filepath.Join(cfg.Session.DataDir, "goterm.db"))
	if err != nil {
		log.Fatalf("storage: %v", err)
	}
	defer db.Close()

	if !cfg.Coord.IsEnabled() {
		log.Fatalf("dashboard: coord is disabled in %s — the dashboard reads everything but chat from it", *configPath)
	}
	coordDB, err := openCoordDB(cfg)
	if err != nil {
		log.Fatalf("coord: %v", err)
	}
	defer coordDB.Close()
	// The plugins hub shows each project's plugins as its turns load them,
	// so it reads project trust, and plugins.project_scoped, as they do.
	gateway.InstallPluginTrust(coordDB)
	installMCPToolCounts()
	plugins.SetProjectScoped(cfg.Plugins.ProjectScoped)
	plugins.SetLibraryDir(plugins.DefaultLibraryDir()) // the hub lists what the library holds
	// Where the dashboard is reached, so a command line that saves a wiki page
	// (bomclaw wiki put) can print the link a person opens it at. The
	// dashboard writes it, not the gateways: each gateway has a public host of
	// its own, and only this process serves the rooms and their wiki.
	if u := cfg.Gateway.Auth.BaseURL(); u != "" && coordDB.Meta(coord.DashboardURLKey) != u {
		if err := coordDB.SetMeta(coord.DashboardURLKey, u); err != nil {
			log.Printf("dashboard: record public url: %v", err)
		}
	}

	authMgr := newAuthManager(cfg, db, coordDB)
	if !cfg.Gateway.Auth.Enabled {
		log.Printf("dashboard: auth DISABLED — do not expose this port publicly")
	}

	upstream := func() (string, error) {
		return homeAgentAddr(coordDB, cfg.Agent.ID, *agentURL), nil
	}

	// Deploys read credentials from the Connections page first, .env second.
	deploy.Lookup = secrets.New(secrets.PathBeside(coordDB.Path())).Lookup

	// The credential store's upkeep: .env's model keys brought in once,
	// secrets.yaml sealed, every API key checked daily (credentials.go).
	go credentialUpkeep(ctx, coordDB.Path())

	previews := gateway.NewPreviewManager(coordDB)
	defer previews.StopAll()

	// The ship engine: this process serves the deploy queue, watches PROD
	// and answers GitHub. Others (an agent's tool, the CLI) only enqueue.
	envs := gateway.NewEnvManager(coordDB, previews)
	envs.Dev = gateway.NewDevHost(envs.DataDir)
	envs.Dev.Env = envs.DevEnv
	defer envs.Dev.StopAll()
	envs.OnFinish = append(envs.OnFinish, envs.CommentPreview, gateway.WikiOnDeploy(coordDB))

	// Customer workspaces: their connections, BomClaw's hosting of their
	// sites, the public app gateway (customerhosting.go). A customer's
	// publish fails closed without the sandbox, because its build would
	// otherwise run on this host.
	connectGW, err := newConnectGateway(cfg, coordDB)
	if err != nil {
		log.Printf("connectgw: %v — connections unavailable", err)
	}
	var buildSandbox *sandbox.Manager
	if cfg.Sandbox.Enabled {
		root := cfg.Sandbox.Root
		coord.SetWorkspacesRoot(root)
		_ = os.Setenv(coord.WorkspacesRootEnv, root)
		if buildSandbox, err = sandbox.New(sandbox.Config{Enabled: true, Root: root, Allow: cfg.Sandbox.AllowDomains,
			MemoryMB: cfg.Sandbox.MemoryMB, CPUPercent: cfg.Sandbox.CPUPercent, UIDBase: cfg.Sandbox.UIDBase,
			Network: workspaceNetwork(coordDB), OnBlocked: recordEgressBlock(coordDB)}, nil); err != nil {
			log.Fatalf("sandbox: %v", err)
		}
		defer buildSandbox.Close()
	}
	envs.Isolate = customerIsolation(coordDB, buildSandbox, connectGW, publicOrigin(coordDB))
	previews.ConnectionEnv = previewConnections(coordDB, connectGW, fmt.Sprintf("http://127.0.0.1:%d", *port))
	// A Preview runs the project's dev server on this host: for a customer's
	// project that is its code outside the sandbox, so it is refused until
	// previews run sandboxed. Publishing (built in the sandbox) still works.
	previews.Allowed = func(channelID string) error {
		ws, err := coordDB.ChannelWorkspace(channelID)
		if err != nil {
			return err
		}
		if !coord.Trusted(ws) {
			return fmt.Errorf("Preview chưa mở cho workspace khách (dev server sẽ chạy ngoài sandbox) — dùng publish để xem bản chạy thật")
		}
		return nil
	}
	if connectGW != nil {
		go connectGW.StorageBillingLoop(ctx)
		go connectHousekeeping(ctx, coordDB)
	}
	go envs.Work(ctx)

	askProvider, askModel := bot.CLIOneShot(cfg, models.NewResolver(cfg.Models.Default, cfg.Models.Custom))
	deps := gateway.Deps{
		EgressAllow:  cfg.Sandbox.AllowDomains,
		InviteMail:   inviteMailer(authMgr),
		ApprovalTTL:  time.Duration(cfg.Security.Approvals.TTLMinutes) * time.Minute,
		Preview:      previews,
		Envs:         envs,
		Connect:      connectGW,
		Coord:        coordDB,
		AgentID:      cfg.Agent.ID,
		AgentName:    cfg.Agent.Name,
		OwnerChatID:  ownerChat(cfg),
		Workspace:    cfg.Claude.Workspace,
		ProviderName: cfg.Provider,
		NotesFile:    cfg.Coord.NotesFile,
		ProjectsDir:  cfg.Coord.ProjectsDir,
		SchedulesRun: cfg.Schedules.Enabled,
		ReviveAgent:  reviveAgent,
		Detached:     true,
		// The wiki's Ask: the one-shot backend session titles use.
		OneShot:      askProvider,
		OneShotModel: askModel,
		// The task page shows a run in flight, and runs live in the agent.
		Runs: func() []gateway.RunInfo {
			addr, _ := upstream()
			return agentRuns(addr)
		},
	}

	// Business Object Platform: its database sits beside coord.db, and this
	// process — the one with Envs — executes its pipelines.
	bopStore, err := bop.Open(bop.DefaultPath(coordDB.Path()))
	if err != nil {
		log.Fatalf("bop: %v", err)
	}
	defer bopStore.Close()
	deps.BOP = bopStore
	gateway.RegisterBOPRunners(deps)
	gateway.WatchBOPMentions(deps)
	go bopStore.Work(ctx, "dashboard")
	// System alerts (gateway/alerts.go): this process sees the machine, the
	// clouds and the database, so it is the one that evaluates them.
	go gateway.AlertsLoop(ctx, deps)

	addr := fmt.Sprintf("%s:%d", *bind, *port)
	srv := gateway.NewServer(addr, gateway.NewMethodHandler(deps), nil, resolveDashboardDir(), authMgr)
	srv.SetRelay(&gateway.Relay{Local: gateway.NewMethodHandler(deps), Upstream: upstream})
	srv.SetAuthzDeps(deps)
	srv.Handle(gateway.ProjectPrefix, authMgr.RequireAuthExceptLocal(gateway.ProjectHandler(deps)))
	// Pictures dropped into a message box. The public dashboard is this
	// server, not the agent's gateway, so the route has to be here too.
	srv.Handle(gateway.WikiPrefix, gateway.RoomRoute(deps, authMgr, gateway.WikiPrefix, gateway.WikiHandler(deps)))
	srv.Handle(gateway.UploadsPrefix, authMgr.RequireAuth(gateway.UploadsHandler(gateway.UploadsDir(), deps.Coord)))
	// The editor's terminal. Its own auth check (a login, never the loopback
	// exemption) lives in the handler: it hands out a shell.
	srv.Handle(gateway.TerminalPath, gateway.TerminalHandler(coordDB, authMgr))
	// Project dev servers, proxied — see internal/gateway/preview.go.
	srv.Handle(gateway.PreviewPrefix, previews.Handler(authMgr))
	// DEV, as deployed — see internal/gateway/devhost.go.
	srv.Handle(gateway.DevPrefix, envs.Dev.Handler(authMgr))
	srv.Wrap(gateway.DevLinks)
	// Google sign-in for the Google connectors (Gmail, Drive, Sheets…).
	oauth := gateway.ConnectorsOAuthHandler(deps, authMgr)
	srv.Handle(connectors.StartPath, oauth)
	srv.Handle(connectors.CallbackPath, oauth)
	// GitHub posts pushes and pull requests here. No login: every request
	// is signed with the machine's webhook secret (internal/gateway/shiphook.go).
	srv.Handle(gateway.GitHubHookPath, envs.GitHubHook())
	if connectGW != nil {
		srv.Handle("/gw/", appGateway(coordDB, connectGW))
	}
	// Inbound business webhooks: the hook's secret is the credential, no login.
	srv.Handle(gateway.BOPHookPrefix, gateway.BOPHookHandler(deps))
	if h := cfg.Gateway.Auth.PublicHost; h != "" {
		gateway.SaveOrigin(coordDB.Path(), "https://"+h)
	}

	if err := daemon.KillStaleListeners(*port); err != nil {
		log.Printf("warning: stale PID cleanup: %v", err)
	}
	up, _ := upstream()
	log.Printf("bomclaw dashboard starting on %s (chat relayed to %s)", addr, up)
	if err := srv.Start(ctx); err != nil {
		log.Printf("dashboard: %v", err)
	}
}

// homeAgentAddr is the agent chat is relayed to: the flag when given, else
// what that agent registered in coord, else agent 1's default address.
func homeAgentAddr(cdb *coord.DB, agentID, override string) string {
	if override != "" {
		return override
	}
	if agents, err := cdb.ListAgents(); err == nil {
		for _, a := range agents {
			if a.ID == agentID && a.WSAddr != "" {
				return a.WSAddr
			}
		}
	}
	return "ws://127.0.0.1:18789/ws"
}

// agentRuns asks the agent what it is running. Nil when it is not answering —
// the page then shows no live run, which is true from where it stands.
func agentRuns(wsAddr string) []gateway.RunInfo {
	url, err := gateway.PeerURL(wsAddr, "/api/status")
	if err != nil {
		return nil
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(url)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var st gateway.StatusResult
	if json.NewDecoder(resp.Body).Decode(&st) != nil {
		return nil
	}
	return st.Runs
}

func runDashboardInstall(args []string) {
	fs := flag.NewFlagSet("dashboard install", flag.ExitOnError)
	port := fs.Int("port", defaultDashboardPort, "Dashboard port")
	bind := fs.String("bind", "127.0.0.1", "Bind address")
	configPath := fs.String("config", "config.yaml", "Config of the agent the dashboard acts as (agent 1)")
	envPath := fs.String("env", ".env", "Path to .env file")
	force := fs.Bool("force", false, "Force reinstall even if already installed")
	fs.Parse(args)

	svc, err := daemon.ResolveDashboard()
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}
	if !*force {
		if installed, _ := svc.IsInstalled(); installed {
			fmt.Printf("Dashboard service already installed (%s). Use --force to reinstall.\n", svc.Label())
			fmt.Printf("Unit: %s\n", svc.UnitPath())
			return
		}
	}
	binPath, err := resolveBinaryPath()
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	// Only HOME: the dashboard runs no model and no bot, so the API key and
	// the Telegram token the gateway's unit carries have no business here.
	env := map[string]string{}
	if home, err := os.UserHomeDir(); err == nil {
		env["HOME"] = home
	}

	ctx := context.Background()
	if err := svc.Install(ctx, daemon.InstallArgs{
		BinaryPath:  binPath,
		Command:     "dashboard",
		Port:        *port,
		Bind:        *bind,
		ConfigPath:  resolveAbsPath(*configPath),
		EnvFile:     resolveAbsPath(*envPath),
		Environment: env,
		Description: "BomClaw Dashboard",
		Force:       *force,
	}); err != nil {
		log.Fatalf("install failed: %v", err)
	}
	fmt.Printf("Dashboard service installed via %s\nUnit: %s\n", svc.Label(), svc.UnitPath())

	fmt.Print("Waiting for the dashboard to become healthy...")
	if res, err := daemon.WaitForHealthy(ctx, *port, *bind, daemon.HealthOpts{}); err != nil {
		fmt.Printf(" timeout\n")
		fmt.Fprintf(os.Stderr, "Warning: %v\nCheck logs: ~/.goterm/logs/dashboard.err.log\n", err)
	} else {
		fmt.Printf(" ok (%s)\n", res.Elapsed.Round(time.Millisecond))
	}
	fmt.Printf("\nPoint the tunnel at http://%s:%d to serve it publicly.\n", *bind, *port)
}

func runDashboardService(args []string, action string) {
	fs := flag.NewFlagSet("dashboard "+action, flag.ExitOnError)
	fs.Parse(args)

	svc, err := daemon.ResolveDashboard()
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch action {
	case "uninstall":
		err = svc.Uninstall(ctx)
	case "restart":
		err = svc.Restart(ctx)
	case "status":
		rt, rerr := svc.ReadRuntime()
		if rerr != nil {
			log.Fatalf("status: %v", rerr)
		}
		fmt.Printf("Dashboard (%s): %s", svc.UnitPath(), rt.Status)
		if rt.PID > 0 {
			fmt.Printf(", pid %d", rt.PID)
		}
		fmt.Println()
		return
	}
	if err != nil {
		log.Fatalf("%s: %v", action, err)
	}
	fmt.Printf("Dashboard service: %s done\n", action)
}
