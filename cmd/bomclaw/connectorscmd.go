package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
)

// `bomclaw connections` (alias `connectors`): a workspace's named
// connections from the shell (coord v37, docs/connections.md). The same
// store and rules as the Connections page; values go in (on stdin or as
// KEY=VALUE) and are never printed. Connections are the only path now:
// secrets.yaml no longer feeds a project's connectors, and there is no
// `exec` with raw keys — code calls the connector gateway.

func runConnectors(args []string) {
	if len(args) == 0 {
		connectorsUsage()
		os.Exit(1)
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("connections "+cmd, flag.ExitOnError)
	dbPath := dbFlag(fs)
	ws := fs.String("workspace", coord.DefaultWorkspaceID, "workspace id")
	project := fs.String("project", "", "project room (ch_<name>)")
	env := fs.String("env", coord.EnvAll, "binding environment: all | preview | prod")
	name := fs.String("name", "", "create: the connection's name (default: suggested, e.g. stripe-live)")
	stdin := fs.Bool("stdin", false, "read KEY=VALUE lines from stdin (keeps values out of the command line)")
	pos, _ := parseAll(fs, rest)
	db, err := coord.Open(*dbPath)
	if err != nil {
		sfail("connections: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	need := func(n int, usage string) {
		if len(pos) < n {
			sfail("usage: bomclaw connections %s", usage)
		}
	}
	gw := func() *connectgw.Gateway {
		g, err := localConnectGateway(db)
		if err != nil {
			sfail("vault: %v", err)
		}
		return g
	}
	byName := func(n string) *coord.Connection {
		c, err := db.ConnectionByName(*ws, n)
		if err != nil {
			sfail("no connection %q in %s (bomclaw connections list)", n, *ws)
		}
		return c
	}
	values := func(pairs []string) map[string]string {
		if *stdin {
			pairs = append(pairs, readPairs(os.Stdin)...)
		}
		out := map[string]string{}
		for _, p := range pairs {
			k, v, ok := strings.Cut(p, "=")
			if !ok || strings.TrimSpace(v) == "" {
				sfail("%q is not KEY=VALUE", redact(p))
			}
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
		return out
	}
	event := func(c *coord.Connection, action, proj, detail string) {
		e := coord.ConnectionEvent{WorkspaceID: *ws, Action: action, Actor: "cli", ActorKind: "person", Project: proj, Detail: detail}
		if c != nil {
			e.ConnectionID, e.Connector = c.ID, c.Connector
		}
		_ = db.LogConnectionEvent(e)
	}

	switch cmd {
	case "list", "ls", "status":
		sc := coord.Scope{Workspace: *ws, Via: "turn", Env: coord.EnvPreview}
		raw, _ := json.Marshal(map[string]string{"project": *project})
		out, err := listConnections(db, sc, raw, connectionsLink(publicOrigin(db)))
		if err != nil {
			sfail("%v", err)
		}
		fmt.Println(out)
	case "catalog":
		var ids []string
		for _, c := range connectors.All() {
			if !c.Hidden && connectgw.Callable(c.ID) {
				ids = append(ids, fmt.Sprintf("%-16s %s", c.ID, c.Short))
			}
		}
		sort.Strings(ids)
		fmt.Println(strings.Join(ids, "\n"))
	case "guide", "how":
		need(1, "guide <name|connector>")
		fmt.Println(connectionGuide(db, coord.Scope{Workspace: *ws}, pos[0]))
	case "create", "connect", "add":
		need(1, "create <connector> [KEY=VALUE …] [--stdin] [--name n] [--project ch_x]")
		cn, ok := connectors.ByID(pos[0])
		// The workspace's own Google OAuth client is a connection too (as on
		// the Connections page), though nothing calls it through the gateway.
		ownClient := ok && cn.ID == connectgw.GoogleOAuthConnector
		if !ok || (!connectgw.Callable(cn.ID) && !ownClient) {
			sfail("connector %q cannot be connected (bomclaw connections catalog)", pos[0])
		}
		if ownClient && *project != "" {
			sfail("google-oauth is the client people sign in to Google with: no project binds or calls it")
		}
		vals := values(pos[1:])
		for _, f := range cn.Envs() {
			if f.Required && !f.Managed && vals[f.Env] == "" {
				sfail("%s (%s) is required", f.Env, f.Label)
			}
		}
		kind := coord.ConnWorkspace
		if connectgw.Personal(cn.ID) {
			kind = coord.ConnPersonal
		}
		share := coord.ShareWorkspace
		if ownClient {
			// Only the gateway reads it, to sign people in (connections.go does the same).
			share = coord.SharePrivate
		}
		g := gw()
		c, err := db.CreateConnection(coord.Connection{WorkspaceID: *ws, Connector: cn.ID, Kind: kind, Owner: ownerFor(*ws, kind),
			Share: share, Name: strings.ToLower(*name), CreatedBy: "cli"})
		if err != nil {
			sfail("%v", err)
		}
		if err := g.Vault.Put(c.ID, vals); err != nil {
			_ = db.DeleteConnection(c.ID)
			sfail("vault: %v", err)
		}
		event(c, "create", "", c.Name)
		db.CloseRequestsFor(*ws, c.Connector, c.ID)
		hint, verr := g.Verify(ctx, c)
		if *name == "" && verr == nil {
			if want := db.SuggestConnectionName(*ws, c.Connector, hint); !strings.HasPrefix(c.Name, strings.TrimRight(want, "0123456789-")) && db.RenameConnection(c.ID, want) == nil {
				c.Name = want
			}
		}
		fmt.Printf("created %s (%s)", c.Name, c.Connector)
		if verr != nil {
			fmt.Printf(" — check failed: %v", verr)
		} else {
			fmt.Printf(" — %s", hint)
		}
		fmt.Println()
		if *project != "" {
			bindCLI(db, *ws, *project, *env, c, event)
		}
	case "rotate":
		need(1, "rotate <name> [KEY=VALUE …] [--stdin]")
		c := byName(pos[0])
		g := gw()
		old, _ := g.Vault.Get(c.ID)
		for k, v := range values(pos[1:]) {
			old[k] = v
		}
		if err := g.Vault.Put(c.ID, old); err != nil {
			sfail("vault: %v", err)
		}
		_ = db.MarkConnectionRotated(c.ID)
		event(c, "rotate", "", "")
		hint, err := g.Verify(ctx, c)
		if err != nil {
			sfail("rotated %s, but the check failed: %v", c.Name, err)
		}
		fmt.Printf("rotated %s — %s\n", c.Name, hint)
	case "rename":
		need(2, "rename <name> <new-name>")
		c := byName(pos[0])
		if _, ok := connectors.ByID(pos[1]); ok {
			sfail("%q is a connector's id — pick another name", pos[1])
		}
		if err := db.RenameConnection(c.ID, pos[1]); err != nil {
			sfail("%v", err)
		}
		event(c, "rename", "", c.Name+" → "+pos[1])
		fmt.Printf("%s → %s\n", c.Name, pos[1])
	case "default":
		need(1, "default <name>")
		c := byName(pos[0])
		if err := db.SetConnectionDefault(c.ID); err != nil {
			sfail("%v", err)
		}
		event(c, "default", "", "")
		fmt.Printf("%s is %s's default\n", c.Name, c.Connector)
	case "bind":
		need(1, "bind <name> --project ch_x [--env all|preview|prod]")
		bindCLI(db, *ws, *project, *env, byName(pos[0]), event)
	case "unbind":
		need(1, "unbind <connector> --project ch_x [--env all|preview|prod]")
		ch, err := db.ScopeChannel(coord.Scope{Workspace: *ws}, *project)
		if err != nil {
			sfail("%v", err)
		}
		if err := db.UnbindConnection(ch.ID, *env, pos[0]); err != nil {
			sfail("%v", err)
		}
		event(&coord.Connection{Connector: pos[0]}, "unbind", ch.ID, *env)
		fmt.Printf("unbound %s (%s) from %s\n", pos[0], *env, ch.ID)
	case "test", "verify", "check":
		need(1, "test <name>")
		c := byName(pos[0])
		hint, err := gw().Verify(ctx, c)
		if err != nil {
			sfail("%s: FAIL — %v", c.Name, err)
		}
		fmt.Printf("%s: OK — %s\n", c.Name, hint)
	case "delete", "rm", "disconnect":
		need(1, "delete <name>")
		c := byName(pos[0])
		if err := gw().Vault.Delete(c.ID); err != nil {
			sfail("vault: %v", err)
		}
		if err := db.DeleteConnection(c.ID); err != nil {
			sfail("%v", err)
		}
		event(c, "delete", "", c.Name)
		fmt.Printf("deleted %s\n", c.Name)
	case "requests":
		rs, err := db.ConnectionRequests(*ws, "open")
		if err != nil {
			sfail("%v", err)
		}
		for _, r := range rs {
			fmt.Printf("#%d %-12s %-16s %s — %s\n", r.ID, r.Connector, r.ChannelID, r.RequestedBy, r.Why)
		}
		if len(rs) == 0 {
			fmt.Println("no open requests")
		}
	case "events", "log":
		ev, err := db.ConnectionEvents(*ws, 50)
		if err != nil {
			sfail("%v", err)
		}
		for _, e := range ev {
			fmt.Printf("%s  %-10s %-12s %-14s %s %s %s\n", e.At.Local().Format("01-02 15:04"), e.Action, e.Connector, e.Actor, e.Project, e.Detail, e.ConnectionID)
		}
	case "exec", "run":
		sfail("connections exec is gone: keys never reach a process. Call the gateway — bomclaw connections guide <name>")
	default:
		connectorsUsage()
		os.Exit(1)
	}
}

// ownerFor is who a CLI-made connection belongs to: a personal one needs an
// owner, and from the shell that is the operator.
func ownerFor(ws, kind string) string {
	if kind == coord.ConnPersonal {
		return coord.OwnerUserID
	}
	return ""
}

func bindCLI(db *coord.DB, ws, project, env string, c *coord.Connection, event func(*coord.Connection, string, string, string)) {
	if project == "" {
		sfail("--project is required")
	}
	ch, err := db.ScopeChannel(coord.Scope{Workspace: ws}, project)
	if err != nil {
		sfail("%v", err)
	}
	if _, err := db.BindConnection(ch.ID, env, c.ID, "cli", "person"); err != nil {
		sfail("%v", err)
	}
	if ch.Workspace != "" {
		_, _ = connectors.SetEnabled(ch.Workspace, c.Connector, true)
	}
	event(c, "bind", ch.ID, env)
	fmt.Printf("bound %s to %s (%s)\n", c.Name, ch.ID, env)
}

func readPairs(r io.Reader) []string {
	var out []string
	b, _ := io.ReadAll(io.LimitReader(r, 1<<20))
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

func connectorsUsage() {
	fmt.Fprintln(os.Stderr, `Usage: bomclaw connections <command> [--workspace w_default]

A workspace's named connections (stripe-live, resend-main…): admins make
them, projects bind them per environment, agents and apps call them through
the connector gateway — a key never reaches a project. Same store as the
Connections page; values are never printed.

  list [--project ch_x]                      connections, who may use them, bindings
  catalog                                    connectors that can be connected
  guide <name|connector>                     how to call it through the gateway
  create <connector> [KEY=VALUE …] [--stdin] [--name n] [--project ch_x --env all]
  rotate <name> [KEY=VALUE …] [--stdin]      replace values (fields left out keep theirs)
  rename <name> <new-name>
  default <name>                             the connector's default in the workspace
  bind <name> --project ch_x [--env all|preview|prod]
  unbind <connector> --project ch_x [--env …]
  test <name>                                ask the provider whether it works
  delete <name>
  requests                                   what agents asked an admin for
  events                                     who did what to which connection`)
}
