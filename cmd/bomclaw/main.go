package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/ngocp/goterm-control/internal/approvals"
	"github.com/ngocp/goterm-control/internal/billing"
	"github.com/ngocp/goterm-control/internal/claude"
	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/opencode"
	"github.com/ngocp/goterm-control/internal/router"
	"github.com/ngocp/goterm-control/internal/sandbox"
	"github.com/ngocp/goterm-control/internal/secrets"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"net"
	"path/filepath"
	"runtime"

	"github.com/ngocp/goterm-control/internal/agent"
	"github.com/ngocp/goterm-control/internal/bench"
	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/bot"
	"github.com/ngocp/goterm-control/internal/browserbridge"
	"github.com/ngocp/goterm-control/internal/channel"
	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/config"
	agentctx "github.com/ngocp/goterm-control/internal/context"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/daemon"
	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/fsguard"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/reporter"
	"github.com/ngocp/goterm-control/internal/scheduler"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/skills"
	"github.com/ngocp/goterm-control/internal/storage"
	"github.com/ngocp/goterm-control/internal/taskrunner"
	"github.com/ngocp/goterm-control/internal/tools"
	"github.com/ngocp/goterm-control/internal/trace"
)

// loadEnv reads KEY=VALUE pairs from a .env file into the process environment.
func loadEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if os.Getenv(k) == "" {
			os.Setenv(k, v)
		}
	}
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	// Inside a customer's sandbox, ch / task / artifact go through the
	// gateway (remotecli.go); everywhere else this returns false.
	if runRemote(os.Args[1:]) {
		return
	}

	switch os.Args[1] {
	case "gateway":
		// Check for gateway subcommands (install, uninstall, start, stop, restart, status)
		if len(os.Args) > 2 {
			switch os.Args[2] {
			case "install":
				runGatewayInstall(os.Args[3:])
				return
			case "uninstall":
				runGatewayUninstall(os.Args[3:])
				return
			case "start":
				runGatewayStart(os.Args[3:])
				return
			case "stop":
				runGatewayStop(os.Args[3:])
				return
			case "restart":
				runGatewayRestart(os.Args[3:])
				return
			case "status":
				runGatewayServiceStatus(os.Args[3:])
				return
			}
		}
		runGateway(os.Args[2:])
	case "dashboard":
		runDashboardCommand(os.Args[2:])
		return
	case "runtime":
		runRuntime(os.Args[2:])
		return
	case "passwd":
		runPasswdCmd(os.Args[2:])
	case "user":
		runUser(os.Args[2:])
	case "workspace", "ws":
		runWorkspace(os.Args[2:])
	case "send":
		runSend(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "task":
		runTask(os.Args[2:])
	case "schedule":
		runSchedule(os.Args[2:])
	case "heartbeat":
		runHeartbeat(os.Args[2:])
	case "note":
		runNote(os.Args[2:])
	case "inbox":
		runInbox(os.Args[2:])
	case "msg":
		runMsg(os.Args[2:])
	case "ch", "channel":
		runChannel(os.Args[2:])
	case "preview":
		runPreview(os.Args[2:])
	case "env":
		runEnv(os.Args[2:])
	case "mcp":
		runMCP(os.Args[2:])
	case "storage":
		runStorage(os.Args[2:])
	case "sandbox":
		runSandbox(os.Args[2:])
	case "sandbox-relay":
		runSandboxRelay(os.Args[2:])
	case "secrets", "secret":
		runSecrets(os.Args[2:])
	case "credentials", "credential", "creds":
		runCredentials(os.Args[2:])
	case "vault":
		runVault(os.Args[2:])
	case "connectors", "connector", "connections", "connection":
		runConnectors(os.Args[2:])
	case "skills", "skill":
		runSkills(os.Args[2:])
	case "plugins", "plugin":
		runPlugins(os.Args[2:])
	case "infra":
		runInfra(os.Args[2:])
	case "hook":
		runHook(os.Args[2:])
	case "approve":
		runApprove(os.Args[2:])
	case "artifact":
		runArtifact(os.Args[2:])
	case "wiki":
		runWiki(os.Args[2:])
	case "bop", "biz":
		runBOP(os.Args[2:])
	case "agents":
		runAgents(os.Args[2:])
	case "bench":
		runBench(os.Args[2:])
	case "econ":
		runEcon(os.Args[2:])
	case "models":
		runModels(os.Args[2:])
	case "chat":
		runChat(os.Args[2:])
	case "browser":
		runBrowser(os.Args[2:])
	case "accounts":
		runAccounts(os.Args[2:])
	case "memory":
		runMemory(os.Args[2:])
	case "ci":
		runCI(os.Args[2:])
	case "deploy":
		runDeploy(os.Args[2:])
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`BomClaw — lean AI agent for remote host control

Usage:
  bomclaw <command> [flags]

Commands:
  gateway            Start the gateway in foreground
  gateway install    Install as a background service (systemd / launchd / Scheduled Task)
  gateway uninstall  Remove the background service
  gateway start      Start the installed service
  gateway stop       Stop the installed service
  gateway restart    Restart the installed service
  gateway status     Show service status and health
  dashboard          Serve the web dashboard in its own process (install/uninstall/restart/status)
  runtime            Supervise project servers in place of pm2 (serve/install/restart/status)
  infra              What runs on this machine: apps, LaunchAgents, ports (run/adopt/migrate-pm2)
  deploy resume      End of scripts/deploy.sh all: hand the outcome back to the sessions that ran it
  ci                 Wait for a pull request's checks without holding the turn: wait | list | cancel
  send               Send a message to the agent via gateway
  status             Show gateway status (via WebSocket)
  models             List available models
  chat               Interactive CLI chat with the agent (no gateway needed)
  browser            Drive the user's browser via the Browser Bridge extension
  accounts           Show the credential pool and which accounts are healthy
  agents             List agents registered in the shared database
  bench              Measure the agents: value delivered against a person's attention
  econ               Agents' economics: token burn, cost, task completion, judge scores
  task               Create, claim and finish work shared between agents
  schedule           Timed work: run a task or a command on a cron, interval or one-shot
  heartbeat          This agent's scratchpad and its periodic look at it
  memory             This agent's own memory: search | get | add
  note               Record and search what the agents have learned
  inbox              Read messages other agents sent to this one
  msg                Send a message to another agent
  ch                 Shared channels: post, read, thread, mention
  preview            Set up and check a project's Preview button (bomclaw.json)
  artifact           Store and fetch what a task produced
  wiki               A room's documents (md, html…): list, get, put, rm
  bop                Business Object Platform: apps, install, schema, query, records, transitions, runs
  skills             What this agent can do, and when each skill applies
  plugins            The agent's toolkit as plugins: list, enable, configure, trust, new
  passwd             Set the operator's dashboard password (creates the account if none)
  user               Accounts: list | create | passwd | admin  (docs/workspaces.md)
  workspace          Workspaces: list | create | members | add-user | add-agent | invite
  help               Show this help`)
}

// --- gateway command ---

// resolveDashboardDir finds the built dashboard. Under launchd the process
// cwd is "/" (no WorkingDirectory in the plist), so a cwd-relative path 404s;
// fall back to the directory the binary lives in (the project root).
func resolveDashboardDir() string {
	const rel = "dashboard/dist"
	if _, err := os.Stat(rel); err == nil {
		return rel
	}
	if exe, err := os.Executable(); err == nil {
		exe, _ = filepath.EvalSymlinks(exe)
		dir := filepath.Join(filepath.Dir(exe), rel)
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
	log.Printf("gateway: dashboard assets not found (%s) — dashboard disabled", rel)
	return ""
}

func runGateway(args []string) {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to config file")
	envPath := fs.String("env", ".env", "Path to .env file")
	bind := fs.String("bind", "127.0.0.1", "Bind address")
	port := fs.Int("port", 18789, "Gateway port")
	logFile := fs.String("log-file", "", "Also append log output to this file (Task Scheduler cannot redirect a task's output)")
	hideConsole := fs.Bool("hide-console", false, "Hide the console window this process owns (Windows service use; ignored elsewhere)")
	fs.Parse(args)

	// First, and before any logging: a hidden window should never have been
	// seen at all. hideConsoleWindow declines if the console is shared with a
	// terminal, so passing this interactively cannot hide the user's shell.
	if *hideConsole {
		hideConsoleWindow()
	}

	// Then logging, before anything else logs, or the first lines only reach
	// stderr — which nobody is reading once the window is hidden.
	if *logFile != "" {
		startFileLogging(*logFile)
	}

	loadEnv(*envPath)

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		log.Fatalf("config: %v", err)
	}
	configureFSGuard(cfg, true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("shutting down...")
		cancel()
	}()

	// Every CLI subprocess this gateway spawns inherits this, so when the agent
	// runs `bomclaw task`/`note`/`msg` from its shell it is identified as
	// itself. Without it the CLI fell back to a default and agent 2's work was
	// silently attributed to agent 1.
	if err := os.Setenv("BOMCLAW_AGENT_ID", cfg.Agent.ID); err != nil {
		log.Printf("gateway: could not export BOMCLAW_AGENT_ID: %v", err)
	}
	// And the database itself. Without this a gateway with a non-default
	// coord.path had agents whose `task done` / `task block` landed in the
	// default database, where the task does not exist.
	if cfg.Coord.Path != "" {
		if err := os.Setenv("BOMCLAW_COORD_DB", cfg.Coord.Path); err != nil {
			log.Printf("gateway: could not export BOMCLAW_COORD_DB: %v", err)
		}
	}
	// And its own memory, which its prompt only has the index of.
	if cfg.Memory.Enabled && cfg.Memory.Dir != "" {
		if err := os.Setenv("BOMCLAW_MEMORY_DIR", cfg.Memory.Dir); err != nil {
			log.Printf("gateway: could not export BOMCLAW_MEMORY_DIR: %v", err)
		}
	}
	// Same reason for artifacts: `bomclaw artifact put` run from the agent's
	// shell opens the shared database directly and would otherwise write under
	// the default root while the gateway reads from the configured one.
	if cfg.Coord.ArtifactsDir != "" {
		if err := os.Setenv("BOMCLAW_ARTIFACTS_DIR", cfg.Coord.ArtifactsDir); err != nil {
			log.Printf("gateway: could not export BOMCLAW_ARTIFACTS_DIR: %v", err)
		}
	}
	// And run folders, so `bomclaw task show` from an agent's shell names the
	// directory that agent is actually standing in.
	if cfg.Coord.RunsDir != "" {
		if err := os.Setenv("BOMCLAW_RUNS_DIR", cfg.Coord.RunsDir); err != nil {
			log.Printf("gateway: could not export BOMCLAW_RUNS_DIR: %v", err)
		}
	}

	// And the same for the owner's Telegram chat, so `bomclaw ch bind` needs no
	// chat id typed by hand. A private chat's id equals the user's id, so the
	// first trusted user is the owner's conversation — the same assumption
	// Bot.Notify already makes when it sends a schedule's result.
	if chat := ownerChat(cfg); chat != 0 {
		if err := os.Setenv("BOMCLAW_OWNER_CHAT_ID", fmt.Sprint(chat)); err != nil {
			log.Printf("gateway: could not export BOMCLAW_OWNER_CHAT_ID: %v", err)
		}
	}

	// Skills are plugins now: move any skill folder still in skills/ into
	// plugins/, whole — edits included. Idempotent, so it runs every start and
	// also catches skills an agent or a backend wrote the old way since.
	// Before seeding, so an agent's existing copy of a default is moved
	// rather than shadowed by a fresh one.
	if moved, skipped, err := plugins.MigrateSkills(cfg.Claude.Workspace); err != nil {
		log.Printf("plugins: migrate skills: %v", err)
	} else {
		for _, m := range moved {
			log.Printf("plugins: moved skill %s → %s", m.Name, m.To)
		}
		for _, s := range skipped {
			log.Printf("plugins: left skill in place — %s", s)
		}
	}

	// Which plugins a turn loads: all of the agent's (off), or what the
	// turn's project asks for (on). Set before anything loads a kit.
	plugins.SetProjectScoped(cfg.Plugins.ProjectScoped)
	// The machine library: plugins a project declares by source, fetched
	// once for every agent (~/.bomclaw/plugins/<name>@<ref>). Read only by a
	// scoped load.
	plugins.SetLibraryDir(plugins.DefaultLibraryDir())
	if cfg.Plugins.ProjectScoped {
		log.Printf("plugins: project_scoped — a turn loads core, its project's plugins and the agent's global ones (library %s)", plugins.LibraryDir())
	}

	// The toolkit this agent starts with. Seeded once into its workspace and
	// never overwritten: an agent revises its own copies, and re-seeding on
	// every start would undo that silently, on a schedule nobody chose.
	if n, err := skills.EnsureDefaults(cfg.Claude.Workspace); err != nil {
		log.Printf("plugins: %v", err)
	} else if len(n) > 0 {
		log.Printf("plugins: seeded %s into %s", strings.Join(n, ", "),
			filepath.Join(cfg.Claude.Workspace, skills.PluginsDir))
	}

	// One-shot text backend (session titles, `bomclaw send` fallback). Which
	// one is bot.TitleBackend's decision, so this cannot drift from the bot.
	provider := buildProvider(cfg, models.NewResolver(cfg.Models.Default, cfg.Models.Custom))

	// Recorder for the gateway's own command path (dashboard, `bomclaw send`,
	// a peer agent). The bot keeps its own for the Telegram path; both write
	// to the same shared database.
	var gwTrace *trace.Recorder

	// Model resolver
	resolver := models.NewResolver(cfg.Models.Default, cfg.Models.Custom)

	// Storage — SQLite database
	db, err := storage.Open(filepath.Join(cfg.Session.DataDir, "goterm.db"))
	if err != nil {
		log.Fatalf("storage: %v", err)
	}
	defer db.Close()

	// Session manager (SQLite-backed)
	sessions := session.NewManager(storage.NewSessionStore(db))

	// Channel → conversation bindings. Every Telegram chat the manager knows
	// binds to itself so the bindings table is a complete picture; the web
	// account then joins the Telegram conversation when there is exactly one.
	conversations := storage.NewConversationStore(db)
	seen := map[int64]bool{}
	var chatIDs []int64
	for _, s := range sessions.List() {
		if !seen[s.ChatID] {
			seen[s.ChatID] = true
			chatIDs = append(chatIDs, s.ChatID)
		}
	}
	conversations.EnsureTelegramBindings(chatIDs)

	// Shared coordination database — traces, tasks and inter-agent messages,
	// written by every agent on this machine into one file. A failure here is
	// not fatal: the agent still answers, it just becomes invisible to the
	// admin page and cannot hand work to its peer.
	var coordDB *coord.DB
	if cfg.Coord.IsEnabled() {
		coordDB, err = openCoordDB(cfg)
		if err != nil {
			log.Printf("coord: disabled — %v", err)
			coordDB = nil
		} else {
			defer coordDB.Close()
			log.Printf("coord: shared database at %s (agent=%s)", coordDB.Path(), cfg.Agent.ID)
			deploy.Lookup = secrets.New(secrets.PathBeside(coordDB.Path())).Lookup
			// Plugin trust is per project from here on, for every agent
			// (coord v39); the old per-agent lists move over once.
			gateway.InstallPluginTrust(coordDB)
			installMCPToolCounts()
			if cfg.Plugins.ProjectScoped {
				// What projects declare by source and the library lacks is
				// fetched in the background, now and when a turn meets it.
				gateway.StartPluginLibrary(coordDB, plugins.LibraryDir())
			}
			// A run that died with the last gateway left a line in the room
			// saying it was still working. Nothing else ever corrects it, and
			// startup is the one moment clearing it is unambiguously safe.
			if n, err := coordDB.SweepProgressLines(cfg.Agent.ID, coord.ProgressPrefix); err != nil {
				log.Printf("coord: sweep progress lines: %v", err)
			} else if n > 0 {
				log.Printf("coord: cleared %d progress line(s) left by a previous run", n)
			}
			// Same moment, same reasoning, for the work itself: a task this
			// agent was running when it stopped is held by a ten-minute lease
			// that nothing will touch until it lapses — and the reclaim then
			// charges it an attempt it never got to use. Put it straight back
			// in the queue with the attempt returned; a room turn is kept for
			// the mention watcher, which resumes it in its thread.
			if freed, err := coordDB.ReleaseInterruptedRuns(cfg.Agent.ID); err != nil {
				log.Printf("coord: release interrupted runs: %v", err)
			} else if len(freed) > 0 {
				log.Printf("coord: released %d task(s) interrupted by the last restart: %s",
					len(freed), strings.Join(freed, ", "))
			}
			// Same for the trace: a run this agent had open when it stopped
			// will never be closed by anyone. Before any turn of this
			// process starts, so nothing live is caught.
			if n, err := coordDB.MarkLostRuns(cfg.Agent.ID, time.Now()); err != nil {
				log.Printf("coord: close runs left open by the last restart: %v", err)
			} else if n > 0 {
				log.Printf("coord: closed %d trace run(s) left open by the last restart", n)
			}
			startCoordUpkeep(ctx, coordDB, cfg, *bind, *port, resolver.Default())
			gwTrace = trace.New(coordDB, cfg.Agent.ID)
			defer gwTrace.Close()
		}
	}

	// Dashboard auth (username/password). When enabled, /ws and /api/* need
	// a login session — required before exposing the gateway via a tunnel.
	authMgr := newAuthManager(cfg, db, coordDB)
	if cfg.Gateway.Auth.Enabled {
		log.Printf("gateway: dashboard auth enabled (public_host=%s)", cfg.Gateway.Auth.PublicHost)
	} else {
		log.Printf("gateway: dashboard auth DISABLED — do not expose this port publicly")
	}

	// Gateway RPC server
	addr := fmt.Sprintf("%s:%d", *bind, *port)
	startTime := time.Now()

	// Browser Bridge — the /ext endpoint the Chrome extension connects to so
	// the agent can drive the user's own browser. Built before the bot so the
	// agent's system prompt can learn the `bomclaw browser` command surface,
	// and so every CLI subprocess inherits the pairing token and gateway
	// address. Appending the guide here reaches both channels: the bot copies
	// cfg.Claude.SystemPrompt at construction, just below.
	var browserHub *browserbridge.Hub
	var browserAPI *gateway.BrowserAPI
	if cfg.Browser.Extension.IsEnabled() {
		tok, err := browserbridge.LoadOrCreateToken(cfg.Browser.Extension.Token, cfg.Session.DataDir)
		if err != nil {
			log.Printf("browser bridge: disabled — %v", err)
		} else {
			browserHub = browserbridge.New(browserbridge.Options{
				Token:        tok.Value,
				AgentID:      cfg.Agent.ID,
				AgentName:    cfg.Agent.Name,
				CallTimeout:  time.Duration(cfg.Browser.Extension.CallTimeoutSeconds) * time.Second,
				AllowEval:    cfg.Browser.Extension.EvalAllowed(),
				BlockedHosts: cfg.Browser.Extension.BlockedHosts,
				RequireToken: cfg.Browser.Extension.RequireToken,
				Master:       cfg.Browser.Extension.Master,
			})
			extURL := fmt.Sprintf("ws://%s:%d/ext", *bind, *port)
			browserAPI = &gateway.BrowserAPI{Hub: browserHub, Token: tok.Value, ExtURL: extURL}
			// The agent's shell reaches the bridge through `bomclaw browser`,
			// which posts to this gateway. Export the address so a second agent
			// on another port talks to its own gateway, not agent 1's.
			if err := os.Setenv("BOMCLAW_GATEWAY_ADDR", fmt.Sprintf("http://%s:%d", *bind, *port)); err != nil {
				log.Printf("browser bridge: could not export BOMCLAW_GATEWAY_ADDR: %v", err)
			}
			// Teach the agent the command surface and the rules for acting in
			// a browser logged in as the user.
			cfg.Claude.SystemPrompt += browserbridge.AgentGuide()
			if tok.Created {
				log.Printf("browser bridge: generated a pairing token at %s (see `bomclaw browser token`)", tok.Path)
			}
			if m := cfg.Browser.Extension.Master; m != "" {
				log.Printf("browser bridge: using the browser held by %s (eval=%v)", m, cfg.Browser.Extension.EvalAllowed())
			} else {
				log.Printf("browser bridge: extension endpoint at %s (eval=%v, token required=%v)",
					extURL, cfg.Browser.Extension.EvalAllowed(), cfg.Browser.Extension.RequireToken)
			}
		}
	}

	// Credential pool: which accounts this agent rotates sessions across.
	// Built before the bot so both it and the gateway report the same pool.
	credPool, err := bot.PoolFromConfig(cfg)
	if err != nil {
		log.Fatalf("accounts: %v", err)
	}
	if !credPool.Empty() {
		log.Printf("gateway: credential pool for %s: %s", cfg.Provider, strings.Join(credPool.Names(), ", "))
	}

	// Create the Telegram bot first so the gateway status RPC can report its
	// live run state (menu bar tray polls /api/status).
	var tgBot *bot.Bot
	if cfg.Telegram.Token != "" {
		// Share db + session manager with the gateway so session renames and
		// turn counters show up in the dashboard without a reload.
		tgBot, err = bot.NewWithPool(cfg, db, coordDB, sessions, credPool)
		if err != nil {
			log.Printf("gateway: telegram bot init failed: %v", err)
			tgBot = nil
		}
	}

	// Task runner — claims work a peer queued and executes it with the same
	// backend that answers chat. Off unless the config asks for it: a claimed
	// task runs with full machine access and nobody is watching.
	// Model vendors' API keys from the dashboard (Tài khoản) reach opencode
	// turns as their usual variables (credentials/vendors.go).
	if coordDB != nil {
		vendorStore := credentials.OpenTokenStore(coordDB.Path())
		agentID := cfg.Agent.ID
		opencode.VendorKeys = func(base []string) []string { return credentials.VendorEnv(vendorStore, agentID, base) }
	}

	// Routing and credit for every turn this gateway starts (billing).
	planner := newPlanner(cfg, coordDB, resolver)

	// Customer workspaces' turns run sandboxed (docs/sandbox.md). Fails
	// closed: a sandbox that was asked for and cannot start stops the
	// gateway rather than run customers' turns unisolated.
	// The connector gateway: keys in the vault, put on the request on the
	// way out (docs/connectors.md). Built whenever there is a shared database;
	// customer turns reach it only through their sandbox's proxy.
	var connectGW *connectgw.Gateway
	if coordDB != nil {
		if connectGW, err = newConnectGateway(cfg, coordDB); err != nil {
			log.Printf("connectgw: %v — connections unavailable", err)
		}
	}
	// Customer workspaces with dashboard auth off: every request is the
	// operator's (gateway.Authorize lets a nil identity through, which is
	// right on a single-user machine), so any customer who reaches the port
	// reaches every workspace (docs/design/byo-agents.md, L4).
	//
	// Loopback alone is tolerated: that is agents 2 and 3 today, reached only
	// through agent 1's authenticated relay, and a sandboxed turn cannot
	// reach any loopback port but its proxy's. Anything wider is refused.
	if cfg.Sandbox.Enabled && !cfg.Gateway.Auth.Enabled {
		if ip := net.ParseIP(*bind); *bind != "localhost" && (ip == nil || !ip.IsLoopback()) {
			log.Fatalf("sandbox.enabled serves customer workspaces, gateway.auth.enabled is false and the gateway listens on %s: turn auth on, or bind to 127.0.0.1", *bind)
		}
		log.Printf("gateway: WARNING auth is off with customer workspaces; safe only while this port stays on loopback (%s)", *bind)
	}
	if cfg.Sandbox.Enabled {
		if coordDB == nil {
			log.Fatalf("sandbox: enabled but there is no shared database to tell customer workspaces apart")
		}
		if connectGW == nil {
			log.Fatalf("sandbox: the connector gateway could not start")
		}
		root := cfg.Sandbox.Root
		// Every customer workspace's folders live under the sandbox root
		// (coord/layout.go); exported so the CLI an agent runs and the remote
		// CLI a sandboxed turn reaches resolve the same tree.
		coord.SetWorkspacesRoot(root)
		if err := os.Setenv(coord.WorkspacesRootEnv, root); err != nil {
			log.Printf("gateway: could not export %s: %v", coord.WorkspacesRootEnv, err)
		}
		// And in the database, for a process no gateway started (the
		// operator's own terminal). Only ever set, never cleared: three
		// gateways share the row, and one with the sandbox off must not take
		// the others' tree away.
		if err := coordDB.RecordWorkspacesRoot(root); err != nil {
			log.Printf("gateway: record workspaces root: %v", err)
		}
		var bopStore *bop.Store
		if st, err := bop.Open(bop.DefaultPath(coordDB.Path())); err == nil {
			st.SetLinkChecker(gateway.BOPLinkChecker(coordDB))
			bopStore = st
			defer st.Close()
		}
		sb, err := sandbox.New(sandbox.Config{
			Enabled: true, Root: cfg.Sandbox.Root, Allow: cfg.Sandbox.AllowDomains,
			MemoryMB: cfg.Sandbox.MemoryMB, CPUPercent: cfg.Sandbox.CPUPercent, UIDBase: cfg.Sandbox.UIDBase,
			AgentID: cfg.Agent.ID,
			Routes:  sandboxRoutes(coordDB, gateway.NewEnvManager(coordDB, nil), connectGW, bopStore, publicOrigin(coordDB)),
			// Each workspace's internet policy, read as a turn starts, and
			// what it refused, for its admins (Workspace → Bảo mật Internet).
			Network: workspaceNetwork(coordDB), OnBlocked: recordEgressBlock(coordDB),
		}, coord.Trusted)
		if err != nil {
			log.Fatalf("sandbox: %v", err)
		}
		defer sb.Close()
		claude.UseSandbox(sb)
		chat.HostTokenFunc = func(hs session.SandboxScope) ([]string, func()) {
			return sb.HostToken(egress.Scope{Workspace: hs.Workspace, Channel: hs.Channel, Requester: hs.Requester,
				Task: hs.Task, Agent: os.Getenv("BOMCLAW_AGENT_ID")})
		}
		log.Printf("sandbox: customer workspaces' turns run isolated under %s", cfg.Sandbox.Root)
	}

	var runner *taskrunner.Runner
	if coordDB != nil && cfg.Tasks.AutoClaim {
		runner = taskrunner.New(coordDB, bot.NewChatClientWithPool(cfg, nil, credPool), gwTrace, taskrunner.Config{
			AgentID:    cfg.Agent.ID,
			Model:      resolver.Default(),
			ModelKnown: func(m string) bool { return resolver.Lookup(m) != nil },
			Billing:    planner,
			Interval:   time.Duration(cfg.Tasks.PollIntervalSeconds) * time.Second,
			Timeout:    time.Duration(cfg.Tasks.TimeoutMinutes) * time.Minute,
			// P3: how many tasks this agent runs side by side. Chat keeps its
			// own lane; this only stops a long task from blocking a short one.
			Concurrency: cfg.Tasks.Concurrency,
			// The machine's turn limit, the same one chat turns take.
			Gate:        taskGate(cfg, coordDB),
			VerifyGoals: cfg.Tasks.VerifyGoals,
			RemindAfter: time.Duration(max(cfg.Tasks.RemindAfterHours, 0)) * time.Hour,
			// A goal's own checks are run by the system; they must not be a
			// way to run what the approval gate holds back.
			Gated: func(command string) (string, bool) {
				r, gated := approvals.Matching(cfg.Security.Approvals.Rules, command)
				return r.Name, gated
			},
			// The same MEMORY.md the chat lane uses. Until this, a task run
			// neither read what the agent knew nor wrote anything down — and
			// tasks are where most of the real work happens.
			Memory: tgBot.Memory(),
		})
		// A parent whose children all finished goes back in the queue pinned
		// to whoever held it, and a ticket whose dependencies all completed
		// becomes claimable; ring that agent so it starts at once.
		runner.SetWakeListener(func(w coord.WokenParent) {
			gateway.NotifyAgents(coordDB, w.AssignedTo, cfg.Agent.ID, "about "+w.TaskID)
		})
		// A goal that stops for a person has to say so. Nothing did: the
		// reporter only delivers terminal states, and `blocked` is not one, so
		// work that stopped overnight waited until somebody opened a board.
		// The whole point of running unattended is that the one moment it
		// needs you, it reaches you.
		runner.SetStuckListener(func(t coord.Task) {
			// A bench case that asks is the measurement, not a summons: the
			// bench reads the question and cancels it. Paging the owner for
			// it would spend the attention being measured.
			if t.CreatedBy == bench.Creator {
				return
			}
			if tgBot != nil {
				// Remembered by its message id, so replying to it on the
				// phone answers the task (bot/taskreply.go).
				_ = tgBot.NotifyTask(t.ID, stuckMessage(&t)+"\n\n↩️ Hoặc *reply* tin này bằng câu trả lời — task sẽ chạy tiếp.")
			}
			// And in the room it came from, for whoever reads there instead.
			if root, _, err := coordDB.TaskThread(t.ID); err == nil && root != "" {
				if ch, err := coordDB.MessageChannel(root); err == nil && ch != "" {
					_, _, _ = coordDB.PostMessage(coord.NewChannelMessage{
						ChannelID: ch, ThreadRoot: root, AuthorID: cfg.Agent.ID,
						Body: stuckMessage(&t),
					})
				}
			}
		})
		// And asks once more when the answer does not come. A bench case is
		// never a real question, as above.
		runner.SetReminderListener(func(t coord.Task) {
			if t.CreatedBy == bench.Creator || tgBot == nil {
				return
			}
			waited := time.Since(t.UpdatedAt).Round(time.Hour)
			_ = tgBot.NotifyTask(t.ID, fmt.Sprintf("⏰ Vẫn đang chờ bạn (%s rồi)\n\n%s\n\n↩️ *Reply* tin này bằng câu trả lời — task sẽ chạy tiếp.",
				waited, stuckMessage(&t)))
		})
		runner.Start(ctx)
	} else if coordDB != nil {
		log.Printf("taskrunner: disabled (tasks.auto_claim=false) — queued work waits for `bomclaw task claim`")
	}

	// Reporter — tells the owner what came of tasks this agent handed to a
	// peer. Not gated on auto_claim or schedules.enabled, and that is the whole
	// point: a gateway delegates because it does *not* run the work itself, so
	// it is exactly the gateway whose runner and scheduler are switched off.
	// Any number of gateways may run it; the compare-and-set on tasks
	// .reported_at means only one delivers.
	var report *reporter.Reporter
	if coordDB != nil {
		report = reporter.New(coordDB, reporter.Config{AgentID: cfg.Agent.ID})
		if tgBot != nil {
			report.SetNotify(tgBot.Notify)
		}
		// An agent that asked to be called back with a result (task new
		// --wake-me) is rung now rather than at its next poll.
		report.SetWake(func(agents []string) {
			for _, who := range agents {
				gateway.NotifyAgents(coordDB, who, "", "about a result it asked to be called back with")
			}
		})
		report.Start(ctx)
	}
	// CI waits: a turn that pushed a pull request ends instead of sitting on
	// its checks; this gateway watches them and opens the session again.
	if coordDB != nil {
		ci := gateway.NewCIWatcher(coordDB, cfg.Agent.ID)
		ci.Gated = func(command string) (string, bool) {
			r, gated := approvals.Matching(cfg.Security.Approvals.Rules, command)
			return r.Name, gated
		}
		ci.Start(ctx)
	}
	// The Infra page's bad alerts reach the owner's Telegram once each (the
	// dashboard process evaluates them; whichever bot claims a notice sends it).
	if coordDB != nil && tgBot != nil {
		go gateway.AlertNotifier(ctx, coordDB, publicOrigin(coordDB), tgBot.Notify)
	}

	// Scheduler — fires timed work from the shared database. Off by default:
	// it creates tasks and runs commands with nobody typing. Any number of
	// gateways may run it; firing is a compare-and-set on the shared row.
	var sched *scheduler.Scheduler
	if coordDB != nil && cfg.Schedules.Enabled {
		sched = scheduler.New(coordDB, scheduler.Config{
			AgentID:        cfg.Agent.ID,
			Tick:           time.Duration(cfg.Schedules.TickSeconds) * time.Second,
			CommandTimeout: time.Duration(cfg.Schedules.CommandTimeoutSeconds) * time.Second,
		})
		// Results and alerts go to the owner's Telegram; the local runner is
		// rung directly and peers over HTTP, exactly as for a hand-queued task.
		// A shell command fired at 03:00 that goes wrong left nothing but
		// schedule_runs.output, cut at 8KB. Only the command path uses this;
		// an `agent` schedule produces a task, and that task's run already
		// opens a trace of its own.
		sched.SetRecorder(gwTrace)
		// The scheduler has nowhere to put a delivery failure: its result is
		// already recorded and there is no claim to give back.
		sched.SetNotify(func(text string) { _ = tgBot.Notify(text) })
		sched.SetWake(func(t *coord.Task) {
			if runner != nil {
				runner.Poke()
			}
			gateway.NotifyTaskCreated(coordDB, t)
		})
		// Started below, once deps.Runs exists: the heartbeat asks it whether
		// the agent is mid-run before it spends a model call.
	} else if coordDB != nil {
		log.Printf("scheduler: disabled (schedules.enabled=false) — `bomclaw schedule add` rows wait for a gateway that runs it")
	}

	// Heartbeat — a system schedule this gateway owns. Kept in line with config
	// on every start, whether or not the loop runs here, so turning it off in
	// config actually turns the row off.
	if coordDB != nil {
		if err := scheduler.EnsureHeartbeat(coordDB, cfg.Agent.ID, scheduler.HeartbeatConfig{
			Enabled: cfg.Heartbeat.Enabled, Every: cfg.Heartbeat.Every,
			ActiveHours: cfg.Heartbeat.ActiveHours, TZ: cfg.Heartbeat.TZ,
		}); err != nil {
			log.Printf("heartbeat: not configured — %v", err)
		} else if cfg.Heartbeat.Enabled {
			if !cfg.Schedules.Enabled {
				log.Printf("heartbeat: WARNING heartbeat.enabled=true but schedules.enabled=false — nothing on this gateway will fire it")
			}
			if !cfg.Tasks.AutoClaim {
				log.Printf("heartbeat: WARNING heartbeat.enabled=true but tasks.auto_claim=false — its task would never be claimed here")
			}
		}
	}

	deps := gateway.Deps{
		EgressAllow:   cfg.Sandbox.AllowDomains,
		InviteMail:    inviteMailer(authMgr),
		ApprovalTTL:   time.Duration(cfg.Security.Approvals.TTLMinutes) * time.Minute,
		Sessions:      sessions,
		Resolver:      resolver,
		Billing:       planner,
		Connect:       connectGW,
		Provider:      provider,
		Browser:       browserHub,
		Accounts:      credPool,
		System:        cfg.Claude.SystemPrompt,
		DataDir:       cfg.Session.DataDir,
		Uptime:        func() time.Duration { return time.Since(startTime) },
		Coord:         coordDB,
		AgentID:       cfg.Agent.ID,
		AgentName:     cfg.Agent.Name,
		OwnerChatID:   ownerChat(cfg),
		Workspace:     cfg.Claude.Workspace,
		ProviderName:  cfg.Provider,
		Trace:         gwTrace,
		PokeTasks:     runner.Poke,
		PokeSchedules: sched.Poke,
		SchedulesRun:  cfg.Schedules.Enabled,
		NotesFile:     cfg.Coord.NotesFile,
		Conversations: conversations,
		ProjectsDir:   cfg.Coord.ProjectsDir,
		ConfigPath:    absPath(*configPath),
		GoalTimeout:   time.Duration(cfg.Claude.GoalTimeout) * time.Minute,
		RoomParallel:  cfg.Turns.RoomParallelMax(),
		StallNotice:   cfg.Turns.StallNotice(),
		Restart:       restartSelf(cfg.Agent.ID),
		ReviveAgent:   reviveAgent,
	}
	if coordDB != nil {
		// The business records a room is about, for the prompts of the
		// mentions this agent answers. Read and link only: the dashboard
		// runs the pipelines and rules.
		if store, err := bop.Open(bop.DefaultPath(coordDB.Path())); err != nil {
			log.Printf("bop: %v — rooms' business records left out of prompts", err)
		} else {
			defer store.Close()
			store.SetLinkChecker(gateway.BOPLinkChecker(coordDB))
			deps.BOP = store
			gateway.WatchBOPMentions(deps)
		}
	}
	if tgBot != nil {
		// Dashboard messages run through the bot's turn engine, so both
		// channels share one execution path: CLI tool loop, memory, trace.
		deps.Turn = tgBot.Handler()
		// One pipeline for every way into this agent: a Telegram line shows
		// up in the owner's Direct room as a room turn — answer in its thread,
		// progress, task, session log — the same as a line typed there or a
		// mention in a project room (gateway/roomturn.go).
		if coordDB != nil {
			tgBot.Handler().SetRoomTurns(bot.RoomTurns(gateway.RoomTurnHook(deps)))
		}
	}

	// Answering a mention is a chat turn, not a task: it needs the turn engine
	// above, so the watcher is built after it. Nil when this gateway has no
	// shared database or no engine — Start and Poke are no-ops then.
	var mentions *gateway.MentionWatcher
	var hosted *gateway.HostedRunner // the workspaces' own agents; nil when not carried here
	if cfg.Coord.AnswersMentions() {
		mentions = gateway.NewMentionWatcher(deps)
	} else {
		log.Printf("mentions: answering off (coord.reply_to_mentions=false)")
	}

	// Carrying bound rooms out to the places they speak into.
	//
	// Every gateway process carries the rooms bound to it, and which rooms
	// those are is a decision made at bind time rather than a race between
	// gateways: a gateway row names the agent that carries it.
	//
	// Telegram is registered only when this process actually polls. Each agent
	// here has its own bot, so several could carry rooms at once — but a room
	// whose bot nobody listens to is a one-way street: the owner would read the
	// answers and have nowhere to reply. A webhook has no such half. It is
	// one-way by nature, needs no bot and no poller, so every process can carry
	// one — which is why the watcher is now built outside this branch.
	var transports []gateway.ChannelTransport
	if tgBot != nil && cfg.Telegram.Polling() {
		transports = append(transports, gateway.NewTelegramTransport(tgBot.Handler()))
		tgBot.Handler().SetTaskAnswerListener(func(t *coord.Task) {
			gateway.NotifyAgents(coordDB, t.AssignedTo, "", "about an answer to "+t.ID)
		})
		tgBot.Handler().SetChannelReplyListener(func(channelID string, wake []string) {
			for _, who := range wake {
				gateway.NotifyAgents(coordDB, who, "", "about a mention in "+channelID)
			}
			mentions.Poke()
		})
	}
	transports = append(transports, gateway.NewWebhookTransport())
	forwards := gateway.NewForwardWatcher(deps, transports...)
	// Everything running right now, from both sources: chat turns and claimed
	// tasks. The tray's awake-while-running mode, `bomclaw status` and the
	// dashboard all read this list — a task run missing from it meant the Mac
	// could sleep in the middle of one.
	deps.Goals = func() []gateway.GoalInfo {
		if tgBot == nil {
			return nil
		}
		var out []gateway.GoalInfo
		for _, g := range tgBot.Handler().Goals(24 * time.Hour) {
			out = append(out, gateway.GoalInfo{
				SessionID: g.SessionID, Channel: g.Channel, Condition: g.Condition,
				State: g.State, Verdicts: g.Verdicts, MaxTurns: g.MaxTurns,
				LastReason: g.LastReason, JudgeIn: g.JudgeIn, JudgeOut: g.JudgeOut, TaskID: g.TaskID,
				SetAt: g.SetAt.Format(time.RFC3339), UpdatedAt: g.UpdatedAt.Format(time.RFC3339),
			})
		}
		return out
	}
	deps.Runs = func() []gateway.RunInfo {
		var out []gateway.RunInfo
		if tgBot != nil {
			for _, s := range tgBot.Sessions().List() {
				info := s.RunInfo()
				if !info.Running {
					continue
				}
				out = append(out, gateway.RunInfo{
					ChatID:    s.ChatID,
					SessionID: s.ID,
					Label:     s.GetLabel(),
					Task:      info.CurrentTask,
					LastTool:  info.LastTool,
					ToolCount: info.ToolCount,
					StartedAt: info.StartedAt.Format(time.RFC3339),
					Kind:      "chat",
				})
			}
		}
		for _, s := range runner.Live() {
			info := s.RunInfo()
			out = append(out, gateway.RunInfo{
				ChatID:    s.ChatID,
				SessionID: s.ID,
				Task:      info.CurrentTask,
				LastTool:  info.LastTool,
				ToolCount: info.ToolCount,
				StartedAt: info.StartedAt.Format(time.RFC3339),
				Kind:      "task",
				TaskID:    strings.TrimPrefix(s.ID, "task_"),
			})
		}
		for _, s := range mentions.Live() {
			info := s.RunInfo()
			out = append(out, gateway.RunInfo{
				ChatID:    s.ChatID,
				SessionID: s.ID,
				Task:      info.CurrentTask,
				LastTool:  info.LastTool,
				ToolCount: info.ToolCount,
				StartedAt: info.StartedAt.Format(time.RFC3339),
				Kind:      "channel",
			})
		}
		return out
	}
	mentions.Start(ctx)
	if cfg.Provider == "claude" {
		gateway.NewIdleCompactor(deps, time.Duration(cfg.Claude.IdleCompactMinutes)*time.Minute, cfg.Claude.IdleCompactTokens).Start(ctx)
	}
	// The workspaces' own agents (coord/hostedagents.go). Their turns are
	// customer turns, which run sandboxed or not at all, and every ready core
	// is Claude Code — so only a Claude gateway with the sandbox on carries
	// them; whichever holds the lease does.
	if cfg.Sandbox.Enabled && cfg.Provider == "claude" && cfg.Coord.AnswersMentions() {
		hosted = gateway.NewHostedRunner(deps, func(p session.Persona, model string) gateway.TaskLane {
			lane := taskrunner.New(coordDB, bot.NewChatClientWithPool(cfg, nil, credPool), gwTrace, taskrunner.Config{
				AgentID: p.AgentID, Model: model, Billing: planner, Persona: &p,
				Interval: time.Duration(max(cfg.Tasks.PollIntervalSeconds, 5)) * time.Second,
				Timeout:  time.Duration(cfg.Tasks.TimeoutMinutes) * time.Minute,
				Gate:     taskGate(cfg, coordDB),
			})
			if lane == nil {
				return nil
			}
			return lane
		})
		hosted.Start(ctx)
	}
	if planner != nil {
		go billing.SettleLoop(ctx, coordDB, time.Minute)
	}
	forwards.Start(ctx)
	if sched != nil {
		sched.SetBusy(func() bool { return len(deps.Runs()) > 0 })
		sched.Start(ctx)
	}

	srv := gateway.NewServer(addr, gateway.NewMethodHandler(deps), gateway.NewStreamSendHandler(deps), resolveDashboardDir(), authMgr)
	srv.SetAuthzDeps(deps)

	if browserAPI != nil {
		// /ext is the extension's socket: it authenticates with the pairing
		// token in its hello frame, so it needs no login session (the tunnel
		// never forwards it — the extension connects to loopback). The CLI
		// routes sit behind the same rule as /api/status: a login session, or
		// a direct loopback caller (the agent's own shell).
		srv.Handle("/ext", browserHub.ServeHTTP)
		srv.Handle("/api/browser/call", authMgr.RequireAuthExceptLocal(browserAPI.HandleCall))
		srv.Handle("/api/browser/status", authMgr.RequireAuthExceptLocal(browserAPI.HandleStatus))
		srv.Handle("/api/browser/token", authMgr.RequireAuthExceptLocal(browserAPI.HandleToken))
	}

	if tgBot != nil && coordDB != nil {
		// Which bot this agent answers on, known only once it has logged in —
		// config holds a token, and a person clicks a name.
		if err := coordDB.SetAgentTelegramBot(cfg.Agent.ID, tgBot.Username()); err != nil {
			log.Printf("coord: telegram bot name: %v", err)
		}
	}
	if tgBot != nil {
		// Push conversation changes to open dashboards. A Telegram turn (or a
		// claimed task) writes the session both channels now share, and nothing
		// else would tell a browser showing that session to refresh.
		tgBot.Handler().SetTurnListener(func(ev bot.TurnEvent) {
			data, _ := json.Marshal(map[string]any{
				"session_id": ev.SessionID, "chat_id": ev.ChatID, "phase": ev.Phase, "kind": "chat",
			})
			srv.Broadcast(gateway.StreamEvent{Type: "event", Event: "session.turn", Data: string(data)})
		})
	}
	// Task runs ride the same event so the task board updates the moment a run
	// starts or ends, instead of on its next poll.
	runner.SetEventListener(func(ev taskrunner.Event) {
		data, _ := json.Marshal(map[string]any{
			"session_id": ev.SessionID, "chat_id": -1, "phase": ev.Phase, "kind": "task", "task_id": ev.TaskID,
		})
		srv.Broadcast(gateway.StreamEvent{Type: "event", Event: "session.turn", Data: string(data)})
	})

	if coordDB != nil {
		// The doorbell a peer rings when it queues work for this agent. Plain
		// HTTP behind the same rule as /api/status — a login session, or a
		// direct loopback caller — because the /ws route it used to go through
		// refuses unauthenticated sockets whenever dashboard auth is on, and it
		// is on by default, so every cross-agent poke was a 401. Mounted even
		// when this agent does not claim tasks (runner nil → Poke is a no-op),
		// so a peer never gets a 404 for ringing.
		// One doorbell, two listeners: work waiting in the queue and a line
		// with this agent's name in it arrive the same way, and the ringer
		// should not have to know which it is.
		// Peers read and change each other's backend over this, which is why it
		// sits behind the same rule as the doorbell: a login, or a local
		// caller. Two agents on one machine are local to each other.
		// A project's own files, served so the thing the work produced can be
		// looked at: /project/<channel>/board/ opens the board with its data
		// beside it, which a single file opened from a blob cannot do.
		srv.Handle(gateway.ProjectPrefix, authMgr.RequireAuthExceptLocal(gateway.ProjectHandler(deps)))
		// Pictures dropped or pasted into a message box: saved where every
		// agent may read them, and served back so the room can show them.
		// Each room's wiki, hosted: pages open as pages, sandboxed.
		srv.Handle(gateway.WikiPrefix, gateway.RoomRoute(deps, authMgr, gateway.WikiPrefix, gateway.WikiHandler(deps)))
		srv.Handle(gateway.UploadsPrefix, authMgr.RequireAuth(gateway.UploadsHandler(gateway.UploadsDir(), deps.Coord)))
		srv.Handle("/api/settings", authMgr.RequireAuthExceptLocal(gateway.SettingsHandler(deps)))
		srv.Handle("/api/settings/model", authMgr.RequireAuthExceptLocal(gateway.SettingsHandler(deps)))
		srv.Handle("/api/settings/restart", authMgr.RequireAuthExceptLocal(gateway.RestartHandler(deps)))
		srv.Handle("/api/tasks/poke", authMgr.RequireAuthExceptLocal(gateway.PokeHandler(func() {
			runner.Poke()
			mentions.Poke()
			hosted.Poke()
			forwards.Poke()
			// The approval gate rings this bell too, from inside the agent's
			// CLI, when it files a request somebody has to be told about.
			tgBot.PokeApprovals()
		})))
	}

	// Start Telegram bot polling in background.
	//
	// Only one gateway on this machine may poll: Telegram serves getUpdates to
	// a single consumer per token and answers the others with 409 Conflict,
	// which is the failure this repo's CLAUDE.md documents. A secondary agent
	// sets telegram.poll=false — it keeps the bot object, and with it the
	// shared turn engine, but never touches the long poll.
	if tgBot != nil {
		// Shutdown regardless of polling. Agents 2 and 3 set telegram.poll=false
		// and still run turns through this object, so they still have CLI
		// children to kill — and they were the ones leaving orphans, because
		// this defer used to sit inside the polling branch.
		defer tgBot.Shutdown()
		// Approval requests this agent's turns file are announced by its own
		// bot. Costs nothing when no rule is configured: nothing is ever filed.
		tgBot.WatchApprovals(ctx)
	}
	if tgBot != nil && cfg.Telegram.Polling() {
		go func() {
			log.Println("gateway: starting Telegram bot")
			tgBot.Run()
		}()
	} else if tgBot != nil {
		log.Println("gateway: telegram polling off (telegram.poll=false) — turn engine still shared")
	}

	// Kill any stale process holding our port (prevents "address already in use"
	// when launchd/systemd auto-restarts after a crash).
	if err := daemon.KillStaleListeners(*port); err != nil {
		log.Printf("warning: stale PID cleanup: %v", err)
	}

	// Not Fatalf: os.Exit skips every defer above, including the one that kills
	// the CLI children — and a gateway that failed to start is exactly when an
	// orphan is most likely to be left behind.
	log.Printf("bomclaw gateway starting on %s", addr)
	if err := srv.Start(ctx); err != nil {
		log.Printf("gateway: %v", err)
	}

	// A gateway with no Telegram bot at all has no Shutdown to run, and it
	// spawns the same CLI children as any other.
	if n := execution.KillSpawned(); n > 0 {
		log.Printf("bomclaw: killed %d CLI process group(s) still running", n)
	}
	sessions.SaveNow()
	log.Println("bomclaw: shutdown complete")
}

// openCoordDB opens the shared database with this config's settings applied.
// The gateway and the dashboard process both open it, and must agree on where
// artifacts and run folders live or one would read what the other never wrote.
func openCoordDB(cfg *config.Config) (*coord.DB, error) {
	cdb, err := coord.Open(cfg.Coord.Path)
	if err != nil {
		return nil, err
	}
	if cfg.Coord.ArtifactsDir != "" {
		cdb.SetArtifactsDir(cfg.Coord.ArtifactsDir)
	}
	if cfg.Coord.RunsDir != "" {
		cdb.SetRunsDir(cfg.Coord.RunsDir)
	}
	if cfg.Tasks.MaxPerContext > 0 {
		cdb.SetMaxTasksPerContext(cfg.Tasks.MaxPerContext)
	}
	if cfg.Tasks.RunsPerGoal != 0 {
		cdb.SetRunsPerGoal(cfg.Tasks.RunsPerGoal)
	}
	if cfg.Tasks.GoalExtensions != 0 {
		cdb.SetGoalExtensions(cfg.Tasks.GoalExtensions)
	}
	return cdb, nil
}

// --- send command ---

func runSend(args []string) {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	addr := fs.String("addr", "ws://127.0.0.1:18789/ws", "Gateway WebSocket address")
	modelID := fs.String("model", "", "Model override")
	fs.Parse(args)

	message := strings.Join(fs.Args(), " ")
	if message == "" {
		fmt.Fprintln(os.Stderr, "Usage: bomclaw send [--model <model>] <message>")
		os.Exit(1)
	}

	ws, _, err := websocket.DefaultDialer.Dial(*addr, nil)
	if err != nil {
		log.Fatalf("connect: %v (is the gateway running?)", err)
	}
	defer ws.Close()

	params := gateway.SendParams{Message: message, ModelID: *modelID}
	paramsJSON, _ := json.Marshal(params)

	req := gateway.Request{ID: "1", Method: "send", Params: paramsJSON}
	if err := ws.WriteJSON(req); err != nil {
		log.Fatalf("send: %v", err)
	}

	var resp gateway.Response
	if err := ws.ReadJSON(&resp); err != nil {
		log.Fatalf("receive: %v", err)
	}

	if resp.Error != nil {
		fmt.Fprintf(os.Stderr, "Error: %s\n", resp.Error.Message)
		os.Exit(1)
	}

	var result map[string]any
	json.Unmarshal(resp.Result, &result)
	if text, ok := result["text"].(string); ok {
		fmt.Println(text)
	}
}

// --- status command ---

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	addr := fs.String("addr", "ws://127.0.0.1:18789/ws", "Gateway WebSocket address")
	fs.Parse(args)

	ws, _, err := websocket.DefaultDialer.Dial(*addr, nil)
	if err != nil {
		fmt.Println("Gateway: offline")
		os.Exit(1)
	}
	defer ws.Close()

	req := gateway.Request{ID: "1", Method: "status"}
	ws.WriteJSON(req)

	var resp gateway.Response
	ws.ReadJSON(&resp)

	if resp.Error != nil {
		fmt.Fprintf(os.Stderr, "Error: %s\n", resp.Error.Message)
		os.Exit(1)
	}

	var status gateway.StatusResult
	json.Unmarshal(resp.Result, &status)
	fmt.Printf("Gateway: running\nUptime: %s\nDefault model: %s\nSessions: %d\nChannels: %s\n",
		status.Uptime, status.DefaultModel, status.ActiveSessions,
		strings.Join(status.Channels, ", "))
}

// --- models command ---

func runModels(_ []string) {
	resolver := models.NewResolver("claude-sonnet-4-6", nil)
	for _, m := range resolver.List() {
		fmt.Println(models.FormatModelInfo(&m, m.ID == resolver.Default()))
	}
}

// heartbeatInterval must be well under coord.StaleAfter so a healthy agent is
// never briefly shown as offline.
const heartbeatInterval = 30 * time.Second

// startCoordUpkeep registers this agent in the shared database and keeps it
// current: a heartbeat so peers and the admin page can tell it is alive, and a
// daily purge so trace rows do not grow without bound.
func startCoordUpkeep(ctx context.Context, cdb *coord.DB, cfg *config.Config, bind string, port int, model string) {
	wsAddr := cfg.Agent.WSAddr
	if wsAddr == "" {
		wsAddr = fmt.Sprintf("ws://%s:%d/ws", bind, port)
	}
	// Two gateways sharing an agent id would overwrite each other's row and
	// mis-address every task and message. It cannot be prevented from here —
	// the id is config — but a live peer already holding it is worth shouting
	// about, because the symptom (work vanishing) is otherwise baffling.
	if existing, err := cdb.ListAgents(); err == nil {
		for _, a := range existing {
			if a.ID == cfg.Agent.ID && a.Online && a.WSAddr != "" && a.WSAddr != wsAddr {
				log.Printf("coord: WARNING agent id %q is already held by a live gateway at %s — "+
					"set a distinct agent.id in this config or the two will overwrite each other",
					cfg.Agent.ID, a.WSAddr)
			}
		}
	}

	if err := cdb.RegisterAgent(coord.Agent{
		ID:          cfg.Agent.ID,
		DisplayName: cfg.Agent.Name,
		Provider:    cfg.Provider,
		Model:       model,
		WSAddr:      wsAddr,
		Workspace:   cfg.Claude.Workspace,
	}); err != nil {
		log.Printf("coord: register agent: %v", err)
	}
	// The private room between the owner and this agent. Every DM until now was
	// agent↔agent, so the dashboard's Direct list was empty — there was nowhere
	// for "message this one alone" to happen.
	if _, err := cdb.EnsureOwnerDM(cfg.Agent.ID); err != nil {
		log.Printf("coord: owner DM: %v", err)
	}

	go func() {
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := cdb.Heartbeat(cfg.Agent.ID); err != nil {
					log.Printf("coord: heartbeat: %v", err)
				}
			}
		}
	}()

	// Retention. Trace spans and schedule runs age out on their own clocks;
	// tasks and task_runs are the work ledger and are kept. Every gateway runs
	// this — a DELETE below a cutoff is idempotent, so two of them are harmless.
	traceDays, scheduleDays := cfg.Coord.TraceRetentionDays, cfg.Schedules.RunRetentionDays
	artifactDays := cfg.Coord.ArtifactRetentionDays
	if traceDays > 0 || scheduleDays > 0 || artifactDays > 0 {
		go func() {
			purge := func() {
				if traceDays > 0 {
					n, err := cdb.PurgeRunsBefore(time.Now().AddDate(0, 0, -traceDays))
					if err != nil {
						log.Printf("coord: purge traces: %v", err)
					} else if n > 0 {
						log.Printf("coord: purged %d trace rows older than %d days", n, traceDays)
					}
				}
				if scheduleDays > 0 {
					n, err := cdb.PurgeScheduleRunsBefore(time.Now().AddDate(0, 0, -scheduleDays))
					if err != nil {
						log.Printf("coord: purge schedule runs: %v", err)
					} else if n > 0 {
						log.Printf("coord: purged %d schedule runs older than %d days", n, scheduleDays)
					}
				}
				if artifactDays > 0 {
					rows, files, err := cdb.PurgeArtifacts(time.Now().AddDate(0, 0, -artifactDays))
					if err != nil {
						log.Printf("coord: purge artifacts: %v", err)
					} else if rows > 0 {
						log.Printf("coord: purged %d artifacts (%d files) from task trees finished over %d days ago", rows, files, artifactDays)
					}
					// Shared run folders go out on the same clock. They are
					// scratch belonging to a finished tree, so a second
					// retention knob would be two names for one decision.
					n, err := cdb.PurgeRunspaces(time.Now().AddDate(0, 0, -artifactDays))
					if err != nil {
						log.Printf("coord: purge run folders: %v", err)
					} else if n > 0 {
						log.Printf("coord: removed %d run folders from task trees finished over %d days ago", n, artifactDays)
					}
				}
			}
			purge()
			ticker := time.NewTicker(6 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					purge()
				}
			}
		}()
	}
}

// newPlanner builds the router and credit planner, or nil when this agent
// does not run the Claude CLI (the router's tiers are Claude models) or has
// no shared database to keep credit in.
func newPlanner(cfg *config.Config, coordDB *coord.DB, resolver *models.Resolver) *billing.Planner {
	if coordDB == nil {
		return nil
	}
	if m := resolver.Lookup(resolver.Default()); m == nil || m.API != models.APIClaudeCLI {
		log.Printf("router: off — the default model is not a Claude CLI model")
		return nil
	}
	rc := router.Config{
		Mode:         router.Mode(cfg.Router.Mode),
		InternalMode: router.Mode(cfg.Router.InternalMode),
		Models:       map[router.Tier]string{router.T0: cfg.Router.T0, router.T1: cfg.Router.T1, router.T2: cfg.Router.T2},
		Classifier:   cfg.Router.Classifier,
	}
	var classifier agent.ModelProvider
	if rc.Classifier {
		classifier = buildProvider(cfg, resolver)
	}
	r := router.New(rc, classifier)
	eff := r.Config()
	log.Printf("router: customers %s, internal %s; T0 %s, T1 %s, T2 %s", eff.Mode, eff.InternalMode,
		eff.Models[router.T0], eff.Models[router.T1], eff.Models[router.T2])
	return &billing.Planner{DB: coordDB, Router: r}
}

// buildProvider picks the model backend for one-shot text calls. One decision,
// made in bot.TitleBackend, so this and the bot cannot drift apart the way they
// had: both grew the same switch and both ended in "anything else is claude".
func buildProvider(cfg *config.Config, resolver *models.Resolver) agent.ModelProvider {
	p, _ := bot.TitleBackend(cfg, resolver)
	return p
}

// --- chat command (direct, no gateway) ---

func runChat(args []string) {
	fs := flag.NewFlagSet("chat", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to config file")
	envPath := fs.String("env", ".env", "Path to .env file")
	modelOverride := fs.String("model", "", "Model override")
	fs.Parse(args)

	loadEnv(*envPath)

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	configureFSGuard(cfg, false)

	resolver := models.NewResolver(cfg.Models.Default, cfg.Models.Custom)
	chatProvider := buildProvider(cfg, resolver)

	modelID := resolver.Default()
	if *modelOverride != "" {
		if m := resolver.Lookup(*modelOverride); m != nil {
			modelID = m.ID
		}
	}

	m := resolver.Lookup(modelID)
	maxTokens := 8192
	contextWindow := 200000
	if m != nil {
		maxTokens = m.MaxTokens
		contextWindow = m.ContextWindow
	}

	executor := tools.New(tools.ExecutorConfig{
		ShellTimeout:   cfg.Tools.ShellTimeout,
		MaxOutputBytes: cfg.Tools.MaxOutputBytes,
	})

	// Build tool definitions from executor
	toolDefs := buildToolDefs()

	ctxEngine := agentctx.NewEngine(contextWindow)

	fmt.Printf("BomClaw Chat — model: %s\nType /quit to exit\n\n", modelID)

	cli := channel.NewCLI()
	cli.Start(context.Background(), func(ctx context.Context, msg channel.InboundMessage) *channel.OutboundMessage {
		if msg.Command == "quit" || msg.Command == "exit" {
			os.Exit(0)
		}
		if msg.Command == "reset" {
			ctxEngine.Clear()
			return &channel.OutboundMessage{Text: "Session cleared."}
		}

		userText := msg.Text
		if userText == "" {
			userText = "/" + msg.Command + " " + msg.Args
		}

		result, err := agent.RunAgent(ctx, agent.RunParams{
			Provider:     chatProvider,
			ToolExecutor: &toolAdapter{executor: executor},
			ModelID:      modelID,
			SystemPrompt: cfg.Claude.SystemPrompt,
			UserMessage:  userText,
			Messages:     ctxEngine.Messages(),
			Tools:        toolDefs,
			MaxTokens:    maxTokens,
			OnText:       func(text string) { fmt.Print(text) },
			OnToolCall:   func(name, input string) { fmt.Printf("\n🔧 %s\n", name) },
			OnToolResult: func(name, output string, isErr bool) {
				if isErr {
					fmt.Printf("❌ %s error\n", name)
				}
			},
		})

		if err != nil {
			return &channel.OutboundMessage{Text: fmt.Sprintf("Error: %v", err)}
		}

		// Update context engine with new messages
		ctxEngine.SetMessages(result.Messages)

		fmt.Println() // newline after streaming
		return nil    // already printed via OnText
	})
}

// toolAdapter bridges tools.Executor to agent.ToolExecutor interface.
type toolAdapter struct {
	executor *tools.Executor
}

func (a *toolAdapter) Execute(ctx context.Context, name string, input json.RawMessage) agent.ToolResult {
	r := a.executor.Run(ctx, name, input)
	return agent.ToolResult{Content: r.Output, IsError: r.IsError}
}

// buildToolDefs creates agent.ToolDef from the tool names we support.
func buildToolDefs() []agent.ToolDef {
	names := []struct{ name, desc string }{
		{"run_shell", "Execute a shell command (bash on macOS and Linux, PowerShell on Windows)"},
		{"read_file", "Read file contents"},
		{"write_file", "Write file contents"},
		{"list_dir", "List directory"},
		{"search_files", "Search files by name or content"},
		{"take_screenshot", "Take screenshot"},
		{"get_clipboard", "Get clipboard contents"},
		{"set_clipboard", "Set clipboard contents"},
		{"run_applescript", "Run AppleScript"},
		{"open_app", "Open application"},
		{"get_system_info", "Get system information"},
		{"list_processes", "List running processes"},
		{"kill_process", "Kill a process"},
		{"browse_url", "Open URL in browser"},
		// Browser automation (native CDP)
		{"browser_navigate", "Navigate browser to a URL. Launches Chrome with CDP if needed."},
		{"browser_snapshot", "Get a DOM snapshot of the current page with element refs (n1, n2, etc). Always snapshot first to get refs."},
		{"browser_click", "Click an element by its ref (e.g. n3). Always snapshot first to get refs."},
		{"browser_fill", "Clear and type text into an input field by ref (e.g. n5). Use for form fields."},
		{"browser_type", "Append text to an input field by ref (does not clear first)."},
		{"browser_select", "Select a dropdown option by ref (e.g. n7) and value."},
		{"browser_scroll", "Scroll the page in a direction (up/down/left/right)."},
		{"browser_screenshot", "Take a screenshot of the current browser page."},
		{"browser_get_text", "Get text, HTML, value, title, or URL from an element or page."},
		{"browser_eval", "Execute JavaScript code in the browser and return the result."},
		{"browser_wait", "Wait for an element ref to appear, text to be visible, or a number of milliseconds."},
		{"browser_back", "Navigate back in browser history."},
	}

	// Import tool schemas from claude package tools
	var defs []agent.ToolDef
	for _, n := range names {
		// run_applescript exists only on macOS. Offering it anywhere else just
		// invites the model to spend a turn discovering that it cannot work.
		if n.name == "run_applescript" && runtime.GOOS != "darwin" {
			continue
		}
		schema := findToolSchema(n.name)
		defs = append(defs, agent.ToolDef{
			Name:        n.name,
			Description: n.desc,
			InputSchema: schema,
		})
	}
	return defs
}

// --- gateway service commands ---

func resolveAbsPath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

func resolveBinaryPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return exe, nil
	}
	// Warn if binary is in a temp directory (e.g. go run)
	if isTempPath(real) {
		fmt.Fprintln(os.Stderr, "Warning: binary is in a temp directory — install from a stable path")
	}
	return real, nil
}

// startFileLogging tees the log to a file as well as stderr.
//
// This exists because Task Scheduler cannot redirect a task's output. The first
// attempt wrapped the action in `cmd /c ... >>log`, which was worse than it
// looks: Task Scheduler then manages cmd rather than the gateway, so ending the
// task orphaned a live gateway that went on holding the inherited log handle —
// and every later start failed, because cmd could not reopen a file the orphan
// still had open. Writing the log from inside the process keeps the gateway
// itself as the task's action, which is what makes stop, status and the
// keep-alive work at all.
//
// The file is intentionally never closed: it lives exactly as long as the
// process does.
func startFileLogging(path string) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		log.Printf("gateway: could not create log dir for %s: %v", path, err)
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		log.Printf("gateway: could not open --log-file %s: %v", path, err)
		return
	}
	// The file only — deliberately NOT io.MultiWriter(os.Stderr, f).
	//
	// MultiWriter stops at the first writer that returns an error, so a
	// failing stderr silently takes the file down with it. That is what
	// happened: a service gateway logged normally for a while, then went
	// completely silent for 96 minutes while still serving requests, leaving
	// no trace of the turns it handled.
	//
	// Teeing to stderr is pure liability here anyway. --log-file is passed by
	// the service installer, which also hides the console window, so nothing
	// is reading stderr — and a console whose output is never drained is a
	// well-known way to make writes block, which would take the single mutex
	// inside log with it and stall every goroutine that logs.
	log.SetOutput(f)
}

// serviceLogHint names where the installed gateway's output ends up, which
// differs per service manager: systemd captures it in the journal, while the
// LaunchAgent and the Windows Scheduled Task redirect it to files.
func serviceLogHint() string {
	if runtime.GOOS == "linux" {
		return "journalctl --user -u bomclaw-gateway"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "~/.goterm/logs/gateway.err.log"
	}
	return filepath.Join(home, ".goterm", "logs", "gateway.err.log")
}

// isTempPath reports whether p sits under a temp directory — where `go run`
// leaves a binary that will not exist by the time a service manager tries to
// start it.
//
// os.TempDir covers %TEMP% on Windows and $TMPDIR on Unix; the literal /tmp
// and /temp checks stay for a Unix box whose TMPDIR is unset or points
// somewhere else. The comparison is case-insensitive because Windows paths are.
func isTempPath(p string) bool {
	lower := strings.ToLower(filepath.ToSlash(p))
	if tmp := os.TempDir(); tmp != "" {
		prefix := strings.ToLower(filepath.ToSlash(tmp))
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return strings.Contains(lower, "/tmp/") || strings.Contains(lower, "/temp/")
}

func buildInstallEnv(configPath, envPath string) map[string]string {
	env := map[string]string{}

	home, err := os.UserHomeDir()
	if err == nil {
		env["HOME"] = home
	}

	// Load .env to capture API keys
	if envPath != "" {
		loadEnv(envPath)
	}
	// Load config to capture API keys
	if configPath != "" {
		cfg, err := config.Load(configPath)
		if err == nil {
			if cfg.Claude.APIKey != "" {
				env["ANTHROPIC_API_KEY"] = cfg.Claude.APIKey
			}
			if cfg.Telegram.Token != "" {
				env["TELEGRAM_TOKEN"] = cfg.Telegram.Token
			}
		}
	}

	// Also pick up from current env (env overrides config)
	if v := os.Getenv("ANTHROPIC_API_KEY"); v != "" {
		env["ANTHROPIC_API_KEY"] = v
	}
	if v := os.Getenv("TELEGRAM_TOKEN"); v != "" {
		env["TELEGRAM_TOKEN"] = v
	}

	// Inherit PATH so LaunchAgent can find executables like "claude", "node"
	if v := os.Getenv("PATH"); v != "" {
		env["PATH"] = v
	}

	return env
}

// serviceAgentFlag names whose service a `bomclaw gateway …` command acts on.
// Each agent on this machine runs its own gateway service off the shared
// binary, so without this every command would reach for agent 1's.
func serviceAgentFlag(fs *flag.FlagSet) *string {
	def := os.Getenv("BOMCLAW_AGENT_ID")
	if def == "" {
		def = daemon.DefaultAgentID
	}
	return fs.String("agent", def,
		"Which agent's service to act on (default $BOMCLAW_AGENT_ID, else "+daemon.DefaultAgentID+")")
}

func runGatewayInstall(args []string) {
	fs := flag.NewFlagSet("gateway install", flag.ExitOnError)
	port := fs.Int("port", 18789, "Gateway port")
	bind := fs.String("bind", "127.0.0.1", "Bind address")
	configPath := fs.String("config", "config.yaml", "Path to config file")
	envPath := fs.String("env", ".env", "Path to .env file")
	force := fs.Bool("force", false, "Force reinstall even if already installed")
	agent := serviceAgentFlag(fs)
	fs.Parse(args)

	svc, err := daemon.Resolve(*agent)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	// Check if already installed
	if !*force {
		installed, _ := svc.IsInstalled()
		if installed {
			fmt.Printf("Service already installed (%s). Use --force to reinstall.\n", svc.Label())
			fmt.Printf("Unit: %s\n", svc.UnitPath())
			return
		}
	}

	binPath, err := resolveBinaryPath()
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	absConfig := resolveAbsPath(*configPath)
	absEnv := resolveAbsPath(*envPath)

	installArgs := daemon.InstallArgs{
		BinaryPath:  binPath,
		Port:        *port,
		Bind:        *bind,
		ConfigPath:  absConfig,
		EnvFile:     absEnv,
		Environment: buildInstallEnv(absConfig, absEnv),
		Description: "BomClaw Gateway",
		Force:       *force,
	}

	ctx := context.Background()
	if err := svc.Install(ctx, installArgs); err != nil {
		log.Fatalf("install failed: %v", err)
	}

	fmt.Printf("Service installed via %s\n", svc.Label())
	fmt.Printf("Unit: %s\n", svc.UnitPath())

	// Health check
	fmt.Print("Waiting for gateway to become healthy...")
	result, err := daemon.WaitForHealthy(ctx, *port, *bind, daemon.HealthOpts{})
	if err != nil {
		fmt.Printf(" timeout\n")
		fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
		fmt.Fprintf(os.Stderr, "Check logs: %s\n", serviceLogHint())
	} else {
		fmt.Printf(" ok (%s, %d attempts)\n", result.Elapsed.Round(time.Millisecond), result.Attempts)
	}

	// Linger check (Linux only)
	if runtime.GOOS == "linux" {
		daemon.PromptLinger()
	}

	fmt.Println()
	fmt.Println("Manage with:")
	fmt.Println("  bomclaw gateway status   — check health")
	fmt.Println("  bomclaw gateway restart   — restart service")
	fmt.Println("  bomclaw gateway stop      — stop service")
	fmt.Println("  bomclaw gateway uninstall — remove service")
}

func runGatewayUninstall(args []string) {
	fs := flag.NewFlagSet("gateway uninstall", flag.ExitOnError)
	agent := serviceAgentFlag(fs)
	fs.Parse(args)

	svc, err := daemon.Resolve(*agent)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	if err := svc.Uninstall(context.Background()); err != nil {
		log.Fatalf("uninstall failed: %v", err)
	}
	fmt.Println("Service uninstalled.")
}

func runGatewayStart(args []string) {
	fs := flag.NewFlagSet("gateway start", flag.ExitOnError)
	agent := serviceAgentFlag(fs)
	fs.Parse(args)

	svc, err := daemon.Resolve(*agent)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	installed, _ := svc.IsInstalled()
	if !installed {
		fmt.Fprintln(os.Stderr, "Service not installed. Run: bomclaw gateway install")
		os.Exit(1)
	}

	if err := svc.Start(context.Background()); err != nil {
		log.Fatalf("start failed: %v", err)
	}
	fmt.Println("Service started.")
}

func runGatewayStop(args []string) {
	fs := flag.NewFlagSet("gateway stop", flag.ExitOnError)
	agent := serviceAgentFlag(fs)
	fs.Parse(args)

	svc, err := daemon.Resolve(*agent)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	if err := svc.Stop(context.Background()); err != nil {
		log.Fatalf("stop failed: %v", err)
	}
	fmt.Println("Service stopped.")
}

func runGatewayRestart(args []string) {
	fs := flag.NewFlagSet("gateway restart", flag.ExitOnError)
	port := fs.Int("port", 18789, "Gateway port (for health check)")
	bind := fs.String("bind", "127.0.0.1", "Bind address (for health check)")
	agent := serviceAgentFlag(fs)
	fs.Parse(args)

	svc, err := daemon.Resolve(*agent)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	installed, _ := svc.IsInstalled()
	if !installed {
		fmt.Fprintln(os.Stderr, "Service not installed. Run: bomclaw gateway install")
		os.Exit(1)
	}

	if err := svc.Restart(context.Background()); err != nil {
		log.Fatalf("restart failed: %v", err)
	}

	fmt.Print("Waiting for gateway to become healthy...")
	ctx := context.Background()
	result, err := daemon.WaitForHealthy(ctx, *port, *bind, daemon.HealthOpts{})
	if err != nil {
		fmt.Printf(" timeout\n")
		fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
	} else {
		fmt.Printf(" ok (%s)\n", result.Elapsed.Round(time.Millisecond))
	}
}

func runGatewayServiceStatus(args []string) {
	fs := flag.NewFlagSet("gateway status", flag.ExitOnError)
	port := fs.Int("port", 18789, "Gateway port (for health probe)")
	bind := fs.String("bind", "127.0.0.1", "Bind address")
	agent := serviceAgentFlag(fs)
	fs.Parse(args)

	svc, err := daemon.Resolve(*agent)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}

	// Service installation check
	installed, _ := svc.IsInstalled()
	if !installed {
		fmt.Printf("Service:   not installed\n")
		fmt.Printf("Backend:   %s\n", svc.Label())
		return
	}

	fmt.Printf("Service:   installed (%s)\n", svc.Label())
	fmt.Printf("Unit:      %s\n", svc.UnitPath())

	// Runtime status
	rt, err := svc.ReadRuntime()
	if err != nil {
		fmt.Printf("Status:    error (%v)\n", err)
	} else {
		fmt.Printf("Status:    %s", rt.Status)
		if rt.SubState != "" && rt.SubState != rt.Status {
			fmt.Printf(" (%s)", rt.SubState)
		}
		fmt.Println()
		if rt.PID > 0 {
			fmt.Printf("PID:       %d\n", rt.PID)
		}
		if rt.Status == "failed" {
			fmt.Printf("Exit:      %d (%s)\n", rt.ExitCode, rt.ExitReason)
		}
	}

	// HTTP health probe
	addr := net.JoinHostPort(*bind, fmt.Sprintf("%d", *port))
	fmt.Printf("Endpoint:  http://%s/health\n", addr)

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		fmt.Printf("Health:    unreachable\n")
	} else {
		conn.Close()
		fmt.Printf("Health:    port open\n")
	}
}

func findToolSchema(name string) map[string]any {
	// Hardcoded minimal schemas — the real schemas are in claude/tools.go
	// but those use SDK types. Here we use plain maps for the direct API.
	schemas := map[string]map[string]any{
		"run_shell": {"type": "object", "properties": map[string]any{
			"command":     map[string]any{"type": "string", "description": "Shell command to execute"},
			"working_dir": map[string]any{"type": "string", "description": "Working directory"},
			"timeout":     map[string]any{"type": "integer", "description": "Timeout in seconds"},
		}, "required": []string{"command"}},
		"read_file": {"type": "object", "properties": map[string]any{
			"path":   map[string]any{"type": "string", "description": "File path"},
			"offset": map[string]any{"type": "integer", "description": "Start line"},
			"limit":  map[string]any{"type": "integer", "description": "Number of lines"},
		}, "required": []string{"path"}},
		"write_file": {"type": "object", "properties": map[string]any{
			"path":    map[string]any{"type": "string", "description": "File path"},
			"content": map[string]any{"type": "string", "description": "Content"},
			"append":  map[string]any{"type": "boolean", "description": "Append mode"},
		}, "required": []string{"path", "content"}},
		"list_dir": {"type": "object", "properties": map[string]any{
			"path":        map[string]any{"type": "string", "description": "Directory path"},
			"recursive":   map[string]any{"type": "boolean", "description": "Recursive listing"},
			"show_hidden": map[string]any{"type": "boolean", "description": "Show hidden files"},
		}},
		"search_files": {"type": "object", "properties": map[string]any{
			"path":    map[string]any{"type": "string", "description": "Search directory"},
			"pattern": map[string]any{"type": "string", "description": "Search pattern"},
		}, "required": []string{"pattern"}},
		"take_screenshot": {"type": "object", "properties": map[string]any{}},
		"get_clipboard":   {"type": "object", "properties": map[string]any{}},
		"set_clipboard": {"type": "object", "properties": map[string]any{
			"text": map[string]any{"type": "string", "description": "Text to copy"},
		}, "required": []string{"text"}},
		"run_applescript": {"type": "object", "properties": map[string]any{
			"script": map[string]any{"type": "string", "description": "AppleScript code"},
		}, "required": []string{"script"}},
		"open_app": {"type": "object", "properties": map[string]any{
			"name": map[string]any{"type": "string", "description": "App name or path"},
		}, "required": []string{"name"}},
		"get_system_info": {"type": "object", "properties": map[string]any{}},
		"list_processes": {"type": "object", "properties": map[string]any{
			"filter":  map[string]any{"type": "string", "description": "Filter by name"},
			"sort_by": map[string]any{"type": "string", "description": "Sort by: cpu, memory, pid"},
		}},
		"kill_process": {"type": "object", "properties": map[string]any{
			"pid":    map[string]any{"type": "integer", "description": "Process ID"},
			"name":   map[string]any{"type": "string", "description": "Process name"},
			"signal": map[string]any{"type": "string", "description": "TERM or KILL"},
		}},
		"browse_url": {"type": "object", "properties": map[string]any{
			"url": map[string]any{"type": "string", "description": "URL to open"},
		}, "required": []string{"url"}},

		// Browser automation tools (native CDP)
		"browser_navigate": {"type": "object", "properties": map[string]any{
			"url": map[string]any{"type": "string", "description": "URL to navigate to"},
		}, "required": []string{"url"}},
		"browser_snapshot": {"type": "object", "properties": map[string]any{
			"selector":    map[string]any{"type": "string", "description": "CSS selector to scope the snapshot"},
			"interactive": map[string]any{"type": "boolean", "description": "Show only interactive elements (default true)"},
		}},
		"browser_click": {"type": "object", "properties": map[string]any{
			"ref":     map[string]any{"type": "string", "description": "Element ref from snapshot (e.g. n3)"},
			"new_tab": map[string]any{"type": "boolean", "description": "Open in new tab"},
		}, "required": []string{"ref"}},
		"browser_fill": {"type": "object", "properties": map[string]any{
			"ref":  map[string]any{"type": "string", "description": "Element ref for the input field"},
			"text": map[string]any{"type": "string", "description": "Text to fill (clears field first)"},
		}, "required": []string{"ref", "text"}},
		"browser_type": {"type": "object", "properties": map[string]any{
			"ref":  map[string]any{"type": "string", "description": "Element ref for the input field"},
			"text": map[string]any{"type": "string", "description": "Text to type (appends, does not clear)"},
		}, "required": []string{"ref", "text"}},
		"browser_select": {"type": "object", "properties": map[string]any{
			"ref":   map[string]any{"type": "string", "description": "Element ref for the dropdown"},
			"value": map[string]any{"type": "string", "description": "Value to select"},
		}, "required": []string{"ref", "value"}},
		"browser_scroll": {"type": "object", "properties": map[string]any{
			"direction": map[string]any{"type": "string", "description": "Scroll direction: up, down, left, right (default: down)"},
			"pixels":    map[string]any{"type": "integer", "description": "Pixels to scroll (default: 300)"},
		}},
		"browser_screenshot": {"type": "object", "properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "Output file path (default: browser-screenshot.png in the system temp directory)"},
		}},
		"browser_get_text": {"type": "object", "properties": map[string]any{
			"ref":      map[string]any{"type": "string", "description": "Element ref to get text from (omit for full page)"},
			"property": map[string]any{"type": "string", "description": "Property: text, html, value, title, url (default: text)"},
		}},
		"browser_eval": {"type": "object", "properties": map[string]any{
			"expression": map[string]any{"type": "string", "description": "JavaScript expression to evaluate"},
		}, "required": []string{"expression"}},
		"browser_wait": {"type": "object", "properties": map[string]any{
			"ref":  map[string]any{"type": "string", "description": "Element ref to wait for"},
			"text": map[string]any{"type": "string", "description": "Text to wait for on page"},
			"ms":   map[string]any{"type": "integer", "description": "Milliseconds to wait"},
		}},
		"browser_back": {"type": "object", "properties": map[string]any{}},
	}
	if s, ok := schemas[name]; ok {
		return s
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

// absPath makes the config path usable from a settings handler that may run
// long after the process changed directory.
func absPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// restartSelf returns the function the settings screen uses to apply a backend
// change, or nil when this gateway is not under a service manager — in which
// case the screen says the config was written and a restart is the operator's
// to do, rather than pretending the change took effect.
func restartSelf(agentID string) func() error {
	svc, err := daemon.Resolve(agentID)
	if err != nil {
		log.Printf("settings: no service manager for %s (%v) — backend changes will need a manual restart", agentID, err)
		return nil
	}
	return func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return svc.Restart(ctx)
	}
}

// reviveAgent starts another agent's gateway from this process, for the
// settings screen's restart button. It is separate from restartSelf because
// the case it exists for is the one restartSelf cannot serve: the agent that
// is not answering is not running a handler that could restart it.
func reviveAgent(agentID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return daemon.Revive(ctx, agentID)
}

// ownerChat is the Telegram conversation that belongs to the owner. A private
// chat's id equals the user's id, so the first trusted user is that
// conversation — the same assumption Bot.Notify already makes. Zero when there
// is no allow-list, in which case the screens and the CLI say so rather than
// guessing a number.
func ownerChat(cfg *config.Config) int64 {
	if len(cfg.Security.AllowedUserIDs) == 0 {
		return 0
	}
	return cfg.Security.AllowedUserIDs[0]
}

// stuckMessage is what the owner reads when a goal stops for them. It has to
// carry the decision, not just the fact: the reason it stopped, what it had
// done by then, and the one command that starts it again — typed on a phone,
// at whatever hour it stopped.
func stuckMessage(t *coord.Task) string {
	ask := coord.AttentionQuestion(t)
	if ask == "" {
		ask = "it is waiting on a decision"
	}
	return fmt.Sprintf("⏸ *%s* needs you\n\n%s\n\nAnswer with:\n"+
		"`bomclaw task unblock --id %s --note \"<your answer>\"`", t.Title, ask, t.ID)
}

// configureFSGuard fences every CLI this process starts off the folders macOS
// guards with TCC (internal/fsguard). It has to run before the first turn:
// the guard applies to commands started after it, not to ones already running.
func configureFSGuard(cfg *config.Config, announce bool) {
	g := cfg.Security.FSGuard
	home, _ := os.UserHomeDir()
	fsguard.Configure(fsguard.Options{Enabled: g.On(), Home: home, Deny: g.Deny, Allow: g.Allow})
	if !announce {
		return
	}
	if paths := fsguard.Paths(); len(paths) > 0 {
		log.Printf("fs guard: agents' CLIs run sandboxed away from %d folders (%s …); security.fs_guard to change",
			len(paths), strings.Join(paths[:min(3, len(paths))], ", "))
	} else {
		log.Printf("fs guard: off")
	}
}

// taskGate is the machine-wide turn limit for the task lane, or nil when it
// is off. A nil *coord.TurnGate must not become a non-nil interface.
func taskGate(cfg *config.Config, db *coord.DB) execution.Gate {
	if db == nil {
		return nil
	}
	n := coord.MachineTurnSlots(cfg.Turns.MachineMax)
	if n <= 0 {
		return nil
	}
	return &coord.TurnGate{DB: db, Agent: cfg.Agent.ID, Max: n}
}
