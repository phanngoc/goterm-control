package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/ngocp/goterm-control/internal/approvals"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// `bomclaw plugins` is the agent's own handle on its toolkit, and a person's
// view of it. The listing is computed by the same plugins.Load a turn uses,
// from the same two folders, so "why is that plugin not doing anything" is
// answered by looking: its status and the reason sit on its row.

const pluginsUsage = `Usage: bomclaw plugins <command> [flags]

  list                       Every plugin and skill, its status, and why
  show <name>                One plugin in full: contributions, config, reasons
  prompt                     The block the agent receives on its next turn
  new <name>                 Scaffold a plugin in this agent's workspace
  install <git-url|folder>   Fetch a plugin (--ref, --path, --name, --replace, --trust)
  install --project <room id|folder>
                             Fetch what the project's bomclaw.json declares by
                             source ({name, source, ref}) into the machine
                             library ~/.bomclaw/plugins/<name>@<ref>, for every
                             agent; one already there is not fetched again
  update <name>              Re-fetch an installed plugin from its source (--trust)
  uninstall <name>           Remove a plugin and forget its switches and settings
  migrate                    Move skill folders from skills/ into plugins/ (also runs at gateway start)
  enable|disable <name>      Turn a plugin (or a bare skill) on or off for this
                             agent. With --project <room id|folder>: add it to,
                             or drop it from, that project's bomclaw.json
                             "plugins" — for every agent, read once
                             plugins.project_scoped is on
  trust|untrust <name>       Let a plugin run commands/MCP, or stop it. With
                             --project <room id|folder>: for that project and
                             every agent in it, at the plugin's current code
                             (owner/admin, from your own terminal, not an
                             agent's turn); without: this agent's list by name
  config <name> [k=v ...]    Show settings, or set them (k= clears one)
  scope <name> [project ...] Pin a plugin to projects (channel id or folder);
                             --global: every turn has it, project_scoped or
                             not; no project and no --global: the default —
                             every turn while plugins.project_scoped is off,
                             only projects that enable it once it is on

Flags: --workspace <dir> (the agent's; default $BOMCLAW_AGENT_WORKSPACE, then config)
       --project <dir|room id> (the turn's folder; default the current directory)
       --by <account>    (trust --project: who decides; default the owner)
       --json            (list/show as JSON)
       --scoped          (list/show/prompt as with plugins.project_scoped on;
                         default: $BOMCLAW_PLUGINS_PROJECT_SCOPED in a turn,
                         else the config's plugins.project_scoped)

Changes apply from the agent's next turn; nothing restarts.`

func runPlugins(args []string) {
	fs := flag.NewFlagSet("plugins", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to config file")
	workspace := fs.String("workspace", "", "The agent's workspace")
	project := fs.String("project", "", "The folder a turn runs in")
	asJSON := fs.Bool("json", false, "Print JSON")
	ref := fs.String("ref", "", "install: branch or tag")
	subPath := fs.String("path", "", "install: the plugin's folder inside the repository")
	asName := fs.String("name", "", "install: install under this name")
	replace := fs.Bool("replace", false, "install: overwrite an existing plugin of that name")
	trust := fs.Bool("trust", false, "install/update: let its commands, env and MCP servers run")
	global := fs.Bool("global", false, "scope: make the plugin global again")
	dbPath := fs.String("db", coord.DefaultPath(), "shared coordination database: project trust, channel ids")
	by := fs.String("by", coord.OwnerUserID, "trust/untrust --project: the account deciding")
	scoped := fs.Bool("scoped", false, "load as with plugins.project_scoped on")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, pluginsUsage) }

	sub, rest := "list", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}
	// Positional arguments may come before or after the flags.
	var pos []string
	for len(rest) > 0 {
		fs.Parse(rest)
		rest = fs.Args()
		if len(rest) > 0 {
			pos, rest = append(pos, rest[0]), rest[1:]
		}
	}

	// Project trust lives in the shared database: with it open, every load
	// below decides trust the way the agent's turns do. Without it (no
	// database on this machine yet) trust is each agent's list, as before.
	var db *coord.DB
	if _, err := os.Stat(*dbPath); err == nil {
		if db, err = coord.Open(*dbPath); err == nil {
			defer db.Close()
			gateway.InstallPluginTrust(db)
		} else {
			fmt.Fprintf(os.Stderr, "warning: %v — project trust is not read\n", err)
			db = nil
		}
	}

	// plugins.project_scoped, as the agent's turns have it, and the machine
	// library its scoped loads read.
	plugins.SetProjectScoped(*scoped || cliProjectScoped(*configPath))
	plugins.SetLibraryDir(plugins.DefaultLibraryDir())

	projectTrust := (sub == "trust" || sub == "untrust") && *project != ""
	projectEnable := (sub == "enable" || sub == "disable") && *project != ""
	projectInstall := sub == "install" && *project != "" && len(pos) == 0
	var ws string
	if projectTrust || projectEnable || projectInstall {
		// The project's decision, for every agent: no agent's folder needed,
		// though one is used to find a plugin it installed.
		ws = optionalWorkspace(*workspace, *configPath)
	} else {
		ws = pluginWorkspace(*workspace, *configPath)
	}
	turn := *project
	if turn == "" {
		turn, _ = os.Getwd()
	} else if st, err := os.Stat(turn); (err != nil || !st.IsDir()) && db != nil && !projectTrust && !projectEnable {
		c, err := gateway.ResolveProject(db, turn)
		exitIf(err)
		// A turn fetches for its own workspace's rooms only, as enable
		// edits only theirs: the library is the whole machine's.
		if sc := turnScope(); projectInstall && sc != nil && !channelInScope(db, sc, c.ID) {
			exitIf(fmt.Errorf("%s is not reachable from this turn", *project))
		}
		turn = c.Workspace
	}
	need := func(n int) {
		if len(pos) < n {
			fs.Usage()
			os.Exit(1)
		}
	}

	switch sub {
	case "list", "ls":
		pluginList(plugins.Load(ws, turn), *asJSON)
	case "show":
		need(1)
		pluginShow(plugins.Load(ws, turn), pos[0], *asJSON)
	case "prompt":
		fmt.Print(plugins.Load(ws, turn).Prompt())
	case "new":
		need(1)
		dir, err := plugins.Scaffold(ws, pos[0])
		exitIf(err)
		fmt.Printf("created %s\nEdit %s, then `bomclaw plugins show %s`.\n", dir, plugins.File, pos[0])
	case "install":
		if projectInstall {
			installForProject(turn, *project, *asJSON)
			return
		}
		need(1)
		inst, err := plugins.Install(ws, plugins.Source{URL: pos[0], Ref: *ref, Path: *subPath},
			plugins.InstallOptions{Name: *asName, Replace: *replace, Trust: *trust})
		exitIf(err)
		reportInstall(inst, "installed")
	case "update":
		need(1)
		inst, err := plugins.Update(ws, pos[0], *trust)
		exitIf(err)
		reportInstall(inst, "updated")
	case "uninstall", "remove", "rm":
		need(1)
		exitIf(plugins.Uninstall(ws, pos[0]))
		fmt.Printf("%s uninstalled — from the next turn\n", pos[0])
	case "migrate":
		moved, skipped, err := plugins.MigrateSkills(ws)
		exitIf(err)
		for _, m := range moved {
			tag := ""
			if m.Bundled {
				tag = " (bundled manifest)"
			}
			fmt.Printf("moved %s → %s%s\n", m.Name, m.To, tag)
		}
		for _, s := range skipped {
			fmt.Printf("left in place: %s\n", s)
		}
		if len(moved) == 0 && len(skipped) == 0 {
			fmt.Println("nothing to migrate — every skill is already a plugin")
		}
	case "enable", "disable":
		need(1)
		if *project != "" {
			out, notes, err := enableForProject(db, *project, pos[0], sub == "enable", ws)
			exitIf(err)
			fmt.Println(out)
			for _, n := range notes {
				fmt.Fprintln(os.Stderr, "note: "+n)
			}
			return
		}
		updateState(ws, func(st *plugins.State) { st.SetEnabled(pos[0], sub == "enable") })
		fmt.Printf("%s %sd — from the next turn\n", pos[0], sub)
	case "trust", "untrust":
		need(1)
		if projectTrust {
			projectTrustCmd(db, *dbPath, sub, pos[0], *project, *by, ws)
			return
		}
		updateState(ws, func(st *plugins.State) { st.SetTrusted(pos[0], sub == "trust") })
		fmt.Printf("%s %sed for this agent — from the next turn\n", pos[0], sub)
		if p := plugins.Load(ws, turn).Find(pos[0]); p != nil && p.Scope == plugins.ScopeProject && p.TrustProject != "" {
			fmt.Fprintf(os.Stderr, "note: in %s, %s is a project plugin and trust there is per project, not by name:\n"+
				"  bomclaw plugins %s %s --project %s   (owner/admin, in your own terminal)\n",
				p.TrustProject, p.Name, sub, p.Name, p.TrustProject)
		}
	case "config":
		need(1)
		if len(pos) == 1 {
			pluginConfig(plugins.Load(ws, turn), pos[0])
			return
		}
		updateState(ws, func(st *plugins.State) {
			for _, kv := range pos[1:] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					exitIf(fmt.Errorf("%q is not key=value", kv))
				}
				st.SetConfig(pos[0], k, v)
			}
		})
		pluginConfig(plugins.Load(ws, turn), pos[0])
	case "scope":
		need(1)
		var dirs []string
		if !*global {
			for _, ref := range pos[1:] {
				dir, err := projectFolder(*dbPath, ref)
				exitIf(err)
				dirs = append(dirs, dir)
			}
		}
		updateState(ws, func(st *plugins.State) {
			st.SetOnly(pos[0], dirs)
			st.SetGlobal(pos[0], *global)
		})
		switch {
		case len(dirs) == 0 && !*global && plugins.ProjectScopedDefault():
			fmt.Printf("%s: only in projects that enable it (bomclaw.json \"plugins\") — from the next turn\n", pos[0])
		case len(dirs) == 0 && !*global:
			fmt.Printf("%s is global — every turn has it, from the next turn (once plugins.project_scoped is on, only projects that enable it: add --global to keep it in every turn)\n", pos[0])
		case len(dirs) == 0:
			fmt.Printf("%s is global — every turn has it, from the next turn\n", pos[0])
		default:
			fmt.Printf("%s only in %s — from the next turn\n", pos[0], strings.Join(dirs, ", "))
		}
	case "help", "-h", "--help":
		fs.Usage()
	default:
		fs.Usage()
		os.Exit(1)
	}
}

// cliProjectScoped is plugins.project_scoped for this command: inside an
// agent's turn, what the gateway put in the turn's environment (the config
// is not in the project's folder the turn runs in); elsewhere, the config.
func cliProjectScoped(configPath string) bool {
	if v, ok := os.LookupEnv(plugins.ScopedEnv); ok {
		return v == "1" || v == "true"
	}
	if os.Getenv(plugins.WorkspaceEnv) != "" {
		return false // a turn of a gateway with the flag off
	}
	if cfg, err := config.Load(configPath); err == nil {
		return cfg.Plugins.ProjectScoped
	}
	return false
}

// enableForProject turns a plugin on or off for a project — its room id, or
// its folder — in the project's bomclaw.json, for every agent. An agent may
// do this itself: turning a plugin on gives it nothing it was not given, as
// a third-party plugin's code still waits for the project's trust.
// Returns the line to print and notes for stderr.
func enableForProject(db *coord.DB, ref, name string, on bool, ws string) (string, []string, error) {
	dir, label := ref, ref
	if st, err := os.Stat(ref); err != nil || !st.IsDir() {
		if db == nil {
			return "", nil, fmt.Errorf("%q is not a folder, and without the shared database a room id cannot be looked up", ref)
		}
		c, err := gateway.ResolveProject(db, ref)
		if err != nil {
			return "", nil, err
		}
		// A turn edits the bomclaw.json of its own workspace's rooms only:
		// the file is read by every agent that works there.
		if sc := turnScope(); sc != nil && !channelInScope(db, sc, c.ID) {
			return "", nil, fmt.Errorf("%s is not reachable from this turn", ref)
		}
		dir, label = c.Workspace, c.ID
	}
	dir, _ = filepath.Abs(dir)
	if plugins.IsCore(name) {
		return fmt.Sprintf("%s is a core plugin: every turn loads it, there is nothing to turn on or off per project", name), nil, nil
	}
	p := plugins.Load(ws, dir, plugins.ProjectScoped(true), plugins.Quiet()).Find(name)
	var notes []string
	if p != nil && p.InProjectRepo() {
		if on {
			return fmt.Sprintf("%s comes with %s's repo (%s): being there turns it on, it needs no entry", name, label, p.Dir), nil, nil
		}
		notes = append(notes, fmt.Sprintf("%s comes with %s's repo (%s) and stays on while it is there — remove it from the repo, or `bomclaw plugins disable %s` for this agent only", name, label, p.Dir, name))
	}
	changed, err := plugins.SetProjectPlugin(dir, name, on)
	if err != nil {
		return "", nil, err
	}
	file := plugins.ProjectFileFor(dir)
	var out string
	switch {
	case on && changed:
		out = fmt.Sprintf("%s enabled for %s (%s) — every agent, from the next turn", name, label, file)
	case on:
		out = fmt.Sprintf("%s is already enabled for %s — nothing changed", name, label)
	case changed:
		out = fmt.Sprintf("%s disabled for %s (%s) — every agent, from the next turn", name, label, file)
	default:
		out = fmt.Sprintf("%s was not enabled for %s — nothing changed", name, label)
	}
	if on && p == nil && ws != "" {
		notes = append(notes, fmt.Sprintf("this agent has no plugin named %s: the project lists it as pending until one is installed", name))
	}
	if on && p != nil && p.NeedsTrust() {
		notes = append(notes, fmt.Sprintf("%s is someone else's code: its commands, env and MCP servers run once %s trusts it — `bomclaw plugins trust %s --project %s` (owner/admin, in their own terminal)", name, label, name, label))
	}
	if changed && !plugins.ProjectScopedDefault() {
		notes = append(notes, "plugins.project_scoped is off: turns still load every plugin of the agent, and this list takes effect once it is on")
	}
	return out, notes, nil
}

// installForProject fetches into the machine library what the project in
// dir declares by source. A person's install fetches with their git
// credentials, so a private source works; an agent's, on its turn, is
// anonymous like the gateway's own. Fetching gives a plugin's code nothing:
// it waits for the project's trust.
func installForProject(dir, label string, asJSON bool) {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		exitIf(fmt.Errorf("%q is neither a project folder nor a room this machine knows", label))
	}
	// The library is the whole machine's and the owner's turns read it: a
	// guest workspace's turn does not add to it (review #396 I2).
	if sc := turnScope(); sc != nil && sc.Workspace != coord.DefaultWorkspaceID {
		exitIf(fmt.Errorf("the machine's plugin library is filled by the owner's projects only; this turn's workspace (%s) cannot add to it", sc.Workspace))
	}
	// From a turn the fetch is anonymous, as the gateway's own: the turn
	// was told to run this by a line a bomclaw.json put in its prompt, and a
	// file in a repository must not get the owner's keys used for it
	// (review #396 I4). A private or SSH source is a person's to install,
	// in their own terminal.
	opt := plugins.LibraryOptions{Anonymous: inAgentTurn()}
	results, err := plugins.InstallDeclared(dir, plugins.LibraryDir(), opt)
	exitIf(err)
	failed := false
	for _, r := range results {
		if r.Outcome == plugins.LibraryFailed || r.Outcome == plugins.LibraryConflict || r.Outcome == plugins.LibraryBusy {
			failed = true
		}
	}
	defer func() {
		if failed {
			os.Exit(1)
		}
	}()
	if asJSON {
		b, _ := json.MarshalIndent(results, "", "  ")
		fmt.Println(string(b))
		return
	}
	if len(results) == 0 {
		fmt.Printf("%s declares no plugins in %s — nothing to install\n", label, plugins.ProjectFile)
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PLUGIN\tOUTCOME\tWHERE / WHY")
	var trust []string
	for _, r := range results {
		what := r.Dir
		switch r.Outcome {
		case plugins.LibraryNoSource:
			what = "declared by name: the agent's copy, else the library's"
		case plugins.LibraryInstalled:
			if r.Commit != "" {
				what += fmt.Sprintf(" (commit %.12s)", r.Commit)
			}
			if r.NeedsTrust {
				trust = append(trust, r.Plugin.Name)
			}
		case plugins.LibraryFailed, plugins.LibraryConflict, plugins.LibraryBusy:
			what = r.Error
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", plugins.LibraryFolder(r.Plugin.Name, r.Plugin.Ref), r.Outcome, truncate(what, 110))
	}
	w.Flush()
	for _, name := range trust {
		fmt.Fprintf(os.Stderr, "note: %s brings code — its commands, env and MCP servers run once the project trusts it: "+
			"`bomclaw plugins trust %s --project %s` (owner/admin, in their own terminal)\n", name, name, label)
	}
	if failed && opt.Anonymous {
		fmt.Fprintf(os.Stderr, "note: from an agent's turn the fetch is anonymous (https, no stored credentials): a private or SSH source is installed by a person — `bomclaw plugins install --project %s` in their own terminal\n", label)
	}
	if !plugins.ReadsLibrary(dir) {
		fmt.Fprintf(os.Stderr, "note: %s is no room of the owner's workspace: turns there do not read the machine library\n", label)
	}
	if !plugins.ProjectScopedDefault() {
		fmt.Fprintln(os.Stderr, "note: plugins.project_scoped is off: turns read the library once it is on")
	}
}

// projectTrustCmd records or withdraws a project's trust in a plugin. A
// person's decision: from inside an agent's turn it is refused, as
// `bomclaw approve yes` is — an agent that could trust code for itself would
// not be asking anyone.
func projectTrustCmd(db *coord.DB, dbPath, sub, name, project, by, ws string) {
	if inAgentTurn() {
		exitIf(fmt.Errorf("trusting a plugin for a project is the owner's or an admin's decision, and cannot be made from inside an agent's turn — ask them to run `bomclaw plugins %s %s --project %s` in their own terminal", sub, name, project))
	}
	if db == nil {
		exitIf(fmt.Errorf("project trust is kept in the shared database, and %s cannot be opened", dbPath))
	}
	if sub == "untrust" {
		c, gone, err := gateway.UntrustPluginForProject(db, project, name, by)
		exitIf(err)
		if !gone {
			fmt.Printf("%s was not trusted in %s — nothing changed\n", name, c.ID)
			return
		}
		fmt.Printf("%s untrusted in %s for every agent — from the next turn\n", name, c.ID)
		return
	}
	t, err := gateway.TrustPluginForProject(db, project, name, by, ws)
	exitIf(err)
	fmt.Printf("%s trusted in %s for every agent — from the next turn\n  fingerprint %s\n"+
		"  a change to any of its code (every file in its folder but skills, the prompt file and Markdown) makes it untrusted again;\n"+
		"  code outside the folder that it runs (a repo its launcher calls) is trusted with it and is not watched\n",
		name, t.ChannelID, t.Fingerprint)
}

// inAgentTurn says this command runs inside an agent's turn or task, from
// the variables the gateway puts in every turn's environment.
func inAgentTurn() bool {
	return os.Getenv("BOMCLAW_AGENT_ID") != "" || os.Getenv("BOMCLAW_TASK_ID") != "" || os.Getenv(approvals.PolicyEnv) != ""
}

// optionalWorkspace is pluginWorkspace for a command that can do without
// one: "" instead of an exit when none is known.
func optionalWorkspace(flagValue, configPath string) string {
	if flagValue != "" {
		return flagValue
	}
	if ws := os.Getenv(plugins.WorkspaceEnv); ws != "" {
		return ws
	}
	if cfg, err := config.Load(configPath); err == nil {
		return cfg.Claude.Workspace
	}
	return ""
}

// pluginWorkspace finds the agent's workspace: the flag, then the variable
// every turn carries, then the config file.
func pluginWorkspace(flagValue, configPath string) string {
	if flagValue != "" {
		return flagValue
	}
	if ws := os.Getenv(plugins.WorkspaceEnv); ws != "" {
		return ws
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		exitIf(fmt.Errorf("%v\nPass --workspace <dir>, or run this from the agent's own directory", err))
	}
	return cfg.Claude.Workspace
}

func updateState(ws string, change func(*plugins.State)) {
	st, err := plugins.LoadState(ws)
	exitIf(err)
	change(&st)
	exitIf(st.Save(ws))
}

func exitIf(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "plugins: %v\n", err)
		os.Exit(1)
	}
}

func pluginList(k *plugins.Kit, asJSON bool) {
	if asJSON {
		b, _ := json.MarshalIndent(k, "", "  ")
		fmt.Println(string(b))
		return
	}
	if len(k.Plugins) == 0 {
		fmt.Println("no plugins or skills — `bomclaw plugins new <name>` starts one")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tKIND\tSCOPE\tSTATUS\tBRINGS / WHY NOT")
	for _, p := range k.Plugins {
		note := brings(p)
		if len(p.Reasons) > 0 && p.Status != plugins.Active {
			note = strings.Join(p.Reasons, "; ")
		} else if p.Untrusted && p.UntrustedReason != "" {
			note = p.UntrustedReason
		} else if p.SourceMismatch != "" {
			note = p.SourceMismatch
		}
		status := string(p.Status)
		if p.Untrusted {
			status += " (untrusted)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", p.Name, p.Kind, p.Scope, status, truncate(note, 90))
	}
	w.Flush()
	for _, e := range k.Errors {
		fmt.Fprintf(os.Stderr, "warning: %s\n", e)
	}
}

// brings summarises a plugin's contributions in one cell.
func brings(p *plugins.Plugin) string {
	var parts []string
	if n := len(p.SkillList); n > 0 {
		parts = append(parts, countOf(n, "skill"))
	}
	if n := len(p.Commands); n > 0 {
		parts = append(parts, countOf(n, "command"))
	}
	if n := len(p.Servers); n > 0 {
		parts = append(parts, countOf(n, "MCP server"))
	}
	if n := len(p.HookList); n > 0 {
		parts = append(parts, countOf(n, "hook"))
	}
	if p.PromptText != "" {
		parts = append(parts, "prompt")
	}
	if len(parts) == 0 {
		return oneLine(p.Description)
	}
	return strings.Join(parts, ", ")
}

func countOf(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func pluginShow(k *plugins.Kit, name string, asJSON bool) {
	p := k.Find(name)
	if p == nil {
		exitIf(fmt.Errorf("no plugin or skill named %q here", name))
	}
	if asJSON {
		b, _ := json.MarshalIndent(p, "", "  ")
		fmt.Println(string(b))
		return
	}
	fmt.Printf("%s  %s · %s · %s", p.Name, p.Kind, p.Scope, p.Status)
	if p.Version != "" {
		fmt.Printf(" · v%s", p.Version)
	}
	fmt.Printf("\n%s\n%s\n", p.Dir, orDash(p.Description))
	for _, r := range p.Reasons {
		fmt.Printf("  ! %s\n", r)
	}
	if p.SourceMismatch != "" {
		fmt.Printf("  ! %s\n", p.SourceMismatch)
	}
	switch {
	case p.Untrusted && p.UntrustedReason != "" && !p.TrustStale:
		// Its code could not be read, so trusting it would fail the same way.
		fmt.Printf("  ! %s\n    make the plugin's folder readable (%s), then `bomclaw plugins trust %s --project %s`\n",
			p.UntrustedReason, p.Dir, p.Name, p.TrustProject)
	case p.Untrusted && p.UntrustedReason != "":
		fmt.Printf("  ! %s: `bomclaw plugins trust %s --project %s` (owner/admin, in their own terminal)\n"+
			"    until then its commands, env and MCP servers are off for every agent in %s\n",
			p.UntrustedReason, p.Name, p.TrustProject, p.TrustProject)
	case p.Untrusted && p.TrustProject != "":
		fmt.Printf("  ! %s plugin: its commands, env and MCP servers are off until %s trusts it: `bomclaw plugins trust %s --project %s` (owner/admin, in their own terminal)\n", p.Scope, p.TrustProject, p.Name, p.TrustProject)
	case p.Untrusted:
		fmt.Printf("  ! %s plugin: its commands, env and MCP servers are off until `bomclaw plugins trust %s`\n", p.Scope, p.Name)
	case p.TrustedBy == plugins.TrustedByProject:
		fmt.Printf("  trusted by %s for every agent (%s)\n", p.TrustProject, p.Fingerprint)
	case p.TrustedBy == plugins.TrustedByAgent:
		fmt.Printf("  trusted by this agent (its own list, by name)\n")
	}
	section := func(title string, lines []string) {
		if len(lines) > 0 {
			fmt.Printf("\n%s:\n  %s\n", title, strings.Join(lines, "\n  "))
		}
	}
	var sk []string
	for _, s := range p.SkillList {
		sk = append(sk, s.Name+" — "+s.Path)
	}
	section("skills", sk)
	section("commands", p.Commands)
	var srv []string
	for _, n := range sortedNames(p.Servers) {
		s := p.Servers[n]
		if s.URL != "" {
			srv = append(srv, n+" → "+s.URL)
		} else {
			srv = append(srv, n+" → "+strings.Join(append([]string{s.Command}, s.Args...), " "))
		}
	}
	section("mcp", srv)
	var hk []string
	for _, h := range p.HookList {
		m := h.Match
		if m == "" {
			m = "every tool"
		}
		line := fmt.Sprintf("%s on %s → %s (%ds", h.Event, m, h.Run, h.Timeout)
		if h.FailClosed {
			line += ", fail-closed"
		}
		hk = append(hk, line+")")
	}
	section("hooks", hk)
	section("provides", p.Provides)
	section("injects", append(append([]string{}, p.Inject.Required...), optionalNames(p.Inject.Optional)...))
	if p.PromptText != "" {
		fmt.Printf("\nprompt:\n  %s\n", strings.ReplaceAll(p.PromptText, "\n", "\n  "))
	}
	if len(p.Config) > 0 {
		fmt.Println()
		pluginConfig(k, name)
	}
}

func pluginConfig(k *plugins.Kit, name string) {
	p := k.Find(name)
	if p == nil {
		exitIf(fmt.Errorf("no plugin named %q here", name))
	}
	if len(p.Config) == 0 {
		fmt.Printf("%s has no settings\n", name)
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SETTING\tVALUE\tENV\tABOUT")
	for _, key := range sortedNames(p.Config) {
		f := p.Config[key]
		v, set := p.Values[key]
		switch {
		case !set && f.Required:
			v = "(required, unset)"
		case !set:
			v = "-"
		case f.Secret:
			v = "(set, secret)"
		}
		about := f.Description
		if len(f.Enum) > 0 {
			about = strings.TrimSpace(about + " one of " + strings.Join(f.Enum, "|"))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", key, v, plugins.ConfigEnvName(p.Name, key), about)
	}
	w.Flush()
}

func optionalNames(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s + " (optional)"
	}
	return out
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func reportInstall(inst *plugins.Installed, verb string) {
	at := inst.Source.URL
	if inst.Source.Commit != "" {
		at += " @ " + inst.Source.Commit[:min(12, len(inst.Source.Commit))]
	}
	fmt.Printf("%s %s from %s\n  %s\n", verb, inst.Name, at, inst.Dir)
	for _, s := range inst.Skipped {
		fmt.Printf("  skipped %s (symlinks and special files are never installed)\n", s)
	}
	if inst.Trusted {
		fmt.Println("  trusted: its commands, env and MCP servers run from the next turn")
	} else {
		fmt.Printf("  NOT trusted: skills and prompt apply now; read it, then `bomclaw plugins trust %s`\n", inst.Name)
	}
}

// projectFolder turns what a person calls a project — a channel id, a room's
// name, or a folder — into the folder a turn in it runs in, which is what a
// pin is checked against.
func projectFolder(dbPath, ref string) (string, error) {
	if st, err := os.Stat(ref); err == nil && st.IsDir() {
		return filepath.Abs(ref)
	}
	db, err := coord.Open(dbPath)
	if err != nil {
		return "", err
	}
	defer db.Close()
	for _, id := range []string{ref, "ch_" + strings.TrimPrefix(ref, "#")} {
		if c, err := db.GetChannel(id); err == nil {
			if c.Workspace == "" {
				return "", fmt.Errorf("%s has no project folder — a plugin can only be pinned to a room that is a project", c.ID)
			}
			return c.Workspace, nil
		}
	}
	return "", fmt.Errorf("%q is neither a folder nor a channel", ref)
}
