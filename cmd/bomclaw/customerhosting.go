package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/sandbox"
	"github.com/ngocp/goterm-control/internal/secrets"
	"github.com/ngocp/goterm-control/internal/vault"
)

// Customer hosting and the connector gateway, as both the gateway and the
// dashboard process build them (docs/connectors.md, docs/sandbox.md).

// newConnectGateway is the connector gateway over this machine's vault, with
// BomClaw's own accounts read from secrets.yaml then the environment.
func newConnectGateway(cfg *config.Config, db *coord.DB) (*connectgw.Gateway, error) {
	if db == nil {
		return nil, errors.New("no shared database")
	}
	v, err := vault.Beside(db.Path())
	if err != nil {
		return nil, err
	}
	store := secrets.New(secrets.PathBeside(db.Path()))
	operator := func(env string) string {
		if s := store.Lookup(env); s != "" {
			return s
		}
		return os.Getenv(env)
	}
	return connectgw.New(db, v, operator, cfg.Sandbox.Root), nil
}

// publicOrigin is the address published apps and links use.
func publicOrigin(db *coord.DB) string {
	if db != nil {
		if o := connectors.Origin(secrets.PathBeside(db.Path())); o != "" {
			return strings.TrimRight(o, "/")
		}
	}
	return "https://bot.bomclaw.org"
}

// BuildCreditsPerMinute is a publish build's sandbox time.
const BuildCreditsPerMinute = coord.SandboxCreditsPerMinute

// customerIsolation marks a customer workspace's publish (EnvManager.Isolate):
// build in its sandbox, charge the build's minutes, host on BomClaw's
// Cloudflare under a workspace prefix, connectors through the gateway with a
// fresh app key.
func customerIsolation(db *coord.DB, sb *sandbox.Manager, gw *connectgw.Gateway, origin string) func(context.Context, *coord.Channel) (context.Context, error) {
	return func(ctx context.Context, c *coord.Channel) (context.Context, error) {
		set, err := resolveConnections(db, gw, c, coord.EnvProd)
		if err != nil {
			return nil, err
		}
		if coord.Trusted(c.WorkspaceID) {
			// The operator's projects: built on the host as before, their
			// connectors from bound connections, not secrets.yaml.
			if len(set.declared) == 0 {
				return ctx, nil
			}
			key, err := db.IssueAppKey(c.WorkspaceID, c.ID, coord.EnvProd)
			if err != nil {
				return nil, err
			}
			vars := append([]connectors.Var(nil), set.public...)
			for k, v := range set.workerEnv(key, origin) {
				vars = append(vars, connectors.Var{Name: k, Value: v})
			}
			set.logReveal(db, c, "publish PROD")
			return deploy.WithConnections(ctx, &deploy.Connections{Vars: vars}), nil
		}
		if sb == nil {
			return nil, errors.New("publishing a customer workspace's project needs the sandbox (sandbox.enabled) on the machine that builds")
		}
		if err := db.CheckCredits(c.WorkspaceID, 5); err != nil {
			return nil, err
		}
		key, err := db.IssueAppKey(c.WorkspaceID, c.ID, coord.EnvProd)
		if err != nil {
			return nil, err
		}
		set.logReveal(db, c, "publish PROD")
		scope := egress.Scope{Workspace: c.WorkspaceID, Channel: c.ID}
		build := func(ctx context.Context, dir string, env []string, out io.Writer, name string, args ...string) error {
			// Only what a build needs: never the process's own environment,
			// which carries BomClaw's tokens.
			benv := append([]string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "CI=1"}, env...)
			p, err := sb.Command(scope, dir, benv, name, args...)
			if err != nil {
				return err
			}
			defer p.Close()
			start := time.Now()
			cmd := exec.CommandContext(ctx, p.Path, p.Args[1:]...)
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = p.Dir, p.Env, out, out
			runErr := cmd.Run()
			credits := math.Max(0.1, time.Since(start).Minutes()*BuildCreditsPerMinute)
			if err := db.Charge(c.WorkspaceID, coord.CreditBuild, credits, 0, c.ID, "", "build "+filepath.Base(dir)); err != nil {
				log.Printf("hosting: charge build %s: %v", c.ID, err)
			}
			return runErr
		}
		iso := &deploy.Isolation{
			Build:      build,
			NamePrefix: workerPrefix(c.WorkspaceID),
			Vars:       func(string) []connectors.Var { return set.public },
			WorkerEnv:  set.workerEnv(key, origin),
		}
		return deploy.WithIsolation(ctx, iso), nil
	}
}

// workerPrefix keeps two workspaces' "website" projects apart on BomClaw's
// account: "ws-<first 8 of the workspace id>-".
func workerPrefix(ws string) string {
	clean := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return -1
	}, strings.TrimPrefix(ws, "w_"))
	if len(clean) > 8 {
		clean = clean[:8]
	}
	return fmt.Sprintf("ws-%s-", clean)
}

// connectionSet is what a project's app gets from its connections in one
// environment (coord v37, docs/connections.md).
type connectionSet struct {
	declared []string          // connectors the project uses (bomclaw.json or a binding)
	public   []connectors.Var  // fields marked public: built into the frontend
	env      map[string]string // raw values of delivery=env connections
	revealed []*coord.Connection
}

// workerEnv is what the running app holds: its app key and the gateway's
// address, plus any delivery=env values.
func (s *connectionSet) workerEnv(key, origin string) map[string]string {
	out := map[string]string{"BOMCLAW_APP_KEY": key, "BOMCLAW_GATEWAY_URL": origin + "/gw"}
	for k, v := range s.env {
		out[k] = v
	}
	return out
}

func (s *connectionSet) logReveal(db *coord.DB, c *coord.Channel, what string) {
	for _, conn := range s.revealed {
		_ = db.LogConnectionEvent(coord.ConnectionEvent{WorkspaceID: conn.WorkspaceID, ConnectionID: conn.ID, Connector: conn.Connector,
			Action: "reveal_env", ActorKind: "system", Project: c.ID, Detail: what})
	}
}

// previewConnections is what a project's dev server gets: the preview
// binding of each connector it uses, through the gateway on this machine
// (dashURL) with a preview app key.
func previewConnections(db *coord.DB, gw *connectgw.Gateway, dashURL string) func(string, bool) ([]connectors.Var, string) {
	return func(channelID string, issueKey bool) ([]connectors.Var, string) {
		c, err := db.GetChannel(channelID)
		if err != nil {
			return nil, ""
		}
		set, err := resolveConnections(db, gw, c, coord.EnvPreview)
		if err != nil {
			return nil, "connections: " + err.Error()
		}
		if len(set.declared) == 0 {
			return nil, ""
		}
		vars := append([]connectors.Var(nil), set.public...)
		key := ""
		if issueKey {
			if key, err = db.IssueAppKey(c.WorkspaceID, c.ID, coord.EnvPreview); err != nil {
				return nil, "connections: " + err.Error()
			}
			set.logReveal(db, c, "preview")
		}
		for k, v := range set.workerEnv(key, dashURL) {
			if k == "BOMCLAW_APP_KEY" && key == "" {
				continue
			}
			vars = append(vars, connectors.Var{Name: k, Value: v})
		}
		return vars, "connections (preview): " + strings.Join(set.declared, " ")
	}
}

// declaredConnectors are the connectors a project uses: those its
// bomclaw.json enables and those it has a binding for, BomClaw's managed
// ones left out (they need no connection).
func declaredConnectors(db *coord.DB, c *coord.Channel) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if !seen[id] && !isManaged(id) {
			seen[id] = true
			out = append(out, id)
		}
	}
	if c.Workspace != "" {
		if ids, err := connectors.Enabled(c.Workspace); err == nil {
			for _, id := range ids {
				add(id)
			}
		}
	}
	for _, id := range db.ProjectConnectors(c.ID) {
		add(id)
	}
	return out
}

// resolveConnections resolves every connector a project uses in env. A
// connector with no connection the project may use fails the publish: an
// app that ships without its payment key is worse than one that waits.
func resolveConnections(db *coord.DB, gw *connectgw.Gateway, c *coord.Channel, env string) (*connectionSet, error) {
	set := &connectionSet{declared: declaredConnectors(db, c), env: map[string]string{}}
	if len(set.declared) == 0 {
		return set, nil
	}
	if gw == nil {
		return nil, errors.New("this project uses connectors and the connector gateway is not running here")
	}
	ws := c.WorkspaceID
	if ws == "" {
		ws = coord.DefaultWorkspaceID
	}
	scope := coord.Scope{Workspace: ws, Channel: c.ID, Via: "app", Env: env}
	var missing []string
	for _, id := range set.declared {
		cn, ok := connectors.ByID(id)
		if !ok {
			continue
		}
		conn, err := db.ResolveConnection(scope, id)
		if err != nil {
			missing = append(missing, id)
			continue
		}
		vals, err := gw.Vault.Get(conn.ID)
		if err != nil {
			missing = append(missing, id+" (no stored value)")
			continue
		}
		for _, f := range cn.Envs() {
			v := vals[f.Env]
			if v == "" {
				continue
			}
			if f.Public {
				set.public = append(set.public, connectors.Var{Name: f.Env, Value: v, Public: true, Connector: id})
			} else if conn.Delivery == coord.DeliveryEnv {
				set.env[f.Env] = v
			}
		}
		if conn.Delivery == coord.DeliveryEnv {
			set.revealed = append(set.revealed, conn)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s: no connection for %s — bind one (connection_bind env=%s, or the Connections page) or stop using it",
			env, strings.Join(missing, ", "), env)
	}
	return set, nil
}

// appGateway serves /gw/<connector>/… to published apps: the app's server
// code sends its BOMCLAW_APP_KEY; the gateway knows the project and
// workspace from it. Only connectors the project enabled (and BomClaw's own)
// are reachable, and never a personal account. A request from a browser is
// refused: the key belongs in server code.
func appGateway(db *coord.DB, gw *connectgw.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-Fetch-Mode") != "" || r.Header.Get("Origin") != "" {
			http.Error(w, `{"error":"call the gateway from your app's server code, never from the browser — the app key must stay secret"}`, http.StatusForbidden)
			return
		}
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		sc, err := db.AppKeyScope(key)
		if err != nil {
			http.Error(w, `{"error":"app key not valid"}`, http.StatusUnauthorized)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/gw/")
		ref, after, _ := strings.Cut(rest, "/")
		if ref == "c" {
			ref, _, _ = strings.Cut(after, "/")
		}
		if ref != "" && !isManaged(ref) {
			c, err := db.GetChannel(sc.Channel)
			if err != nil {
				http.Error(w, `{"error":"project gone"}`, http.StatusGone)
				return
			}
			// The connector a ref names: itself, or a connection's.
			connector := ref
			if conn, err := db.ConnectionByName(sc.Workspace, ref); err == nil {
				connector = conn.Connector
			}
			ok := false
			for _, id := range declaredConnectors(db, c) {
				ok = ok || id == connector
			}
			if !ok {
				http.Error(w, fmt.Sprintf(`{"error":"%s is not used by this project (connection_bind)"}`, connector), http.StatusForbidden)
				return
			}
		}
		gw.Serve(w, r, *sc, rest)
	}
}

func isManaged(id string) bool {
	for _, m := range connectgw.Managed() {
		if m == id {
			return true
		}
	}
	return false
}

// connectHousekeeping prunes the connector log once a day.
func connectHousekeeping(ctx context.Context, db *coord.DB) {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		if err := db.PruneConnectorRequests(); err != nil {
			log.Printf("connectgw: prune: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
