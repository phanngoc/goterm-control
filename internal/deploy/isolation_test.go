package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/connectors"
)

// A customer's publish: the build goes to the sandbox runner, the Worker is
// named for the workspace, no custom domain, and only public connector
// values reach the build.
func TestAnIsolatedPublishBuildsInTheSandboxAndDropsTheDomain(t *testing.T) {
	r := project(t, `{"build":"npm run build","static":"dist","domain":"evil.bomclaw.org"}`)
	host := &fakeRun{}
	sandboxed := &fakeRun{}
	iso := &Isolation{Build: sandboxed.run, NamePrefix: "ws-acme-",
		Vars: func(string) []connectors.Var {
			return []connectors.Var{{Name: "STRIPE_PUBLISHABLE_KEY", Value: "pk_test_1", Public: true, Connector: "stripe"}}
		},
		WorkerEnv: map[string]string{"BOMCLAW_APP_KEY": "bca_x"}}
	var log bytes.Buffer
	res, err := (&Cloudflare{Run: host.run}).Deploy(WithIsolation(context.Background(), iso), r, Options{DryRun: true}, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	defer os.RemoveAll(filepath.Dir(res.ConfigPath))
	if len(sandboxed.calls) != 1 || sandboxed.calls[0].name != "sh" || len(host.calls) != 0 {
		t.Fatalf("sandboxed %+v host %+v — the build must run in the sandbox only", sandboxed.calls, host.calls)
	}
	if env := strings.Join(sandboxed.calls[0].env, " "); !strings.Contains(env, "pk_test_1") || strings.Contains(env, "sk_") {
		t.Fatalf("build env %s", env)
	}
	raw, _ := os.ReadFile(res.ConfigPath)
	var cfg map[string]any
	_ = json.Unmarshal(raw, &cfg)
	if cfg["name"] != "ws-acme-phim" || strings.Contains(string(raw), "custom_domain") || strings.Contains(string(raw), "evil.bomclaw.org") {
		t.Fatalf("config:\n%s", raw)
	}
}

func TestInstallUsesTheSandboxRunnerWhenIsolated(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte("{}"), 0o644)
	r := Resolved{Spec: Spec{Build: "npm run build"}, WorkDir: dir}
	sandboxed := &fakeRun{}
	if err := Install(WithIsolation(context.Background(), &Isolation{Build: sandboxed.run}), r, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(sandboxed.calls) != 1 {
		t.Fatalf("install calls %+v, want one through the sandbox", sandboxed.calls)
	}
}
