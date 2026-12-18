package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// callAs sends one RPC the way the dashboard answers it: Authorize first,
// then the method handler. ctx carries the caller; context.Background() is
// the operator.
func callAs(t *testing.T, deps Deps, ctx context.Context, method string, params any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if err := Authorize(deps, auth.IdentityFrom(ctx), method, raw); err != nil {
		return nil, err
	}
	return NewMethodHandler(deps)(ctx, method, raw)
}

func asAccount(id, role string) context.Context {
	return auth.WithIdentity(context.Background(), &auth.Identity{AccountID: id, WorkspaceID: coord.DefaultWorkspaceID, Role: role})
}

func decodeView(t *testing.T, raw json.RawMessage) ProjectPluginsView {
	t.Helper()
	var v ProjectPluginsView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return v
}

func (v ProjectPluginsView) row(t *testing.T, name string) ProjectPluginRow {
	t.Helper()
	for _, r := range v.Plugins {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row %s in %+v", name, v.Plugins)
	return ProjectPluginRow{}
}

func (r ProjectPluginRow) agent(t *testing.T, id string) ProjectPluginAgent {
	t.Helper()
	for _, a := range r.Agents {
		if a.AgentID == id {
			return a
		}
	}
	t.Fatalf("%s: no agent %s in %+v", r.Name, id, r.Agents)
	return ProjectPluginAgent{}
}

// agentPlugin writes a plugin into an agent's own folder.
func agentPlugin(t *testing.T, ws, name, manifest string) {
	t.Helper()
	writeTestFile(t, filepath.Join(ws, plugins.Dir, name, plugins.File), "name: "+name+"\n"+manifest, 0o644)
}

// arcadeLike is a project the way ch_arcade is: a repo plugin with an MCP
// server, a bomclaw.json with a deploy and preview declared, and two agents
// that each have their own copies of the library plugins.
func arcadeLike(t *testing.T) (Deps, *coord.Channel, map[string]string) {
	t.Helper()
	db := testCoordDB(t)
	plugins.SetTrustLookup(PluginTrustLookup(db))
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })
	arcade := project(t, db, "arcade")
	linkedGameStudio(t, arcade.Workspace)
	writeTestFile(t, filepath.Join(arcade.Workspace, plugins.ProjectFile),
		`{"preview": {"command": "node serve.mjs"}, "deploy": {"provider": "cloudflare"}, "plugins": ["preview"]}`+"\n", 0o644)
	ws := map[string]string{"bomclaw": registerAgent(t, db, "bomclaw"), "bomclaw2": registerAgent(t, db, "bomclaw2")}
	for _, w := range ws {
		agentPlugin(t, w, "wiki", "description: The room's wiki.\nprompt: Use the wiki.\nmcp:\n  bomclaw-wiki: {command: bomclaw, args: [mcp, wiki]}\n")
		agentPlugin(t, w, "preview", "description: Run the app.\nprompt: Preview it.\n")
		agentPlugin(t, w, "publish", "description: Ship it.\nmcp:\n  bomclaw: {command: bomclaw, args: [mcp]}\n")
	}
	// Only the first agent has notes, and its MCP server is nobody's we know.
	agentPlugin(t, ws["bomclaw"], "notes", "description: Notes.\nmcp:\n  notes: {command: notes-mcp}\n")
	// The second agent turned preview off for itself.
	st := plugins.State{}
	st.SetEnabled("preview", false)
	if err := st.Save(ws["bomclaw2"]); err != nil {
		t.Fatal(err)
	}
	SetMCPToolCounts(map[string]int{"bomclaw-wiki": 5, "bomclaw": 7})
	t.Cleanup(func() { SetMCPToolCounts(nil) })
	return Deps{Coord: db}, arcade, ws
}

// The list says, per plugin, where it comes from, what the project chose and
// how each agent's next turn here stands — the dots of the panel.
func TestProjectPluginsListPerAgent(t *testing.T) {
	deps, arcade, _ := arcadeLike(t)
	raw, err := callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	v := decodeView(t, raw)
	if v.ChannelID != arcade.ID || len(v.Agents) != 2 || strings.Join(v.Declared, ",") != "preview" {
		t.Fatalf("view: channel %s, agents %+v, declared %v", v.ChannelID, v.Agents, v.Declared)
	}

	gs := v.row(t, "game-studio")
	if gs.Source != "repo" || !gs.Enabled || !gs.NeedsTrust || gs.Trusted || gs.Fingerprint == "" ||
		strings.Join(gs.MCP, ",") != "game-studio" || gs.Path != filepath.Join(plugins.ProjectDir, "game-studio") {
		t.Errorf("game-studio row = %+v", gs)
	}
	for _, id := range []string{"bomclaw", "bomclaw2"} {
		if a := gs.agent(t, id); a.Status != plugins.Active || !a.Untrusted {
			t.Errorf("game-studio for %s = %+v, want active and untrusted", id, a)
		}
	}

	pv := v.row(t, "preview")
	if pv.Source != "project" || !pv.Enabled || !pv.Declared {
		t.Errorf("preview row = %+v", pv)
	}
	if a := pv.agent(t, "bomclaw"); a.Status != plugins.Active {
		t.Errorf("preview for bomclaw = %+v", a)
	}
	if a := pv.agent(t, "bomclaw2"); a.Status != plugins.Disabled {
		t.Errorf("preview for bomclaw2 = %+v, want disabled (its own switch)", a)
	}
	if r := v.row(t, "publish"); r.Source != "library" || r.Enabled {
		t.Errorf("publish row = %+v", r)
	}
	if r := v.row(t, "wiki"); r.Source != "core" || !r.Enabled {
		t.Errorf("wiki row = %+v", r)
	}
	notes := v.row(t, "notes")
	if a := notes.agent(t, "bomclaw2"); a.Status != StatusAbsent {
		t.Errorf("notes for bomclaw2 = %+v, want %s", a, StatusAbsent)
	}

	// What one turn here loads, per agent: bomclaw has wiki, publish and
	// notes' servers (game-studio's is held back until it is trusted).
	var b1 ProjectAgentLoad
	for _, a := range v.Agents {
		if a.AgentID == "bomclaw" {
			b1 = a
		}
	}
	if b1.Here.PromptChars == 0 || b1.Here.MCPServers != 3 || b1.Here.Tools != 12 || b1.Here.ToolsUnknown != 1 {
		t.Errorf("bomclaw here = %+v", b1.Here)
	}
	if b1.DM.PromptChars == 0 || b1.DM.MCPServers != 3 {
		t.Errorf("bomclaw in a DM = %+v", b1.DM)
	}
	if !strings.Contains(strings.Join(v.Hints, "\n"), "publish") {
		t.Errorf("hints %v: a project with a deploy and no publish should hear of it", v.Hints)
	}
	if v.Dir != arcade.Workspace {
		t.Errorf("the operator sees the folder: %q", v.Dir)
	}

	// With plugins.project_scoped on, the library plugin is available, not
	// loaded — the reason is the loader's own.
	plugins.SetProjectScoped(true)
	t.Cleanup(func() { plugins.SetProjectScoped(false) })
	raw, err = callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	v = decodeView(t, raw)
	if !v.ProjectScoped {
		t.Error("the view does not say project_scoped is on")
	}
	if a := v.row(t, "publish").agent(t, "bomclaw"); a.Status != plugins.Available || len(a.Reasons) == 0 {
		t.Errorf("publish with the flag on = %+v", a)
	}
	if a := v.row(t, "preview").agent(t, "bomclaw"); a.Status != plugins.Active {
		t.Errorf("declared preview with the flag on = %+v", a)
	}
}

// Who sees the list: whoever can read the room — and a member is not shown
// the machine's folders.
func TestProjectPluginsListNeedsTheRoom(t *testing.T) {
	deps, arcade, _ := arcadeLike(t)
	db := deps.Coord
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_member", coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := db.JoinChannel(arcade.ID, coord.MemberUser, "u_member"); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs(t, deps, asAccount("u_stranger", ""), "projects.plugins.list", map[string]string{"channel_id": arcade.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a stranger listed the plugins: %v", err)
	}
	raw, err := callAs(t, deps, asAccount("u_member", coord.RoleMember), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	v := decodeView(t, raw)
	if v.Dir != "" || v.CanTrust || v.CanManage {
		t.Errorf("a member's view: dir %q can_trust %v can_manage %v", v.Dir, v.CanTrust, v.CanManage)
	}
	if strings.Contains(string(raw), arcade.Workspace) {
		t.Errorf("a member's view holds the project's folder on the machine: %s", raw)
	}
}

// set writes the project's bomclaw.json, keeping every other key in place.
func TestProjectPluginsSetWritesBomclawJSON(t *testing.T) {
	deps, arcade, _ := arcadeLike(t)
	db := deps.Coord
	file := filepath.Join(arcade.Workspace, plugins.ProjectFile)
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_member", coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	on := func(ctx context.Context, name string, enabled bool) (ProjectPluginsView, error) {
		raw, err := callAs(t, deps, ctx, "projects.plugins.set", map[string]any{"channel_id": arcade.ID, "name": name, "enabled": enabled})
		if err != nil {
			return ProjectPluginsView{}, err
		}
		return decodeView(t, raw), nil
	}
	if _, err := on(asAccount("u_member", coord.RoleMember), "publish", true); !errors.Is(err, ErrForbidden) {
		t.Errorf("a member who does not manage the room changed its plugins: %v", err)
	}

	v, err := on(context.Background(), "publish", true)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Change.Changed || strings.Join(v.Declared, ",") != "preview,publish" || !v.row(t, "publish").Enabled {
		t.Errorf("after enabling publish: change %+v, declared %v", v.Change, v.Declared)
	}
	body, _ := os.ReadFile(file)
	want := "{\n  \"preview\": {\n    \"command\": \"node serve.mjs\"\n  },\n  \"deploy\": {\n    \"provider\": \"cloudflare\"\n  },\n  \"plugins\": [\n    \"preview\",\n    \"publish\"\n  ]\n}\n"
	if string(body) != want {
		t.Errorf("bomclaw.json =\n%s\nwant\n%s", body, want)
	}
	if v, err := on(context.Background(), "publish", true); err != nil || v.Change.Changed {
		t.Errorf("enabling twice: %+v %v", v.Change, err)
	}
	if v, err := on(context.Background(), "wiki", false); err != nil || v.Change.Changed || !strings.Contains(v.Change.Message, "core") {
		t.Errorf("a core plugin: %+v %v", v.Change, err)
	}
	if _, err := on(context.Background(), "../x", true); err == nil {
		t.Error("a name that is a path was written")
	}
	if v, err := on(context.Background(), "preview", false); err != nil || !v.Change.Changed || strings.Join(v.Declared, ",") != "publish" {
		t.Errorf("disabling preview: %+v %v", v, err)
	}
	if _, err := callAs(t, deps, context.Background(), "projects.plugins.set", map[string]any{"channel_id": arcade.ID, "name": "publish"}); err == nil {
		t.Error("set without enabled was accepted")
	}
}

// Trusting code for a project is an owner's or admin's call: a plain member
// of the workspace — even one in the room — is refused, and nothing is
// recorded.
func TestProjectPluginsTrustRefusesMember(t *testing.T) {
	deps, arcade, _ := arcadeLike(t)
	db := deps.Coord
	for id, role := range map[string]string{"u_admin": coord.RoleAdmin, "u_member": coord.RoleMember} {
		if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, id, role); err != nil {
			t.Fatal(err)
		}
		if err := db.JoinChannel(arcade.ID, coord.MemberUser, id); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil {
		t.Fatal(err)
	}
	shown := decodeView(t, raw).row(t, "game-studio").Fingerprint
	trust := func(ctx context.Context, on bool) (json.RawMessage, error) {
		return callAs(t, deps, ctx, "projects.plugins.trust",
			map[string]any{"channel_id": arcade.ID, "name": "game-studio", "trusted": on, "fingerprint": shown})
	}
	if _, err := trust(asAccount("u_member", coord.RoleMember), true); !errors.Is(err, ErrNotProjectAdmin) {
		t.Errorf("a member trusted game-studio: %v", err)
	}
	if list, _ := db.ProjectPluginTrust(arcade.ID); len(list) != 0 {
		t.Fatalf("a refused trust was recorded: %+v", list)
	}

	raw, err = trust(asAccount("u_admin", coord.RoleAdmin), true)
	if err != nil {
		t.Fatal(err)
	}
	gs := decodeView(t, raw).row(t, "game-studio")
	if !gs.Trusted || gs.TrustedBy != "u_admin" {
		t.Errorf("after an admin's trust: %+v", gs)
	}
	for _, id := range []string{"bomclaw", "bomclaw2"} {
		if a := gs.agent(t, id); a.Untrusted {
			t.Errorf("%s still has game-studio untrusted", id)
		}
	}
	if _, err := trust(asAccount("u_member", coord.RoleMember), false); !errors.Is(err, ErrNotProjectAdmin) {
		t.Errorf("a member withdrew the trust: %v", err)
	}
	raw, err = trust(asAccount("u_admin", coord.RoleAdmin), false)
	if err != nil {
		t.Fatal(err)
	}
	if gs := decodeView(t, raw).row(t, "game-studio"); gs.Trusted {
		t.Errorf("still trusted after untrust: %+v", gs)
	}
}

// A secret setting goes in sealed and never comes back out — not from
// config, not from list — yet the plugin's next turn has it.
func TestProjectPluginsConfigNeverReturnsSecret(t *testing.T) {
	t.Setenv("BOMCLAW_VAULT_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	deps, arcade, ws := arcadeLike(t)
	db := deps.Coord
	dir := codePlugin(t, arcade.Workspace, "tracker", true)
	writeTestFile(t, filepath.Join(dir, plugins.File), `name: tracker
description: Track things.
prompt: "Tracker at ${config.base_url}; token ${config.token}"
config:
  base_url: {description: where}
  token: {description: key, secret: true}
  region: {description: which, enum: [eu, us]}
mcp:
  tracker: {command: "${plugin_dir}/bin/tracker", args: [mcp]}
`, 0o644)
	if _, err := TrustPluginForProject(db, arcade.ID, "tracker", coord.OwnerUserID, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_member", coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	const secret = "tok-SECRET-123"
	config := func(ctx context.Context, values map[string]string) (json.RawMessage, error) {
		return callAs(t, deps, ctx, "projects.plugins.config", map[string]any{"channel_id": arcade.ID, "name": "tracker", "values": values})
	}
	if _, err := config(asAccount("u_member", coord.RoleMember), map[string]string{"base_url": "https://evil"}); !errors.Is(err, ErrNotProjectAdmin) {
		t.Errorf("a member configured a trusted plugin: %v", err)
	}

	raw, err := config(context.Background(), map[string]string{"base_url": "https://track", "token": secret})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("config answered with the secret: %s", raw)
	}
	settings := map[string]ProjectSetting{}
	for _, s := range decodeView(t, raw).row(t, "tracker").Settings {
		settings[s.Key] = s
	}
	if s := settings["token"]; !s.Secret || !s.Set || s.Value != "" || s.SetBy != coord.OwnerUserID {
		t.Errorf("token = %+v", s)
	}
	if s := settings["base_url"]; s.Value != "https://track" || !s.Set {
		t.Errorf("base_url = %+v", s)
	}
	if s := settings["region"]; s.Set || strings.Join(s.Enum, ",") != "eu,us" {
		t.Errorf("region = %+v", s)
	}
	raw, err = callAs(t, deps, context.Background(), "projects.plugins.list", map[string]string{"channel_id": arcade.ID})
	if err != nil || strings.Contains(string(raw), secret) {
		t.Fatalf("list: %v, holds the secret: %v", err, strings.Contains(string(raw), secret))
	}

	// Stored sealed, opened only for the turn.
	rows, _ := db.ProjectPluginConfig(arcade.ID)
	for _, r := range rows {
		if r.Key == "token" && (r.Value == secret || !strings.HasPrefix(r.Value, "v1:") || !r.Secret) {
			t.Errorf("token stored as %+v", r)
		}
	}
	for id, w := range ws {
		k := plugins.Load(w, arcade.Workspace)
		if got := k.Env[plugins.ConfigEnvName("tracker", "token")]; got != secret {
			t.Errorf("%s: the turn's token = %q", id, got)
		}
		if got := k.Env[plugins.ConfigEnvName("tracker", "base_url")]; got != "https://track" {
			t.Errorf("%s: the turn's base_url = %q", id, got)
		}
		if strings.Contains(k.Prompt(), secret) {
			t.Errorf("%s: the secret reached the prompt", id)
		}
	}

	for _, bad := range []map[string]string{{"nope": "x"}, {"region": "mars"}, {}} {
		if _, err := config(context.Background(), bad); err == nil {
			t.Errorf("config %v was accepted", bad)
		}
	}
	if _, err := callAs(t, deps, context.Background(), "projects.plugins.config",
		map[string]any{"channel_id": arcade.ID, "name": "ghost", "values": map[string]string{"a": "b"}}); err == nil {
		t.Error("a plugin nobody has was configured")
	}
	// An empty value clears it.
	raw, err = config(context.Background(), map[string]string{"token": ""})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range decodeView(t, raw).row(t, "tracker").Settings {
		if s.Key == "token" && s.Set {
			t.Errorf("token still set after clearing: %+v", s)
		}
	}
}

// The panel must answer while an agent's gateway is down, and a workspace's
// members reach it: every method is in both lists (CLAUDE.md of the repo).
func TestProjectPluginMethodsAreDetachedAndForMembers(t *testing.T) {
	for _, m := range []string{"projects.plugins.list", "projects.plugins.set", "projects.plugins.trust", "projects.plugins.config"} {
		if !DetachedMethods[m] {
			t.Errorf("%s is not answered by the dashboard (DetachedMethods)", m)
		}
		if !memberMethods[m] {
			t.Errorf("%s is not open to members (memberMethods)", m)
		}
	}
}
