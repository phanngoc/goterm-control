package gateway

import (
	"slices"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// The trust box says what a trust lets run: a manifest's env: is code of its
// own (NODE_OPTIONS=--require …), so the row names it — names only, as a
// value may carry ${config.<secret>}.
func TestProjectPluginRowNamesManifestEnv(t *testing.T) {
	p := &plugins.Plugin{Kind: plugins.KindPlugin, Scope: plugins.ScopeProject,
		EnvVars: map[string]string{"NODE_OPTIONS": "--require /p/boot.js", "API_TOKEN": "sk-secret"}}
	p.Name = "envonly"
	r := newProjectPluginRow(p, &coord.Channel{ID: "ch_x", Workspace: t.TempDir()}, nil, coord.PluginTrust{}, nil)
	if want := []string{"API_TOKEN", "NODE_OPTIONS"}; !slices.Equal(r.Env, want) {
		t.Fatalf("env = %v, want %v", r.Env, want)
	}
	if !r.NeedsTrust {
		t.Fatal("an env-only plugin needs a trust")
	}
}
