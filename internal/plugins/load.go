package plugins

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/skills"
	"github.com/ngocp/goterm-control/internal/within"
)

// Kind tells a real plugin from a bare skill folder wearing a plugin's shape.
type Kind string

const (
	KindPlugin Kind = "plugin"
	KindSkill  Kind = "skill"
)

// Status is where a plugin stands for this turn.
type Status string

const (
	Active   Status = "active"
	Pending  Status = "pending"  // something it needs is missing; see Reasons
	Disabled Status = "disabled" // turned off in the agent's state
	Broken   Status = "broken"   // its manifest could not be read
	// Elsewhere: pinned to projects this turn is not in (State.Only).
	Elsewhere Status = "elsewhere"
	// Available: on this machine, not loaded in this turn — with
	// plugins.project_scoped on, a plugin that is not core, not the project's
	// own, not declared in its bomclaw.json and not global (project.go).
	// Takes the place of Elsewhere then.
	Available Status = "available"
)

// Scope says whose a plugin is, which decides what it may contribute.
type Scope string

const (
	// ScopeAgent is the agent's own workspace: trusted with everything.
	ScopeAgent Scope = "agent"
	// ScopeProject is the folder a turn runs in, usually somebody's repo:
	// skills and prompt always, code only when the agent trusts it.
	ScopeProject Scope = "project"
	// ScopeInstalled is a plugin fetched from elsewhere into the agent's own
	// folder (it carries a SourceFile), or into the machine library
	// (library.go). Same rule as a project plugin: it is someone else's code
	// until the owner says otherwise.
	ScopeInstalled Scope = "installed"
)

// Plugin is one plugin as resolved for one turn.
type Plugin struct {
	Manifest
	Kind  Kind   `json:"kind"`
	Scope Scope  `json:"scope"`
	Dir   string `json:"dir"`

	Status  Status   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
	// Untrusted is a project plugin whose commands, env and MCP servers were
	// left out. It is still active: its skills and prompt apply.
	Untrusted bool `json:"untrusted,omitempty"`
	// TrustedBy says where a plugin that needs trust got it: TrustedByProject
	// or TrustedByAgent; empty when it has none (Untrusted) or needs none.
	TrustedBy string `json:"trusted_by,omitempty"`
	// TrustProject is the project room this turn's trust was checked
	// against; empty outside every project (see trust.go).
	TrustProject string `json:"trust_project,omitempty"`
	// Fingerprint is the plugin's code fingerprint, computed when its
	// project has a trust row for it to be compared with.
	Fingerprint string `json:"fingerprint,omitempty"`
	// TrustStale: the project trusted this plugin, but its code has changed
	// since — it is untrusted until someone trusts it again.
	TrustStale bool `json:"trust_stale,omitempty"`
	// UntrustedReason says, for people, why a plugin the project trusted is
	// untrusted now: "code đổi từ lần trust 18/12/2026 (owner) — cần trust
	// lại". Empty for a plugin nobody has trusted yet.
	UntrustedReason string `json:"untrusted_reason,omitempty"`
	// Library: found in the machine library (library.go), the folder of the
	// ref its project declares.
	Library bool `json:"library,omitempty"`
	// SourceMismatch says the project declares this plugin by source, and
	// the copy this turn uses is another one — the agent's own, which beats
	// the library on a name (plan §3.3). It is a note, not a blocker: the
	// plugin still loads. Empty when the copy is the one declared.
	SourceMismatch string `json:"source_mismatch,omitempty"`
	// inAgentFolder: found under the agent's own workspace (its plugins/ or
	// a repo checked out there), not in the folder of the turn's project.
	inAgentFolder bool
	// inTurnFolder: found in the turn's own folder — the project's repo.
	inTurnFolder bool
	// notHere: declared by the project, found nowhere (project.go).
	notHere bool
	// Outside: a project's plugin folder that is a link out of the project.
	// Nothing in it was read, and nothing in it may be — Dir is the link.
	Outside bool `json:"outside,omitempty"`

	// What it contributes, resolved. Filled for every status so a listing
	// can say what a pending plugin would bring.
	SkillList  []skills.Skill       `json:"skill_list,omitempty"`
	Commands   []string             `json:"commands,omitempty"`
	BinDir     string               `json:"bin_dir,omitempty"`
	Values     map[string]string    `json:"-"` // the settings its code gets, secrets included (see open)
	Servers    map[string]MCPServer `json:"-"` // expanded MCP servers
	EnvVars    map[string]string    `json:"-"` // expanded env
	HookList   []Hook               `json:"-"` // expanded hooks
	PromptText string               `json:"-"`
	// shown is what its prompt, reasons and listings may show of Values:
	// the value, or a placeholder saying where its code finds it (open).
	shown map[string]string
	// vouched: the agent stands behind it (agentVouches).
	vouched bool
	// Only lists the project folders this plugin is pinned to; empty = global.
	Only []string `json:"only,omitempty"`
}

// Load resolves the toolkit for one turn: the agent's plugins, the turn
// directory's, and every bare skill in either, each checked against what it
// needs and against the agent's switches.
//
// Later roots win a name collision, as they do for skills: the project's way
// of doing a thing beats the general one. A scoped load reads the machine
// library (library.go) before them all.
//
// Never fails. A plugin that cannot be read is listed as broken; a root that
// cannot be read is reported in Kit.Errors. A broken toolkit must not take the
// agent's turn down with it.
//
// A project plugin found stale — trusted, then its code changed — is passed
// to the stale-trust listener (SetStaleTrustListener), unless Quiet.
func Load(agentWorkspace, turnWorkspace string, opts ...LoadOption) *Kit {
	var o loadOptions
	for _, opt := range opts {
		opt(&o)
	}
	// Absolute, because everything derived from these — ${plugin_dir}, skill
	// paths, PATH entries — is used from a turn running in another folder.
	agentWorkspace, turnWorkspace = absOrEmpty(agentWorkspace), absOrEmpty(turnWorkspace)
	k := &Kit{AgentWorkspace: agentWorkspace}
	st, err := LoadState(agentWorkspace)
	if err != nil {
		k.Errors = append(k.Errors, err.Error())
	}
	pt, err := projectTrustFor(turnWorkspace)
	if err != nil {
		k.Errors = append(k.Errors, "plugins: project trust unavailable, using the agent's own trust list: "+err.Error())
		pt = nil
	}

	// plugins.project_scoped: the process's setting, unless this load says.
	scoped := ProjectScopedDefault()
	if o.scoped != nil {
		scoped = *o.scoped
	}
	var sc *projectScope
	if scoped {
		sc = scopeFor(turnWorkspace, pt, &k.Errors)
		k.Scoped, k.Project = true, sc.ref
		lib := LibraryDir()
		if o.library != nil {
			lib = *o.library
		}
		// The library is the owner's: read in their rooms only — not in a
		// guest workspace's, not in a folder that is no room, not when the
		// lookup failed (review #396 I5).
		if pt != nil && pt.Owner {
			sc.library = lib
		} else if lib != "" {
			sc.notOwners = true
		}
	}

	type root struct {
		dir   string
		scope Scope
		bare  bool // skills, not plugins
		agent bool // under the agent's own workspace
		turn  bool // the turn's own folder
		ws    string
	}
	var roots []root
	seen := map[string]bool{}
	for _, ws := range []string{agentWorkspace, turnWorkspace} {
		if ws == "" || seen[ws] {
			continue
		}
		seen[ws] = true
		scope := ScopeProject
		if ws == agentWorkspace {
			scope = ScopeAgent
		}
		mine, here := ws == agentWorkspace, ws == turnWorkspace
		roots = append(roots,
			root{ws, scope, true, mine, here, ws}, // skills/ and .agents/skills, via skills.LoadReport
			root{filepath.Join(ws, Dir), scope, false, mine, here, ws},
			// A repo's own plugins are project plugins even inside the agent's
			// workspace: they arrived with the code, not from the owner.
			root{filepath.Join(ws, ProjectDir), ScopeProject, false, mine, here, ws},
		)
	}

	pins := &pinner{projects: map[string]*os.Root{}}
	byName := map[string]*Plugin{}
	var order []string
	add := func(p *Plugin) {
		if _, ok := byName[p.Name]; !ok {
			order = append(order, p.Name)
		}
		byName[p.Name] = p
	}
	// The machine library first, so that the agent's copy and the project's
	// beat it on a name (plan §3.3). Only a scoped load reads it: with the
	// flag off a turn loads what it did before.
	if sc != nil && sc.library != "" {
		for _, e := range sc.fromLibrary(readLibrary(sc.library, &k.Errors)) {
			p, err := openLibrary(e.dir, st, pt)
			if err != nil {
				continue // gone since it was listed
			}
			if p.Status == Broken {
				p.Name = e.name
			} else if p.Name != e.name {
				k.Errors = append(k.Errors, fmt.Sprintf("plugins: %s names itself %q, not %q — left out", e.dir, p.Name, e.name))
				continue
			}
			add(p)
		}
	}
	for _, r := range roots {
		if r.bare {
			list, refused, err := skills.LoadReport(r.dir)
			if err != nil {
				k.Errors = append(k.Errors, err.Error())
			}
			for _, f := range refused {
				k.Errors = append(k.Errors, fmt.Sprintf("skills: %s %s; not read", f.Path, f.Reason))
			}
			for _, s := range list {
				add(&Plugin{
					Manifest:     Manifest{Name: s.Name, Description: s.Description},
					Kind:         KindSkill,
					Scope:        r.scope,
					Dir:          s.Dir,
					SkillList:    []skills.Skill{s},
					inTurnFolder: r.turn,
				})
			}
			continue
		}
		// A project's plugins folder is listed through the project's pinned
		// folder too: one that is itself a link out of the project would
		// otherwise name every folder of wherever it leads.
		entries, err := pins.list(r.ws, r.dir, r.scope == ScopeProject)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if errors.Is(err, within.ErrOutside) {
			rel, _ := filepath.Rel(r.ws, r.dir)
			k.Errors = append(k.Errors, fmt.Sprintf("plugins: %s leads outside the project (%s); not read",
				filepath.ToSlash(rel), filepath.Base(r.ws)))
			continue
		}
		if err != nil {
			k.Errors = append(k.Errors, fmt.Sprintf("plugins: read %s: %v", r.dir, err))
			continue
		}
		for _, e := range entries {
			// A folder, or a link that may be one: a project links a plugin
			// that lives in a repo it vendors instead of keeping a copy that
			// drifts (ch_arcade's game-studio points into its platform
			// checkout).
			if strings.HasPrefix(e.Name(), ".") || !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
				continue
			}
			dir := filepath.Join(r.dir, e.Name())
			pr, err := pins.pin(r.ws, dir, r.scope == ScopeProject)
			if errors.Is(err, within.ErrOutside) {
				// Somebody else's plugin: nothing in it is read, not even
				// whether it is one.
				add(&Plugin{Manifest: Manifest{Name: e.Name()}, Kind: KindPlugin, Scope: r.scope, Dir: dir,
					Status: Broken, Outside: true, Reasons: []string{"the plugin folder leads outside the project (" +
						filepath.Base(r.ws) + ") — a link to it must be relative and stay inside; not read"},
					inAgentFolder: r.agent, inTurnFolder: r.turn})
				continue
			}
			if err != nil {
				continue // gone, or no folder: nothing to open
			}
			if _, err := pr.Lstat(File); err != nil {
				pr.Close()
				continue // a folder with no manifest is just a folder
			}
			scope := r.scope
			if _, err := pr.Lstat(SourceFile); err == nil && scope == ScopeAgent {
				scope = ScopeInstalled
			}
			p := open(pr, dir, scope, st, r.agent, false, pt)
			pr.Close()
			p.inTurnFolder = r.turn
			add(p)
		}
	}
	pins.close()

	var wanted []LibraryRequest
	if sc != nil {
		for _, p := range sc.missing(byName, &wanted) {
			add(p)
		}
	}

	for _, name := range order {
		k.Plugins = append(k.Plugins, byName[name])
	}
	sort.Slice(k.Plugins, func(i, j int) bool { return k.Plugins[i].Name < k.Plugins[j].Name })
	if sc != nil {
		for _, p := range k.Plugins {
			p.SourceMismatch = sc.shadowed(p)
		}
	}
	resolve(k.Plugins, st, turnWorkspace, pt, sc)
	k.build()
	if !o.quiet {
		announceStale(k.Plugins, pt)
		requestInstalls(wanted)
	}
	return k
}

// Pin opens p's folder again, the way Load opened it, for a reader that
// comes after Load — the hub browsing a plugin. ws is the workspace p was
// loaded from. A project's plugin, or a bare skill, is pinned from ws: a link
// on the way that leaves it is ErrOutside, whatever the folder was when Load
// looked. An agent's own plugin is pinned wherever its links lead, as Load
// pins it. Read everything through the returned handle (TreeIn, ReadFileIn),
// never p.Dir again: the path can be made to lead somewhere else between two
// opens, the handle cannot. The caller closes it.
func Pin(ws string, p *Plugin) (*os.Root, error) {
	switch {
	case p == nil || p.Dir == "":
		return nil, fmt.Errorf("plugins: no folder to open")
	case p.Outside:
		return nil, fmt.Errorf("plugins: %s %w", p.Name, within.ErrOutside)
	}
	pn := &pinner{projects: map[string]*os.Root{}}
	defer pn.close()
	return pn.pin(ws, p.Dir, p.Scope == ScopeProject || p.Kind == KindSkill)
}

// pinner pins plugin folders for one Load, and the project folders they are
// pinned from.
type pinner struct {
	projects map[string]*os.Root
}

// pin opens the plugin folder dir once; everything open reads goes through
// the handle it returns, so the folder cannot be swapped for another halfway
// through. A project's plugin folder is pinned from the project's own folder
// (ws): a link on the way is followed while it stays in the project — a repo
// vendoring a plugin it checks out — and one that leaves is ErrOutside, as is
// an absolute one (os.Root takes none: a path naming this machine is not a
// repo's to carry). The agent's own plugins are the owner's, pinned wherever
// their links lead.
func (pn *pinner) pin(ws, dir string, project bool) (*os.Root, error) {
	if !project {
		return os.OpenRoot(dir)
	}
	proj, rel, err := pn.project(ws, dir)
	if err != nil {
		return nil, err
	}
	return within.Sub(proj, rel)
}

// list lists the plugins folder dir: a project's through the project's
// pinned folder, so a plugins folder that leads out of the project is
// ErrOutside and none of the names where it leads are read.
func (pn *pinner) list(ws, dir string, project bool) ([]os.DirEntry, error) {
	if !project {
		return os.ReadDir(dir)
	}
	proj, rel, err := pn.project(ws, dir)
	if err != nil {
		return nil, err
	}
	return within.List(proj, rel)
}

// project is the pinned project folder ws, opened once per Load, and dir
// relative to it.
func (pn *pinner) project(ws, dir string) (*os.Root, string, error) {
	rel, err := filepath.Rel(ws, dir)
	if err != nil {
		return nil, "", err
	}
	proj, ok := pn.projects[ws]
	if !ok {
		if proj, err = os.OpenRoot(ws); err != nil {
			return nil, "", err
		}
		pn.projects[ws] = proj
	}
	return proj, rel, nil
}

func (pn *pinner) close() {
	for _, r := range pn.projects {
		r.Close()
	}
}

// open reads one plugin folder, pinned as root, and everything it would
// contribute. dir is the folder's path as found, for what is shown and run
// (${plugin_dir}, bin/ on PATH, the fingerprint). inAgent: the folder is
// under the agent's own workspace. library: it is the machine library's. pt is the turn's project, whose own
// settings it gets; nil outside one.
func open(root *os.Root, dir string, scope Scope, st State, inAgent, library bool, pt *ProjectTrust) *Plugin {
	m, err := parseManifest(root, dir)
	p := &Plugin{Manifest: m, Kind: KindPlugin, Scope: scope, Dir: dir, inAgentFolder: inAgent, Library: library}
	if err != nil {
		if p.Name == "" {
			p.Name = filepath.Base(dir)
		}
		p.Status, p.Reasons = Broken, []string{err.Error()}
		return p
	}

	// The agent's settings and the gateway's environment belong to whoever
	// runs this machine. They are given to a plugin's code only when the
	// agent vouches for the plugin; any other gets what its manifest
	// declares and what the turn's project set for it. (Not isolation: every
	// plugin's code in a turn shares its environment, see
	// docs/design/plugins.md.)
	//
	// The two never meet in one plugin. Code the agent vouches for holds the
	// agent's settings, and whoever manages a project — a guest workspace's
	// admin too — must not steer it: an endpoint of the project's next to a
	// key of the agent's sends the key where the project says. Such a plugin
	// runs as the agent configured it, and says so.
	p.vouched = agentVouches(p, st)
	var set, project map[string]string
	if p.vouched {
		set = st.Config[m.Name]
		if len(projectSettings(m.Name, pt)) > 0 {
			p.Reasons = append(p.Reasons, projectSettingsNote)
		}
	} else {
		project = projectSettings(m.Name, pt)
		// A key the project stored as a secret is one here too, so
		// everything that redacts by the schema — the prompt, reasons,
		// listings — hides it.
		for key, v := range pt.config(m.Name) {
			if f, ok := m.Config[key]; ok && v.Secret && !f.Secret {
				f.Secret = true
				m.Config[key] = f
			}
		}
	}
	if afterManifest != nil {
		afterManifest(dir)
	}
	p.Values, p.shown = configValues(m, scope, project, set, p.vouched)
	expand := expander(dir, m.Name, p.Values, nil)

	// Everything read from here on stays in the plugin folder: the gateway
	// reads it outside any sandbox, into the prompt (see within). A file a
	// link takes out of the folder is not read, and makes the plugin broken —
	// one that reaches outside itself is not one to half-load.
	var refused []string
	refuse := func(list []skills.Refusal) {
		for _, f := range list {
			refused = append(refused, outsideErr(f.Rel, f.Err).Error())
		}
	}
	list, out, err := skills.LoadFrom(root, dir, m.Skills)
	refuse(out)
	if err == nil {
		p.SkillList = list
	}
	// A SKILL.md at the plugin's root is the plugin's own skill.
	if s, ok, out := skills.ReadFrom(root, dir, "."); ok {
		p.SkillList = skills.Merge(p.SkillList, []skills.Skill{s})
	} else {
		refuse(out)
	}

	// bin/ is listed through the pinned folder too; its path is what goes on
	// PATH. One that leads out of the plugin is not listed — the names in it
	// are somebody else's — and makes the plugin broken like any other link
	// out.
	switch br, err := within.Sub(root, m.Bin); {
	case err == nil:
		p.BinDir = filepath.Join(dir, m.Bin)
		p.Commands = executablesIn(br)
		br.Close()
	case errors.Is(err, within.ErrOutside):
		refused = append(refused, outsideErr(m.Bin, err).Error())
	}
	p.EnvVars = map[string]string{}
	for k, v := range m.Env {
		p.EnvVars[k] = expand(v)
	}
	p.Servers = map[string]MCPServer{}
	for name, s := range m.MCP {
		p.Servers[name] = expandServer(s, expand)
	}
	p.HookList = hooksOf(p, expand)

	text := m.Prompt
	if m.PromptFile != "" {
		b, _, err := within.ReadFileIn(root, m.PromptFile, maxPromptFileBytes)
		switch {
		case err == nil:
			text = string(b)
		case errors.Is(err, within.ErrOutside), errors.Is(err, within.ErrNotFile):
			refused = append(refused, "prompt_file "+outsideErr(m.PromptFile, err).Error())
		default:
			// Missing or unreadable: the plugin runs without it.
			p.Reasons = append(p.Reasons, "prompt_file: "+err.Error())
		}
	}
	// Prompts are expanded from shown and WITHOUT secrets: a prompt is shown
	// to the model and recorded in transcripts.
	p.PromptText = cut(strings.TrimSpace(expander(dir, m.Name, p.shown, m.Config)(text)), MaxPromptRunes)
	if len(refused) > 0 {
		p.Status, p.Reasons = Broken, append(p.Reasons, refused...)
	}
	return p
}

// projectSettings is what the turn's project set for a plugin of this name,
// secrets included; nil outside a project or when it set nothing. It reaches
// only a plugin the agent does not vouch for (open).
func projectSettings(name string, pt *ProjectTrust) map[string]string {
	var out map[string]string
	for k, v := range pt.config(name) {
		if v.Value == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v.Value
	}
	return out
}

// config is what the project stored for a plugin of this name; nil outside
// a project.
func (pt *ProjectTrust) config(name string) map[string]ConfigValue {
	if pt == nil {
		return nil
	}
	return pt.Config[name]
}

// projectSettingsNote is the note on a plugin the agent vouches for whose
// project set it settings: they do not reach it. A note, not a blocker — the
// plugin runs, as the agent configured it.
const projectSettingsNote = "project settings not applied: the agent vouches for this plugin, so it runs with the agent's settings (bomclaw plugins config)"

// afterManifest, when a test sets it, runs between reading a plugin's
// manifest and reading the rest of it — where a folder swapped mid-load
// would show.
var afterManifest func(dir string)

// maxPromptFileBytes bounds what is read of a prompt_file; MaxPromptRunes of
// it are kept.
const maxPromptFileBytes = 64 << 10

// configValues applies the schema to the sources given: project (what the
// turn's project set), else set (what the agent configured), else — when
// env — the gateway environment variable the field names, else the default.
// open never gives it both project and set.
//
// shown is what text may show of each: a prompt goes to the model and into
// transcripts, and its words are the plugin author's. A value from the
// environment, or the agent's settings in a plugin that is not the agent's
// own, is shown as where to find it — $BOMCLAW_<PLUGIN>_<KEY>, which the
// plugin's code has — and never as itself. The project's own setting is
// shown: the project set it, for this plugin, in its own turns. Secrets are
// cut later, by the expander and by Setting, whatever the source.
func configValues(m Manifest, scope Scope, project, set map[string]string, env bool) (values, shown map[string]string) {
	values, shown = map[string]string{}, map[string]string{}
	for key, f := range m.Config {
		v, hide := project[key], false
		if v == "" {
			v, hide = set[key], scope != ScopeAgent
		}
		if v == "" && env && f.Env != "" {
			v, hide = os.Getenv(f.Env), true
		}
		if v == "" {
			v, hide = f.Default, false
		}
		if v == "" {
			continue
		}
		values[key], shown[key] = v, v
		if hide {
			shown[key] = "<set: $" + ConfigEnvName(m.Name, key) + ">"
		}
	}
	return values, shown
}

// resolve settles every plugin's status: switches first, then what the
// machine lacks, then — repeatedly, until nothing changes — what other
// plugins fail to provide. A plugin waiting on a pending plugin is pending
// too, with the chain spelled out, so the fix is always findable from the one
// you are looking at. Trust is decided by decideTrust (trust.go): pt is the
// turn's project, nil outside one. sc is the turn's project declaration when
// plugins.project_scoped is on, nil when it is off.
func resolve(list []*Plugin, st State, turn string, pt *ProjectTrust, sc *projectScope) {
	for _, p := range list {
		p.Only = st.Only[p.Name]
		if p.Status == Broken || p.notHere {
			continue
		}
		if st.disabled(p.Name) {
			p.Status = Disabled
			continue
		}
		if sc != nil {
			if why := sc.leftOut(p, st); why != "" {
				p.Status = Available
				p.Reasons = append(p.Reasons, why)
				continue
			}
		} else if st.pinnedAway(p.Name, turn) {
			p.Status = Elsewhere
			names := make([]string, len(p.Only))
			for i, d := range p.Only {
				names[i] = filepath.Base(d)
			}
			p.Reasons = append(p.Reasons, "only in "+strings.Join(names, ", "))
			continue
		}
		p.Reasons = append(p.Reasons, unmet(p)...)
		decideTrust(p, st, pt)
		if len(p.Reasons) > 0 && !onlySoft(p) {
			p.Status = Pending
		} else {
			p.Status = Active
		}
	}

	for changed := true; changed; {
		changed = false
		provided := map[string]bool{}
		for _, p := range list {
			if p.Status == Active {
				provided[p.Name] = true
				for _, c := range p.Provides {
					provided[c] = true
				}
			}
		}
		for _, p := range list {
			if p.Status != Active {
				continue
			}
			for _, dep := range p.Inject.Required {
				if !provided[dep] {
					p.Status = Pending
					p.Reasons = append(p.Reasons, "waits for "+dep+waitingOn(list, dep))
					changed = true
				}
			}
		}
	}
}

// onlySoft says the plugin's reasons are notes, not blockers — a missing
// prompt_file degrades the plugin rather than stopping it, and settings its
// project may not give it leave it as the agent configured it.
func onlySoft(p *Plugin) bool {
	for _, r := range p.Reasons {
		if !strings.HasPrefix(r, "prompt_file: ") && r != projectSettingsNote {
			return false
		}
	}
	return true
}

// waitingOn explains why a dependency is not there, when it is there but
// stuck — the difference between "install X" and "configure X".
func waitingOn(list []*Plugin, dep string) string {
	for _, q := range list {
		if q.Name == dep || contains(q.Provides, dep) {
			if q.Status != Active {
				return fmt.Sprintf(" (%s is %s)", q.Name, q.Status)
			}
		}
	}
	return " (no plugin provides it)"
}

// unmet lists what the machine or the agent's settings lack for this plugin.
func unmet(p *Plugin) []string {
	if p.Kind != KindPlugin {
		return nil
	}
	var out []string
	if len(p.Requires.OS) > 0 && !contains(p.Requires.OS, runtime.GOOS) {
		out = append(out, fmt.Sprintf("runs on %s, not %s", strings.Join(p.Requires.OS, "/"), runtime.GOOS))
	}
	for _, bin := range p.Requires.Bins {
		if _, err := exec.LookPath(bin); err != nil && !contains(p.Commands, bin) {
			out = append(out, "needs `"+bin+"` on PATH")
		}
	}
	for _, env := range p.Requires.Env {
		if os.Getenv(env) == "" && p.EnvVars[env] == "" {
			out = append(out, "needs $"+env)
		}
	}
	keys := make([]string, 0, len(p.Config))
	for k := range p.Config {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		// What its code gets: a setting the agent or the gateway has that
		// this plugin is not given is not set for it.
		f := p.Config[key]
		v, set := p.Values[key]
		switch {
		case f.Required && !set && p.vouched:
			out = append(out, fmt.Sprintf("needs config %s (bomclaw plugins config %s %s=…)", key, p.Name, key))
		case f.Required && !set && (p.Scope == ScopeInstalled || p.inAgentFolder):
			out = append(out, fmt.Sprintf("needs config %s: the agent's settings reach it once the agent trusts it (bomclaw plugins trust %s)", key, p.Name))
		case f.Required && !set:
			// The same words whatever the agent or the gateway has for it.
			out = append(out, fmt.Sprintf("needs config %s: a plugin that is not the agent's gets only its own defaults and what its project sets", key))
		case set && len(f.Enum) > 0 && !contains(f.Enum, v):
			// Reasons are shown where the prompt is: the value only when the
			// prompt could show it.
			if shown, _ := p.Setting(key); shown != "" {
				out = append(out, fmt.Sprintf("config %s=%q is not one of %v", key, v, f.Enum))
			} else {
				out = append(out, fmt.Sprintf("config %s is not one of %v", key, f.Enum))
			}
		}
	}
	return out
}

// Redact hides the plugin's secret settings in s, for showing what its code
// runs with — MCP arguments, hook lines — to a person or in a transcript:
// each secret value becomes the variable that carries it.
func (p *Plugin) Redact(s string) string {
	type secret struct{ value, name string }
	var list []secret
	for key, f := range p.Config {
		if v := p.Values[key]; f.Secret && v != "" {
			list = append(list, secret{v, "<secret: $" + ConfigEnvName(p.Name, key) + ">"})
		}
	}
	// Longest first: a secret that contains another is hidden whole.
	sort.Slice(list, func(i, j int) bool { return len(list[i].value) > len(list[j].value) })
	for _, x := range list {
		s = strings.ReplaceAll(s, x.value, x.name)
	}
	return s
}

// agentVouches says the agent stands behind p, so what belongs to the
// machine — its settings, the gateway's environment — may reach p's code: p
// is the agent's own, or one from the agent's own folder (installed, or in a
// repo checked out there) on its trust list.
//
// Narrower than agentTrusts, in a project or not: the turn's folder is never
// the agent's — outside every project it may be a workspace's room or run
// folder, which that workspace's sandbox writes — so a plugin there does not
// get the machine's values by carrying a trusted name, and nor does one from
// the machine library, which projects fill. A project's trust lets
// a plugin run; it is not the agent's word and does not count either.
func agentVouches(p *Plugin, st State) bool {
	return p.Scope == ScopeAgent || (!p.Library && st.trusted(p.Name) && (p.Scope == ScopeInstalled || p.inAgentFolder))
}

// Setting is one setting as a listing prints it: set says its code gets a
// value; value is that value only where its prompt could show it too — not
// a secret, not read from the gateway's environment, not the agent's
// settings in a plugin that is not the agent's. A listing reaches a turn as
// readily as a prompt does (`bomclaw plugins config` run inside one).
func (p *Plugin) Setting(key string) (value string, set bool) {
	v, set := p.Values[key]
	if !set || p.Config[key].Secret || p.shown[key] != v {
		return "", set
	}
	return v, true
}

// agentTrusts says the agent's own trust list, which is by name, covers p.
// Inside a project it reaches only a plugin from the agent's own folder:
// trusting "game-studio" must not trust every plugin of that name in every
// repo. Outside every project it is the whole rule, as it always was — but
// for the machine library: a project's bomclaw.json fills it, so trusting "x"
// once must not trust whatever any project fetches under that name, in a
// project or not. A tool an agent wants everywhere is installed into its own
// folder.
func agentTrusts(p *Plugin, st State, pt *ProjectTrust) bool {
	return !p.Library && st.trusted(p.Name) && (pt == nil || p.Scope == ScopeInstalled || p.inAgentFolder)
}

func (p *Plugin) runsCode() bool {
	return len(p.Commands) > 0 || len(p.EnvVars) > 0 || len(p.Servers) > 0 || len(p.HookList) > 0
}

// expander substitutes ${plugin_dir} and ${config.<key>}. Settings the
// redact schema marks secret become a placeholder instead of their value.
func expander(dir, name string, values map[string]string, redact map[string]ConfigField) func(string) string {
	return func(s string) string {
		return os.Expand(s, func(key string) string {
			if key == "plugin_dir" {
				return dir
			}
			if c, ok := strings.CutPrefix(key, "config."); ok {
				if redact[c].Secret {
					return "<secret: $" + ConfigEnvName(name, c) + ">"
				}
				return values[c]
			}
			return "${" + key + "}" // not ours: leave it for the shell
		})
	}
}

func expandServer(s MCPServer, expand func(string) string) MCPServer {
	out := MCPServer{Command: expand(s.Command), URL: expand(s.URL)}
	for _, a := range s.Args {
		out.Args = append(out.Args, expand(a))
	}
	if len(s.Env) > 0 {
		out.Env = map[string]string{}
		for k, v := range s.Env {
			out.Env[k] = expand(v)
		}
	}
	if len(s.Headers) > 0 {
		out.Headers = map[string]string{}
		for k, v := range s.Headers {
			out.Headers[k] = expand(v)
		}
	}
	return out
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// executablesIn lists the runnable files directly in a pinned bin folder. A
// link is listed by its own mode, not followed.
func executablesIn(bin *os.Root) []string {
	entries, err := within.List(bin, ".")
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		// Through the pinned folder: DirEntry.Info stats by path.
		info, err := bin.Lstat(e.Name())
		if err != nil {
			continue
		}
		if runnable(e.Name(), info.Mode()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func cut(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max])) + "…"
}

func absOrEmpty(dir string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// runnable says whether a file in bin/ is a command. On Windows there is no
// executable bit — what makes a file runnable from PATH is an extension in
// PATHEXT, so that is the test; anything else (a README, a .py the command
// wraps) would be offered to the agent as a command that cannot run.
func runnable(name string, mode os.FileMode) bool {
	if runtime.GOOS != "windows" {
		return mode&0o111 != 0
	}
	exts := os.Getenv("PATHEXT")
	if exts == "" {
		exts = ".COM;.EXE;.BAT;.CMD"
	}
	ext := strings.ToUpper(filepath.Ext(name))
	for _, e := range strings.Split(exts, ";") {
		if ext != "" && strings.EqualFold(strings.TrimSpace(e), ext) {
			return true
		}
	}
	return false
}
