package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/skills"
)

// A project's plugins, for every agent (plans/plugin-theo-du-an.md §4.1):
// the dashboard's Plugins panel of a project.
//
//   - projects.plugins.list   {channel_id}                  what the project has, and each agent's next turn here
//   - projects.plugins.set    {channel_id, name, enabled}   bomclaw.json "plugins"
//   - projects.plugins.trust  {channel_id, name, trusted}   project_plugin_trust (owner/admin)
//   - projects.plugins.config {channel_id, name, values}    project_plugin_config (owner/admin; secrets sealed)
//
// The plugins.* methods are the operator's, by agent. These are by project,
// and open to the workspace's members as far as Authorize and the handlers
// allow: reading the room lists; managing it turns plugins on and off;
// trusting code and setting what it runs with is for the workspace's owners
// and admins, as `bomclaw plugins trust --project` is.
//
// Answered by the dashboard process from the shared database and the
// project's folder — the panel must work while an agent's gateway is down,
// which is when someone asks why a plugin is not there. Every status is the
// one plugins.Load gives that agent in this project, the call a turn makes.

var projectPluginMethods = []string{
	"projects.plugins.list", "projects.plugins.set", "projects.plugins.trust", "projects.plugins.config",
}

func init() {
	for _, m := range projectPluginMethods {
		memberMethods[m] = true
		DetachedMethods[m] = true
	}
}

// StatusAbsent is an agent's status for a plugin it does not have at all.
const StatusAbsent plugins.Status = "absent"

// ProjectPluginsView is a project's Plugins panel.
type ProjectPluginsView struct {
	ChannelID string `json:"channel_id"`
	Project   string `json:"project"`
	// Dir is the project's folder, for the operator only.
	Dir string `json:"dir,omitempty"`
	// ProjectScoped is plugins.project_scoped: on, a turn loads core, the
	// repo's plugins, what bomclaw.json declares and agents' globals; off,
	// every plugin of the agent, and Declared waits for the flag.
	ProjectScoped bool `json:"project_scoped"`
	// Declared is bomclaw.json "plugins", in its order.
	Declared []string `json:"declared"`
	// CanManage: the caller may turn plugins on and off here (the room's
	// managers, the workspace's admins). CanTrust: they may also trust code
	// and change settings (the workspace's owners and admins).
	CanManage bool               `json:"can_manage"`
	CanTrust  bool               `json:"can_trust"`
	Plugins   []ProjectPluginRow `json:"plugins"`
	Agents    []ProjectAgentLoad `json:"agents"`
	// Hints suggest what the project looks like it wants: a deploy and no
	// publish. Suggestions only — nothing is turned on behind anyone's back.
	Hints  []string `json:"hints,omitempty"`
	Errors []string `json:"errors,omitempty"`
	// Change is what a set did; empty for the other methods.
	Change *ProjectPluginChange `json:"change,omitempty"`
}

// ProjectPluginRow is one plugin of the project.
type ProjectPluginRow struct {
	Name        string       `json:"name"`
	Kind        plugins.Kind `json:"kind"`
	Description string       `json:"description,omitempty"`
	Version     string       `json:"version,omitempty"`
	// Source is why it is on this list: core (every turn), repo (the
	// project's repo brings it), project (bomclaw.json declares it) or
	// library (an agent has it; the project could turn it on).
	Source string `json:"source"`
	// Enabled: the project has it — core, its repo's, or declared.
	Enabled  bool `json:"enabled"`
	Declared bool `json:"declared"`
	// Origin is where its code comes from: bundled (ships with bomclaw),
	// agent (an agent wrote or changed it), installed (fetched from a git
	// source, in Install), repo, or missing (declared, on no agent).
	Origin  string          `json:"origin"`
	Install *plugins.Source `json:"install,omitempty"`
	// DeclaredSource is the git source bomclaw.json names for it, "url@ref".
	DeclaredSource string `json:"declared_source,omitempty"`
	// Path is its folder inside the project, for a repo plugin.
	Path string `json:"path,omitempty"`

	Skills   []string `json:"skills,omitempty"`
	Commands []string `json:"commands,omitempty"`
	MCP      []string `json:"mcp,omitempty"`
	Hooks    []string `json:"hooks,omitempty"`
	// Env names what the manifest's env: sets in every turn (NODE_OPTIONS,
	// PATH…): code of its own, so the trust box must say it. Names only —
	// a value may carry ${config.<secret>}.
	Env []string `json:"env,omitempty"`

	// NeedsTrust: its commands, env, MCP servers or hooks run only once the
	// project trusts it. Trusted: it does, at the code it has now.
	NeedsTrust bool      `json:"needs_trust"`
	Trusted    bool      `json:"trusted"`
	TrustedBy  string    `json:"trusted_by,omitempty"`
	TrustedAt  time.Time `json:"trusted_at,omitzero"`
	// Fingerprint is its code as it is now — what a trust would be tied to.
	Fingerprint     string `json:"fingerprint,omitempty"`
	TrustStale      bool   `json:"trust_stale,omitempty"`
	UntrustedReason string `json:"untrusted_reason,omitempty"`

	Settings []ProjectSetting     `json:"settings,omitempty"`
	Agents   []ProjectPluginAgent `json:"agents"`
}

// ProjectPluginAgent is how one agent's next turn in the project has a
// plugin: one dot of the panel, its reasons on hover.
type ProjectPluginAgent struct {
	AgentID   string         `json:"agent_id"`
	Status    plugins.Status `json:"status"`
	Reasons   []string       `json:"reasons,omitempty"`
	Untrusted bool           `json:"untrusted,omitempty"`
}

// ProjectSetting is one field of a plugin's settings, as the project has it.
// A secret's value never leaves the server: only whether it is set.
type ProjectSetting struct {
	Key         string    `json:"key"`
	Description string    `json:"description,omitempty"`
	Required    bool      `json:"required,omitempty"`
	Secret      bool      `json:"secret,omitempty"`
	Enum        []string  `json:"enum,omitempty"`
	Default     string    `json:"default,omitempty"`
	Var         string    `json:"var"` // what the plugin's code reads
	Value       string    `json:"value,omitempty"`
	Set         bool      `json:"set"` // the project holds a value
	SetBy       string    `json:"set_by,omitempty"`
	SetAt       time.Time `json:"set_at,omitzero"`
}

// ProjectAgentLoad is what one turn of an agent loads: here, in this
// project, and in a DM, to compare — the cost of a plugin made visible.
type ProjectAgentLoad struct {
	AgentID string   `json:"agent_id"`
	Online  bool     `json:"online"`
	Here    TurnLoad `json:"here"`
	DM      TurnLoad `json:"dm"`
}

// TurnLoad counts what a turn's kit brings.
type TurnLoad struct {
	Plugins     int `json:"plugins"`      // active
	PromptChars int `json:"prompt_chars"` // the plugins' section of the prompt
	MCPServers  int `json:"mcp_servers"`
	// Tools counts the tools of the MCP servers whose tools are known (the
	// ones bomclaw ships); ToolsUnknown is how many servers that leaves out.
	Tools        int `json:"tools"`
	ToolsUnknown int `json:"tools_unknown"`
}

var mcpToolCounts atomic.Pointer[map[string]int]

// SetMCPToolCounts tells this process how many tools each of bomclaw's own
// MCP servers has, by server name — counted from the servers themselves at
// start (cmd/bomclaw), since asking a server means starting it. nil forgets.
func SetMCPToolCounts(m map[string]int) {
	if m == nil {
		mcpToolCounts.Store(nil)
		return
	}
	mcpToolCounts.Store(&m)
}

// knownTools is the tool count of a kit's server, when it is one of
// bomclaw's own: the name and the bomclaw command both match.
func knownTools(name string, s plugins.MCPServer) (int, bool) {
	m := mcpToolCounts.Load()
	if m == nil || s.URL != "" || strings.TrimSuffix(filepath.Base(s.Command), ".exe") != "bomclaw" {
		return 0, false
	}
	n, ok := (*m)[name]
	return n, ok
}

func turnLoad(k *plugins.Kit) TurnLoad {
	l := TurnLoad{PromptChars: utf8.RuneCountInString(k.Prompt()), MCPServers: len(k.Servers)}
	for _, p := range k.Plugins {
		if p.Status == plugins.Active {
			l.Plugins++
		}
	}
	for name, s := range k.Servers {
		if n, ok := knownTools(name, s); ok {
			l.Tools += n
		} else {
			l.ToolsUnknown++
		}
	}
	return l
}

type projectPluginParams struct {
	ChannelID string            `json:"channel_id"`
	Name      string            `json:"name"`
	Enabled   *bool             `json:"enabled,omitempty"`
	Trusted   *bool             `json:"trusted,omitempty"`
	Values    map[string]string `json:"values,omitempty"`
	// Fingerprint (trust): the code the person was shown, from list. A trust
	// is held to it — code that changed since is refused, not trusted unseen.
	Fingerprint string `json:"fingerprint,omitempty"`
}

func handleProjectPlugins(ctx context.Context, deps Deps, method string, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p projectPluginParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, err := pluginProject(deps.Coord, p.ChannelID)
	if err != nil {
		return nil, err
	}
	agents, err := projectAgents(deps.Coord, c)
	if err != nil {
		return nil, err
	}
	id := auth.IdentityFrom(ctx)
	scrub := pathScrubber(c, agents, id)
	v, err := answerProjectPlugins(deps.Coord, c, agents, id, callerAccount(ctx), method, p)
	if err != nil {
		if scrub != nil {
			return nil, scrubbedError{msg: scrub(err.Error()), err: err}
		}
		return nil, err
	}
	if scrub != nil {
		v.scrub(scrub)
	}
	return json.Marshal(v)
}

func answerProjectPlugins(db *coord.DB, c *coord.Channel, agents []coord.Agent, id *auth.Identity, by, method string,
	p projectPluginParams) (*ProjectPluginsView, error) {
	var change *ProjectPluginChange
	switch method {
	case "projects.plugins.list":
	case "projects.plugins.set":
		if p.Name == "" || p.Enabled == nil {
			return nil, fmt.Errorf("name and enabled are required")
		}
		ch, err := EnablePluginForProject(c.Workspace, c.ID, p.Name, *p.Enabled, agentFolders(agents))
		if err != nil {
			return nil, err
		}
		change = &ch
	case "projects.plugins.trust":
		if p.Name == "" || p.Trusted == nil {
			return nil, fmt.Errorf("name and trusted are required")
		}
		// Who may decide, before any work is done on their behalf.
		if err := canTrustIn(db, c, by); err != nil {
			return nil, err
		}
		var err error
		if *p.Trusted {
			if p.Fingerprint == "" {
				return nil, fmt.Errorf("fingerprint is required: a trust is held to the code the person was shown (projects.plugins.list)")
			}
			_, err = TrustPluginForProjectAt(db, c.ID, p.Name, by, installedHolder(c, p.Name, agents), p.Fingerprint)
		} else {
			_, _, err = UntrustPluginForProject(db, c.ID, p.Name, by)
		}
		if err != nil {
			return nil, err
		}
	case "projects.plugins.config":
		if err := setProjectPluginConfig(db, c, p.Name, p.Values, by, agents); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
	v := projectPluginsView(db, c, agents, id, by)
	v.Change = change
	return &v, nil
}

// scrubbedError is an error retold without the machine's folders, still
// matching what it wraps (errors.Is(err, ErrNotProjectAdmin)).
type scrubbedError struct {
	msg string
	err error
}

func (e scrubbedError) Error() string { return e.msg }
func (e scrubbedError) Unwrap() error { return e.err }

// pathScrubber hides the machine's folders from someone who is not the
// operator: the project's folder is left out of paths inside it (they read
// relative to the project), an agent's folder becomes <agent id>, the home
// folder ~. nil for the operator, who may see where things are.
func pathScrubber(c *coord.Channel, agents []coord.Agent, id *auth.Identity) func(string) string {
	if id == nil || id.PlatformAdmin {
		return nil
	}
	type rep struct{ from, to string }
	var reps []rep
	add := func(dir, label string) {
		if dir == "" {
			return
		}
		forms := []string{filepath.Clean(dir)}
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != forms[0] {
			forms = append(forms, real)
		}
		// Windows: C:\p, followed by \ or / — and C:/p as some tools write it.
		seps := []string{string(filepath.Separator)}
		if filepath.Separator != '/' {
			seps = append(seps, "/")
			for _, d := range forms {
				if s := filepath.ToSlash(d); s != d {
					forms = append(forms, s)
				}
			}
		}
		for _, d := range forms {
			for _, sep := range seps {
				if label == "" {
					reps = append(reps, rep{d + sep, ""})
				} else {
					reps = append(reps, rep{d + sep, label + sep})
				}
			}
			if label == "" {
				reps = append(reps, rep{d, "."})
			} else {
				reps = append(reps, rep{d, label})
			}
		}
	}
	add(c.Workspace, "")
	for _, a := range agents {
		add(a.Workspace, "<"+a.ID+">")
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(home, "~")
	}
	// Longest first: a project inside the home folder is the project.
	sort.SliceStable(reps, func(i, j int) bool { return len(reps[i].from) > len(reps[j].from) })
	return func(s string) string {
		for _, r := range reps {
			s = replaceFolder(s, r.from, r.to)
		}
		return s
	}
}

// replaceFolder replaces from in s where it names a whole folder: followed
// by the end, a separator or punctuation — not by more of a name, so
// ~/goterm-workspace-3 is not told as ~/goterm-workspace.
func replaceFolder(s, from, to string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, from)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := i + len(from)
		// A from that ends in a separator already ends a folder; on Windows
		// that is / as well as \ (pathScrubber adds both), and what follows
		// it — .agents — is a new name, not more of this one.
		if strings.HasSuffix(from, "/") || strings.HasSuffix(from, `\`) || !continuesName(s[end:]) {
			b.WriteString(s[:i])
			b.WriteString(to)
		} else {
			b.WriteString(s[:end])
		}
		s = s[end:]
	}
}

// continuesName says rest goes on with more of a file name: a letter, a
// digit, - or _, or a dot followed by one of those (".bak", not the period
// ending a sentence).
func continuesName(rest string) bool {
	name := func(c byte) bool {
		return c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
	switch {
	case rest == "":
		return false
	case name(rest[0]):
		return true
	case rest[0] == '.' && len(rest) > 1:
		return name(rest[1]) || rest[1] == '.'
	}
	return false
}

// scrub retells everything in the view that can carry a path: reasons come
// from the loader (a manifest's parse error names its file), an install's
// source may be a local folder, a set's message names the file it wrote.
func (v *ProjectPluginsView) scrub(f func(string) string) {
	list := func(in []string) []string {
		out := make([]string, len(in))
		for i, s := range in {
			out[i] = f(s)
		}
		return out
	}
	v.Dir = ""
	v.Errors = nil // they name agents' folders on the machine
	v.Hints = list(v.Hints)
	for i := range v.Plugins {
		r := &v.Plugins[i]
		r.UntrustedReason = f(r.UntrustedReason)
		r.DeclaredSource = f(r.DeclaredSource)
		r.Path = f(r.Path)
		if r.Install != nil {
			src := *r.Install
			src.URL, src.Path = f(src.URL), f(src.Path)
			// A local folder no known root holds, bare or as file:///…:
			// its name only.
			if local := strings.TrimPrefix(src.URL, "file://"); filepath.IsAbs(local) ||
				strings.HasPrefix(local, "/") || strings.HasPrefix(local, `\`) {
				src.URL = filepath.Base(local)
			}
			r.Install = &src
		}
		for j := range r.Agents {
			r.Agents[j].Reasons = list(r.Agents[j].Reasons)
		}
	}
	if v.Change != nil {
		v.Change.Message = f(v.Change.Message)
		v.Change.Notes = list(v.Change.Notes)
	}
}

// pluginProject is the project a call names: a room, by id, that has a folder
// and is not archived. Only an id — a folder path is the CLI's way in, not
// one a member's call may take.
func pluginProject(db *coord.DB, channelID string) (*coord.Channel, error) {
	if strings.TrimSpace(channelID) == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	c, err := db.GetChannel(channelID)
	if err != nil {
		return nil, fmt.Errorf("no room %s", channelID)
	}
	if c.Workspace == "" {
		return nil, fmt.Errorf("%s has no project folder, so it has no plugins of its own", c.ID)
	}
	if !c.ArchivedAt.IsZero() {
		return nil, fmt.Errorf("%s is archived", c.ID)
	}
	return c, nil
}

// projectAgents are the agents whose turns run in the project: those with a
// workspace on this machine that belong to the room's workspace. A hosted
// agent runs on its host's toolkit, so its host stands for it.
func projectAgents(db *coord.DB, c *coord.Channel) ([]coord.Agent, error) {
	all, err := db.ListAgents()
	if err != nil {
		return nil, err
	}
	ws := c.WorkspaceID
	if ws == "" {
		ws = coord.DefaultWorkspaceID
	}
	var out []coord.Agent
	for _, a := range all {
		if a.Workspace == "" {
			continue
		}
		if role, err := db.WorkspaceRole(ws, coord.MemberAgent, a.ID); err != nil {
			return nil, err
		} else if role != "" {
			out = append(out, a)
		}
	}
	return out, nil
}

func agentFolders(agents []coord.Agent) []string {
	out := make([]string, 0, len(agents))
	for _, a := range agents {
		out = append(out, a.Workspace)
	}
	return out
}

// installedHolder is an agent folder holding name as a plugin it installed,
// for TrustPluginForProject to find; "" when the project's repo has it or no
// agent installed it.
func installedHolder(c *coord.Channel, name string, agents []coord.Agent) string {
	for _, a := range agents {
		if p := plugins.Load(a.Workspace, c.Workspace, plugins.Quiet()).Find(name); p != nil && p.Scope == plugins.ScopeInstalled {
			return a.Workspace
		}
	}
	return ""
}

// callerAccount is who decides: the signed-in person, or — with no
// identity, the operator's own call — the owner, as the CLI's --by is.
func callerAccount(ctx context.Context) string {
	if id := auth.IdentityFrom(ctx); id != nil {
		return id.AccountID
	}
	return coord.OwnerUserID
}

// projectPluginsView builds the panel: every agent's kit in the project and
// in a DM, merged by plugin name. Never fails as a whole — what it could not
// read is in Errors.
func projectPluginsView(db *coord.DB, c *coord.Channel, agents []coord.Agent, id *auth.Identity, by string) ProjectPluginsView {
	v := ProjectPluginsView{ChannelID: c.ID, Project: c.Name, ProjectScoped: plugins.ProjectScopedDefault(),
		Declared: []string{}, Plugins: []ProjectPluginRow{}, Agents: []ProjectAgentLoad{}}
	operator := id == nil || id.PlatformAdmin
	if operator {
		v.Dir = c.Workspace
		v.CanManage = true
	} else if ok, err := db.CanManageChannel(c.ID, id.AccountID); err == nil {
		v.CanManage = ok
	}
	v.CanTrust = canTrustIn(db, c, by) == nil
	if v.CanTrust {
		v.CanManage = true
	}

	declared := map[string]plugins.ProjectPlugin{}
	// The bomclaw.json in force: the room's folder's own, or the nearest
	// one above it, as a turn there reads it.
	if list, err := plugins.ProjectPlugins(filepath.Dir(plugins.ProjectFileFor(c.Workspace))); err != nil {
		v.Errors = append(v.Errors, err.Error())
	} else {
		for _, d := range list {
			if _, dup := declared[d.Name]; !dup {
				v.Declared = append(v.Declared, d.Name)
			}
			declared[d.Name] = d
		}
	}
	trust := map[string]coord.PluginTrust{}
	if rows, err := db.ProjectPluginTrust(c.ID); err != nil {
		v.Errors = append(v.Errors, "trust: "+err.Error())
	} else {
		for _, r := range rows {
			trust[r.Plugin] = r
		}
	}
	settings := map[string]map[string]coord.PluginSetting{}
	if rows, err := db.ProjectPluginConfig(c.ID); err != nil {
		v.Errors = append(v.Errors, "settings: "+err.Error())
	} else {
		for _, r := range rows {
			if settings[r.Plugin] == nil {
				settings[r.Plugin] = map[string]coord.PluginSetting{}
			}
			settings[r.Plugin][r.Key] = r
		}
	}

	rows := map[string]*ProjectPluginRow{}
	var order []string
	seenErr := map[string]bool{}
	kits := make([]*plugins.Kit, len(agents))
	for i, a := range agents {
		k := plugins.Load(a.Workspace, c.Workspace, plugins.Quiet())
		kits[i] = k
		dm := plugins.Load(a.Workspace, "", plugins.Quiet())
		v.Agents = append(v.Agents, ProjectAgentLoad{AgentID: a.ID, Online: a.Online, Here: turnLoad(k), DM: turnLoad(dm)})
		for _, e := range k.Errors {
			if !seenErr[e] {
				seenErr[e] = true
				v.Errors = append(v.Errors, a.ID+": "+e)
			}
		}
		for _, p := range k.Plugins {
			r := rows[p.Name]
			if r == nil {
				r = newProjectPluginRow(p, c, declared, trust[p.Name], settings[p.Name])
				rows[p.Name] = r
				order = append(order, p.Name)
			} else if r.Origin == "missing" && p.Dir != "" {
				// Declared, and missing on the first agent but not here.
				*r = *newProjectPluginRow(p, c, declared, trust[p.Name], settings[p.Name])
			}
		}
	}
	// Declared, and on no agent: listed all the same — a typo or a plugin
	// still to be installed must be seen to be fixed. (A load with
	// plugins.project_scoped on lists it as pending; off, it does not.)
	for _, name := range v.Declared {
		if rows[name] != nil || plugins.IsCore(name) {
			continue
		}
		rows[name] = &ProjectPluginRow{Name: name, Kind: plugins.KindPlugin, Source: "project", Enabled: true,
			Declared: true, Origin: "missing", DeclaredSource: declaredSource(declared[name]), Agents: []ProjectPluginAgent{}}
		order = append(order, name)
	}
	sort.Strings(order)
	for _, name := range order {
		r := rows[name]
		for i, a := range agents {
			st := ProjectPluginAgent{AgentID: a.ID, Status: StatusAbsent, Reasons: []string{"this agent has no plugin named " + name}}
			if p := kits[i].Find(name); p != nil {
				st = ProjectPluginAgent{AgentID: a.ID, Status: p.Status, Reasons: p.Reasons, Untrusted: p.Untrusted}
			}
			r.Agents = append(r.Agents, st)
		}
		v.Plugins = append(v.Plugins, *r)
	}
	v.Hints = projectPluginHints(c.Workspace, rows)
	return v
}

func newProjectPluginRow(p *plugins.Plugin, c *coord.Channel, declared map[string]plugins.ProjectPlugin,
	tr coord.PluginTrust, set map[string]coord.PluginSetting) *ProjectPluginRow {
	d, isDeclared := declared[p.Name]
	r := &ProjectPluginRow{Name: p.Name, Kind: p.Kind, Description: p.Description, Version: p.Version,
		Declared: isDeclared, Commands: p.Commands, Agents: []ProjectPluginAgent{}}
	switch {
	case plugins.IsCore(p.Name), plugins.LoadsWithProd(p.Name, c.Workspace):
		r.Source = "core"
	case p.InProjectRepo():
		r.Source = "repo"
	case isDeclared:
		r.Source = "project"
	default:
		r.Source = "library"
	}
	r.Enabled = r.Source != "library"
	r.DeclaredSource = declaredSource(d)

	switch {
	case p.Dir == "":
		r.Origin = "missing"
	case p.InProjectRepo():
		r.Origin = "repo"
		if rel, err := filepath.Rel(c.Workspace, p.Dir); err == nil && !strings.HasPrefix(rel, "..") {
			r.Path = rel
		}
	case p.Scope == plugins.ScopeInstalled:
		r.Origin = "installed"
		if src, err := plugins.ReadSource(p.Dir); err == nil {
			src.URL = plugins.ShownURL(src.URL)
			r.Install = &src
		}
	case isBundled(p.Name):
		r.Origin = "bundled"
	default:
		r.Origin = "agent"
	}

	for _, s := range p.SkillList {
		r.Skills = append(r.Skills, s.Name)
	}
	for name := range p.Servers {
		r.MCP = append(r.MCP, name)
	}
	sort.Strings(r.MCP)
	for _, hk := range p.HookList {
		m := hk.Match
		if m == "" {
			m = "*"
		}
		r.Hooks = append(r.Hooks, hk.Event+" "+m)
	}
	for k := range p.EnvVars {
		r.Env = append(r.Env, k)
	}
	sort.Strings(r.Env)

	r.NeedsTrust = p.NeedsTrust()
	if r.NeedsTrust && p.Dir != "" {
		if fp, err := plugins.Fingerprint(p.Dir); err == nil {
			r.Fingerprint = fp
		}
		r.TrustStale, r.UntrustedReason = p.TrustStale, p.UntrustedReason
	}
	if tr.Plugin != "" {
		r.TrustedBy, r.TrustedAt = tr.TrustedBy, tr.TrustedAt
		r.Trusted = r.Fingerprint != "" && tr.Fingerprint == r.Fingerprint
	}

	keys := make([]string, 0, len(p.Config))
	for key := range p.Config {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		f := p.Config[key]
		s := ProjectSetting{Key: key, Description: f.Description, Required: f.Required, Secret: f.Secret,
			Enum: f.Enum, Default: f.Default, Var: plugins.ConfigEnvName(p.Name, key)}
		if row, ok := set[key]; ok {
			s.Set, s.SetBy, s.SetAt = true, row.SetBy, row.SetAt
			if !f.Secret && !row.Secret {
				s.Value = row.Value
			}
		}
		r.Settings = append(r.Settings, s)
	}
	return r
}

// declaredSource is where bomclaw.json says to get a plugin, "url@ref",
// without credentials; "" when it names no source.
func declaredSource(d plugins.ProjectPlugin) string {
	if d.Source == "" {
		return ""
	}
	out := plugins.ShownURL(d.Source)
	if d.Ref != "" {
		out += "@" + d.Ref
	}
	return out
}

// isBundled says a plugin of this name ships with bomclaw.
func isBundled(name string) bool { return slices.Contains(skills.DefaultNames(), name) }

// projectPluginHints are the plan's suggestions (§3.2): the project file
// configures something whose plugin the project has not turned on.
func projectPluginHints(dir string, rows map[string]*ProjectPluginRow) []string {
	// The repo's file, so bounded and inside the project like every other
	// read of it (plugins.ReadProjectFile), never followed out by a symlink.
	raw, err := plugins.ReadProjectFile(filepath.Dir(plugins.ProjectFileFor(dir)))
	if err != nil {
		return nil
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return nil
	}
	var out []string
	for _, h := range []struct{ key, plugin string }{
		{"deploy", "publish"}, {"preview", "preview"}, {"connectors", "connectors"},
	} {
		v, ok := keys[h.key]
		if !ok || string(v) == "null" || string(v) == "[]" || string(v) == "{}" {
			continue
		}
		r := rows[h.plugin]
		if r == nil || r.Enabled {
			continue
		}
		out = append(out, fmt.Sprintf("%s có \"%s\" mà chưa bật plugin %s", plugins.ProjectFile, h.key, h.plugin))
	}
	return out
}

// ProjectPluginChange is what turning a plugin on or off for a project did.
type ProjectPluginChange struct {
	Changed bool     `json:"changed"`
	Message string   `json:"message"`
	Notes   []string `json:"notes,omitempty"`
}

// EnablePluginForProject turns a plugin on or off for the project in dir —
// label names it in messages, its room id when known — in its bomclaw.json,
// for every agent. agents are agent folders to look for the plugin in, so
// the notes can say whether it needs a trust or is the repo's own.
//
// An agent may do this itself: turning a plugin on gives it nothing it was
// not given, as a third-party plugin's code still waits for the project's
// trust.
func EnablePluginForProject(dir, label, name string, on bool, agents []string) (ProjectPluginChange, error) {
	dir, _ = filepath.Abs(dir)
	if plugins.IsCore(name) {
		return ProjectPluginChange{Message: fmt.Sprintf("%s is a core plugin: every turn loads it, there is nothing to turn on or off per project", name)}, nil
	}
	if len(agents) == 0 {
		agents = []string{""}
	}
	if plugins.LoadsWithProd(name, dir) {
		return ProjectPluginChange{Message: fmt.Sprintf("%s loads by itself wherever bomclaw.json declares a PROD (\"deploy\")", name)}, nil
	}
	var p *plugins.Plugin
	for _, ws := range agents {
		if p = plugins.Load(ws, dir, plugins.ProjectScoped(true), plugins.Quiet()).Find(name); p != nil && p.Dir != "" {
			break
		}
	}
	if p != nil && p.Dir == "" {
		p = nil // declared and missing: no plugin was found
	}
	var out ProjectPluginChange
	if p != nil && p.InProjectRepo() {
		if on {
			out.Message = fmt.Sprintf("%s comes with %s's repo (%s): being there turns it on, it needs no entry", name, label, p.Dir)
			return out, nil
		}
		out.Notes = append(out.Notes, fmt.Sprintf("%s comes with %s's repo (%s) and stays on while it is there — remove it from the repo, or `bomclaw plugins disable %s` for one agent only", name, label, p.Dir, name))
	}
	changed, err := plugins.SetProjectPlugin(dir, name, on)
	if err != nil {
		return ProjectPluginChange{}, err
	}
	out.Changed = changed
	file := plugins.ProjectFileFor(dir)
	switch {
	case on && changed:
		out.Message = fmt.Sprintf("%s enabled for %s (%s) — every agent, from the next turn", name, label, file)
	case on:
		out.Message = fmt.Sprintf("%s is already enabled for %s — nothing changed", name, label)
	case changed:
		out.Message = fmt.Sprintf("%s disabled for %s (%s) — every agent, from the next turn", name, label, file)
	default:
		out.Message = fmt.Sprintf("%s was not enabled for %s — nothing changed", name, label)
	}
	if on && p == nil {
		out.Notes = append(out.Notes, fmt.Sprintf("the agents have no plugin named %s: the project lists it as pending until one is installed", name))
	}
	if on && p != nil && p.NeedsTrust() {
		out.Notes = append(out.Notes, fmt.Sprintf("%s is someone else's code: its commands, env and MCP servers run once %s trusts it — `bomclaw plugins trust %s --project %s` (owner/admin, in their own terminal)", name, label, name, label))
	}
	if changed && !plugins.ProjectScopedDefault() {
		out.Notes = append(out.Notes, "plugins.project_scoped is off: turns still load every plugin of the agent, and this list takes effect once it is on")
	}
	return out, nil
}

// setProjectPluginConfig stores a project's settings for a plugin. Keys the
// plugin's schema does not declare are refused — a typo saved silently is a
// setting that never takes effect — and so is a value outside its enum.
// A secret is sealed before it is written; "" clears a setting. Only the
// workspace's owners and admins: what a trusted plugin runs with — an
// endpoint, a key — is as much their call as trusting it.
//
// All values are written in one transaction. A value saved in the clear
// while its field was plain, and that the manifest now marks secret, is
// sealed on the way.
func setProjectPluginConfig(db *coord.DB, c *coord.Channel, name string, values map[string]string, by string, agents []coord.Agent) error {
	if name == "" || len(values) == 0 {
		return fmt.Errorf("name and values are required")
	}
	if err := canTrustIn(db, c, by); err != nil {
		return err
	}
	var p *plugins.Plugin
	for _, ws := range append(agentFolders(agents), "") {
		if q := plugins.Load(ws, c.Workspace, plugins.Quiet()).Find(name); q != nil && q.Kind == plugins.KindPlugin && q.Dir != "" {
			p = q
			break
		}
	}
	if p == nil {
		return fmt.Errorf("no plugin %q in %s", name, c.ID)
	}
	if len(p.Config) == 0 {
		return fmt.Errorf("%s has no settings", name)
	}
	keys := make([]string, 0, len(values))
	for key, v := range values {
		f, ok := p.Config[key]
		if !ok {
			return fmt.Errorf("%s has no setting %q", name, key)
		}
		if v != "" && len(f.Enum) > 0 && !slices.Contains(f.Enum, v) {
			return fmt.Errorf("%s: %s is one of %s", name, key, strings.Join(f.Enum, ", "))
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var batch []coord.PluginSetting
	for _, key := range keys {
		v, secret := values[key], p.Config[key].Secret
		if secret && v != "" {
			sealed, err := sealPluginSecret(db, c.ID, name, key, v)
			if err != nil {
				return fmt.Errorf("%s: cannot seal %s: %w", name, key, err)
			}
			v = sealed
		}
		batch = append(batch, coord.PluginSetting{ChannelID: c.ID, Plugin: name, Key: key, Value: v, Secret: secret, SetBy: by})
	}
	stored, err := db.ProjectPluginConfig(c.ID)
	if err != nil {
		return err
	}
	for _, r := range stored {
		if _, rewritten := values[r.Key]; r.Plugin != name || rewritten || r.Secret || !p.Config[r.Key].Secret {
			continue
		}
		sealed, err := sealPluginSecret(db, c.ID, name, r.Key, r.Value)
		if err != nil {
			return fmt.Errorf("%s: cannot seal %s: %w", name, r.Key, err)
		}
		r.Value, r.Secret = sealed, true
		batch = append(batch, r)
	}
	return db.SetProjectPluginConfigs(batch)
}
