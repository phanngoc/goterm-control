package deploy

import (
	"context"

	"github.com/ngocp/goterm-control/internal/connectors"
)

// Isolation is how a customer workspace's project is published by BomClaw
// on BomClaw's own cloud account (decided 2026-12-05):
//
//   - the project's own commands (install, build) run in the workspace's
//     sandbox, with no credential in reach — Build is that runner;
//   - the upload (wrangler) runs on the host, but in a clean folder holding
//     only the generated config, so nothing from the project (a planted
//     node_modules/.bin/wrangler, a git hook) runs next to the token;
//   - the Worker gets a workspace prefix and no custom domain on BomClaw's
//     zones; it is served on workers.dev;
//   - connector values are not built in or sent as Worker secrets: the app
//     gets BOMCLAW_APP_KEY and BOMCLAW_GATEWAY_URL (WorkerEnv) and calls the
//     connector gateway. Only values marked public (a publishable key) are
//     built into the frontend (Vars).
type Isolation struct {
	Build      Runner
	NamePrefix string
	Vars       func(projectDir string) []connectors.Var
	WorkerEnv  map[string]string
}

type isolationKey struct{}

// WithIsolation marks a publish as a customer's.
func WithIsolation(ctx context.Context, iso *Isolation) context.Context {
	return context.WithValue(ctx, isolationKey{}, iso)
}

// IsolationFrom is the publish's isolation, nil for the operator's own.
func IsolationFrom(ctx context.Context) *Isolation {
	iso, _ := ctx.Value(isolationKey{}).(*Isolation)
	return iso
}

// Connections is what an operator (w_default) project's publish gets from
// its bound connections (coord v37, docs/connections.md): public fields
// for the build, then the app key and gateway address — and, for a
// connection an admin set to delivery=env, its raw values — as secrets of
// the running app. A customer's publish carries the same in Isolation.
type Connections struct {
	Vars []connectors.Var
}

type connectionsKey struct{}

// WithConnections adds a publish's connection values.
func WithConnections(ctx context.Context, c *Connections) context.Context {
	return context.WithValue(ctx, connectionsKey{}, c)
}

// ConnectionsFrom is the publish's connection values, nil when none.
func ConnectionsFrom(ctx context.Context) *Connections {
	c, _ := ctx.Value(connectionsKey{}).(*Connections)
	return c
}
