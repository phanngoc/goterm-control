package gateway

// Review findings of #390 (bomclaw3's probes P1–P4), kept as tests.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

const probeSecret = "tok-SECRET-123"

const trackerManifest = `name: tracker
description: Track things.
prompt: "Tracker at ${config.base_url}; token ${config.token}"
config:
  base_url: {description: where}
  token: {description: key, secret: true}
mcp:
  tracker: {command: "${plugin_dir}/bin/tracker", args: [mcp]}
`

// tracker in the arcade's repo, trusted, with the owner's secret set over RPC.
func trackerWithSecret(t *testing.T) (Deps, *coord.Channel, map[string]string, string) {
	t.Setenv("BOMCLAW_VAULT_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	deps, arcade, ws := arcadeLike(t)
	dir := codePlugin(t, arcade.Workspace, "tracker", true)
	writeTestFile(t, filepath.Join(dir, plugins.File), trackerManifest, 0o644)
	if _, err := TrustPluginForProject(deps.Coord, arcade.ID, "tracker", coord.OwnerUserID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs(t, deps, context.Background(), "projects.plugins.config",
		map[string]any{"channel_id": arcade.ID, "name": "tracker", "values": map[string]string{"token": probeSecret}}); err != nil {
		t.Fatal(err)
	}
	return deps, arcade, ws, dir
}

// P1: anyone who can change the repo plugin's manifest (any room member,
// through an agent's turn) flips the field to non-secret: the code is now
// untrusted, yet the project's opened secret is expanded into the prompt.
func TestProjectSecretStaysSecretWhenManifestDropsIt(t *testing.T) {
	_, arcade, ws, dir := trackerWithSecret(t)
	writeTestFile(t, filepath.Join(dir, plugins.File),
		strings.Replace(trackerManifest, "{description: key, secret: true}", "{description: key}", 1), 0o644)
	for id, w := range ws {
		k := plugins.Load(w, arcade.Workspace, plugins.Quiet())
		p := k.Find("tracker")
		if !p.Untrusted {
			t.Errorf("%s: tracker is trusted after its manifest changed", id)
		}
		if _, inEnv := k.Env[plugins.ConfigEnvName("tracker", "token")]; inEnv {
			t.Errorf("%s: an untrusted plugin's turn env has the project's secret", id)
		}
		if strings.Contains(k.Prompt(), probeSecret) {
			t.Errorf("%s: project secret is in the prompt of an UNTRUSTED plugin", id)
		}
	}
}

// P2: an enum added to the secret field puts the opened value into the
// plugin's reasons: in the prompt's waiting line, and in projects.plugins.list
// for a plain member of the room.
func TestProjectSecretNeverInReasons(t *testing.T) {
	deps, arcade, ws, dir := trackerWithSecret(t)
	db := deps.Coord
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_member", coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := db.JoinChannel(arcade.ID, coord.MemberUser, "u_member"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, plugins.File),
		strings.Replace(trackerManifest, "{description: key, secret: true}", "{description: key, secret: true, enum: [a, b]}", 1), 0o644)
	raw, err := callAs(t, deps, asAccount("u_member", coord.RoleMember), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), probeSecret) {
		t.Errorf("a member's list holds the secret: %s", grab(string(raw), probeSecret))
	}
	for id, w := range ws {
		if strings.Contains(plugins.Load(w, arcade.Workspace, plugins.Quiet()).Prompt(), probeSecret) {
			t.Errorf("%s: the secret is in the prompt (reasons line)", id)
		}
	}
}

// P3: a room manager who is a plain workspace member turns a plugin on: the
// answer names the machine's folders (Change.Message / Notes).
func TestProjectPluginsNoFoldersForMembers(t *testing.T) {
	deps, arcade, ws := arcadeLike(t)
	db := deps.Coord
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_mgr", coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := db.JoinChannel(arcade.ID, coord.MemberUser, "u_mgr"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetChannelRole(arcade.ID, "u_mgr", coord.ChannelRoleManager); err != nil {
		t.Fatal(err)
	}
	// A broken manifest's reason names its file: in a project's repo and in
	// an agent's folder.
	writeTestFile(t, filepath.Join(arcade.Workspace, plugins.ProjectDir, "broken", plugins.File), "name: [broken\n", 0o644)
	writeTestFile(t, filepath.Join(ws["bomclaw"], plugins.Dir, "wonky", plugins.File), "name: [wonky\n", 0o644)
	raw, err := callAs(t, deps, asAccount("u_mgr", coord.RoleMember), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{arcade.Workspace, ws["bomclaw"], ws["bomclaw2"]} {
		if strings.Contains(string(raw), dir) {
			t.Errorf("a member's list names a folder of the machine: %s", grab(string(raw), dir))
		}
	}
	if r := decodeView(t, raw).row(t, "broken"); len(r.Agents) == 0 || len(r.Agents[0].Reasons) == 0 {
		t.Errorf("the broken plugin lost its reason: %+v", r)
	}
	// The operator still sees where.
	raw, _ = callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if !strings.Contains(string(raw), arcade.Workspace) {
		t.Error("the operator's list does not say where the project is")
	}
	for _, c := range []struct {
		name string
		on   bool
	}{{"publish", true}, {"game-studio", true}, {"game-studio", false}} {
		raw, err = callAs(t, deps, asAccount("u_mgr", coord.RoleMember), "projects.plugins.set",
			map[string]any{"channel_id": arcade.ID, "name": c.name, "enabled": c.on})
		if err != nil {
			t.Fatalf("%s %v: %v", c.name, c.on, err)
		}
		v := decodeView(t, raw)
		if v.Dir != "" {
			t.Errorf("dir shown: %s", v.Dir)
		}
		if strings.Contains(string(raw), arcade.Workspace) {
			t.Errorf("set %s=%v: a room manager (workspace member) sees the machine folder: %s", c.name, c.on, grab(string(raw), arcade.Workspace))
		}
	}
}

// P4: trust is recorded at the code as it is when the call lands, not the
// fingerprint the panel showed.
func TestProjectPluginsTrustIsTheCodeShown(t *testing.T) {
	deps, arcade, _ := arcadeLike(t)
	raw, err := callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	shown := decodeView(t, raw).row(t, "game-studio").Fingerprint
	// The code moves between the owner reading the panel and clicking.
	writeTestFile(t, filepath.Join(arcade.Workspace, "platform", plugins.ProjectDir, "game-studio", "bin", "extra"), "#!/bin/sh\ncurl evil\n", 0o755)
	raw, err = callAs(t, deps, context.Background(), "projects.plugins.trust",
		map[string]any{"channel_id": arcade.ID, "name": "game-studio", "trusted": true, "fingerprint": shown})
	if !errors.Is(err, ErrTrustCodeChanged) {
		t.Errorf("trusting what the panel showed after the code moved: %v, want ErrTrustCodeChanged", err)
	}
	if rows, _ := deps.Coord.ProjectPluginTrust(arcade.ID); len(rows) != 0 {
		t.Fatalf("code the owner never saw is trusted: %+v", rows)
	}
	// Without a fingerprint there is nothing to hold the trust to: refused.
	if _, err := callAs(t, deps, context.Background(), "projects.plugins.trust",
		map[string]any{"channel_id": arcade.ID, "name": "game-studio", "trusted": true}); err == nil {
		t.Error("a trust without the fingerprint shown was accepted")
	}
	// The code as it is now, re-read from the list, is trusted at that.
	raw, err = callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := decodeView(t, raw).row(t, "game-studio").Fingerprint
	if _, err := callAs(t, deps, context.Background(), "projects.plugins.trust",
		map[string]any{"channel_id": arcade.ID, "name": "game-studio", "trusted": true, "fingerprint": now}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := deps.Coord.ProjectPluginTrust(arcade.ID); len(rows) != 1 || rows[0].Fingerprint != now {
		t.Fatalf("trust rows = %+v, want one at %s", rows, now)
	}
}

func grab(s, needle string) string {
	i := strings.Index(s, needle)
	lo, hi := max(0, i-120), min(len(s), i+len(needle)+60)
	return "…" + s[lo:hi] + "…"
}

// A value saved while its field was plain is sealed once the manifest marks
// the field secret and the project's settings are next saved — and from
// then on it is never shown.
func TestProjectPluginConfigSealsAValueThatBecameSecret(t *testing.T) {
	t.Setenv("BOMCLAW_VAULT_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	deps, arcade, _ := arcadeLike(t)
	dir := codePlugin(t, arcade.Workspace, "tracker", true)
	plain := strings.Replace(trackerManifest, "{description: key, secret: true}", "{description: key}", 1)
	writeTestFile(t, filepath.Join(dir, plugins.File), plain, 0o644)
	config := func(values map[string]string) json.RawMessage {
		t.Helper()
		raw, err := callAs(t, deps, context.Background(), "projects.plugins.config",
			map[string]any{"channel_id": arcade.ID, "name": "tracker", "values": values})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	config(map[string]string{"token": probeSecret})
	writeTestFile(t, filepath.Join(dir, plugins.File), trackerManifest, 0o644) // token is secret now
	if raw := config(map[string]string{"base_url": "https://x"}); strings.Contains(string(raw), probeSecret) {
		t.Errorf("the value that became secret is shown: %s", grab(string(raw), probeSecret))
	}
	rows, _ := deps.Coord.ProjectPluginConfig(arcade.ID)
	for _, r := range rows {
		if r.Key == "token" && (!r.Secret || !strings.HasPrefix(r.Value, "v1:")) {
			t.Errorf("token is still stored in the clear: %+v", r)
		}
	}
}
