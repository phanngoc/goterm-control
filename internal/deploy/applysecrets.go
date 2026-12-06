package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/connectors"
)

// SecretApplier changes a running app's server-side variables without a
// build: Fly's `secrets import` (which restarts the machines with them) and
// Wrangler's `secret bulk` (which a Worker picks up on its next request).
// Vercel bakes a deployment's environment into it, so it is not one.
type SecretApplier interface {
	ApplySecrets(ctx context.Context, r Resolved, vars []connectors.Var, log io.Writer) error
}

// ApplySecrets sets the Worker's secrets.
func (d *Cloudflare) ApplySecrets(ctx context.Context, r Resolved, vars []connectors.Var, log io.Writer) error {
	run := d.Run
	if run == nil {
		run = ExecRunner
	}
	creds := Creds{}
	if d.Client != nil {
		creds = d.Client.Creds
	}
	if !creds.OK() {
		return ErrNoCreds
	}
	if r.MainPath == "" {
		return fmt.Errorf("%s is a static site: it has no Worker to hold variables — publish instead", r.Name)
	}
	tmp, err := os.MkdirTemp("", "bomclaw-secrets-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	m := map[string]string{}
	for _, v := range vars {
		m[v.Name] = v.Value
	}
	b, _ := json.Marshal(m)
	path := filepath.Join(tmp, "secrets.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(log, "▸ secrets: %d value(s) → Worker %s (no rebuild)\n", len(m), r.Name)
	env := []string{"CLOUDFLARE_API_TOKEN=" + creds.Token, "CLOUDFLARE_ACCOUNT_ID=" + creds.AccountID}
	args := append(append([]string{}, Wrangler[1:]...), "secret", "bulk", path, "--name", r.Name)
	if err := run(ctx, tmp, env, log, Wrangler[0], args...); err != nil {
		return fmt.Errorf("wrangler secret bulk: %w", err)
	}
	return nil
}

// ApplySecrets imports the app's secrets; Fly restarts its machines with them.
func (f *Fly) ApplySecrets(ctx context.Context, r Resolved, vars []connectors.Var, log io.Writer) error {
	if ok, hint := f.Connected(); !ok {
		return fmt.Errorf("%s", hint)
	}
	bin, err := f.flyctl()
	if err != nil {
		return err
	}
	var lines strings.Builder
	for _, v := range vars {
		if strings.ContainsAny(v.Value, "\r\n") {
			return fmt.Errorf("%s spans lines; flyctl secrets import cannot take it", v.Name)
		}
		fmt.Fprintf(&lines, "%s=%s\n", v.Name, v.Value)
	}
	tmp, err := os.MkdirTemp("", "bomclaw-secrets-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "secrets.env")
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(log, "▸ secrets: %d value(s) → app %s (machines restart, no rebuild)\n", len(vars), r.Name)
	run := f.Run
	if run == nil {
		run = ExecRunner
	}
	return run(ctx, tmp, []string{"FLY_API_TOKEN=" + f.Token}, log, "sh", "-c", `exec "$0" secrets import -a "$1" < "$2"`, bin, r.Name, path)
}
