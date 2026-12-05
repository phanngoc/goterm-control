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
		plan, err := db.WorkspacePlan(c.WorkspaceID)
		if err != nil {
			return nil, err
		}
		if plan.ID == coord.PlanInternal {
			return ctx, nil
		}
		if sb == nil {
			return nil, errors.New("publishing a customer workspace's project needs the sandbox (sandbox.enabled) on the machine that builds")
		}
		if err := db.CheckCredits(c.WorkspaceID, 5); err != nil {
			return nil, err
		}
		key, err := db.IssueAppKey(c.WorkspaceID, c.ID)
		if err != nil {
			return nil, err
		}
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
			Vars:       publicVars(db, gw, c),
			WorkerEnv:  map[string]string{"BOMCLAW_APP_KEY": key, "BOMCLAW_GATEWAY_URL": origin + "/gw"},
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

// publicVars are the values a customer's frontend build may contain: only
// fields marked public (a publishable key) of the connectors the project
// enabled, from connections shared with the project or the workspace.
func publicVars(db *coord.DB, gw *connectgw.Gateway, c *coord.Channel) func(string) []connectors.Var {
	return func(projectDir string) []connectors.Var {
		ids, err := connectors.Enabled(projectDir)
		if err != nil || gw == nil {
			return nil
		}
		scope := coord.Scope{Workspace: c.WorkspaceID, Channel: c.ID, Via: "app"}
		var out []connectors.Var
		for _, id := range ids {
			conn, err := db.UsableConnection(scope, id)
			if err != nil {
				continue
			}
			vals, err := gw.Vault.Get(conn.ID)
			if err != nil {
				continue
			}
			cn, ok := connectors.ByID(id)
			if !ok {
				continue
			}
			for _, f := range cn.Envs() {
				if f.Public && vals[f.Env] != "" {
					out = append(out, connectors.Var{Name: f.Env, Value: vals[f.Env], Public: true, Connector: id})
				}
			}
		}
		return out
	}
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
		connector, _, _ := strings.Cut(rest, "/")
		if !isManaged(connector) {
			c, err := db.GetChannel(sc.Channel)
			if err != nil {
				http.Error(w, `{"error":"project gone"}`, http.StatusGone)
				return
			}
			enabled, _ := connectors.Enabled(c.Workspace)
			ok := false
			for _, id := range enabled {
				ok = ok || id == connector
			}
			if !ok {
				http.Error(w, fmt.Sprintf(`{"error":"%s is not enabled for this project (connector_enable)"}`, connector), http.StatusForbidden)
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
