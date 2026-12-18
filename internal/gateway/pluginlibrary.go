package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/skills"
)

// The plugin library: every plugin on this machine, one row per name.
//
// Once plugins go with projects (plans/plugin-theo-du-an.md §4.2) the
// question people bring is no longer "what can this agent do" — that is
// plugins.list, the hub's other view — but "what is there, which projects use
// it, and whose copy has drifted". So a row says where a plugin comes from,
// every copy of it (one per agent, one per project repo that carries it),
// the projects that use it — found from their bomclaw.json and their repo,
// with how it loads there for each agent — and which copies differ.
//
// Like the hub it reads workspaces and project folders directly, so the
// dashboard answers while every gateway is down; and every status comes from
// plugins.Load, the call a turn makes.

// Library is the machine's plugins, as the library page shows them.
type Library struct {
	// Scoped is plugins.project_scoped: false means a project's "plugins"
	// list is recorded but turns do not follow it yet — an agent's plugins
	// still load everywhere.
	Scoped   bool            `json:"scoped"`
	Core     []string        `json:"core"`
	Agents   []LibraryAgent  `json:"agents"`
	Plugins  []LibraryPlugin `json:"plugins"`
	Warnings []string        `json:"warnings,omitempty"`
}

// LibraryAgent is an agent whose toolkit the library read.
type LibraryAgent struct {
	AgentID  string `json:"agent_id"`
	Online   bool   `json:"online"`
	Provider string `json:"provider,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Library tiers (plan §3.1).
const (
	TierCore    = "core"    // every turn loads it
	TierLibrary = "library" // on the machine; loads where a project turns it on
	TierProject = "project" // lives in a project's repo; loads only there
)

// LibraryPlugin is one plugin name and every copy of it.
type LibraryPlugin struct {
	Name        string       `json:"name"`
	Kind        plugins.Kind `json:"kind"`
	Description string       `json:"description,omitempty"`
	Tier        string       `json:"tier"`
	// Bundled: a default of this name ships with bomclaw; each agent got a
	// copy, and Copies[].Original says whose copy still matches it.
	Bundled bool          `json:"bundled,omitempty"`
	Copies  []LibraryCopy `json:"copies"`
	// UsedIn: the projects that use it, each with how and with what a turn
	// of each agent there makes of it.
	UsedIn []LibraryUse `json:"used_in"`
	// Global: agents that mark it global, loading it in every turn of theirs
	// once plugins.project_scoped is on.
	Global []string `json:"global,omitempty"`
	// Variants: how many different contents its copies have. More than one
	// is drift — somebody changed one copy and not the others.
	Variants int `json:"variants"`
}

// LibraryCopy is one copy of a plugin: an agent's, or a project repo's.
type LibraryCopy struct {
	// AgentID: the agent whose workspace holds it; empty for a repo's copy,
	// which HubPlugin.Project names.
	AgentID string `json:"agent_id,omitempty"`
	HubPlugin
	// Variant numbers the different contents among the copies, from 1, in
	// the order they are listed; 0 when the folder could not be read whole.
	Variant int `json:"variant,omitempty"`
	// Original: a bundled plugin's copy that still matches what ships.
	// Changes says what differs when it does not.
	Original bool     `json:"original,omitempty"`
	Changes  []string `json:"changes,omitempty"`
}

// How a project uses a plugin.
const (
	UseRepo     = "repo"     // its repo carries it (.agents/plugins, plugins/)
	UseDeclared = "declared" // its bomclaw.json "plugins" names it
	UsePinned   = "pinned"   // an agent's `only:` pins it there (the old way)
)

// LibraryUse is one project using a plugin.
type LibraryUse struct {
	Project ProjectRef `json:"project"`
	How     string     `json:"how"`
	// By: the agent whose pin it is (UsePinned).
	By string `json:"by,omitempty"`
	// Source and Ref: where a declared entry says to get it from.
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref,omitempty"`
	// File: the bomclaw.json that declares it (UseDeclared) — the room's
	// own, or the nearest one above it when the room is inside a repo.
	File string `json:"file,omitempty"`
	// Agents: the plugin in a turn of each agent in this project.
	Agents []LibraryAgentStatus `json:"agents,omitempty"`
}

// LibraryAgentStatus is a plugin as one agent's turn in a project loads it.
// An empty Status: that turn has no plugin of this name at all.
type LibraryAgentStatus struct {
	AgentID         string         `json:"agent_id"`
	Status          plugins.Status `json:"status,omitempty"`
	Reasons         []string       `json:"reasons,omitempty"`
	Untrusted       bool           `json:"untrusted,omitempty"`
	TrustedBy       string         `json:"trusted_by,omitempty"`
	UntrustedReason string         `json:"untrusted_reason,omitempty"`
}

func handlePluginsLibrary(deps Deps, _ json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	agents, err := deps.Coord.ListAgents()
	if err != nil {
		return nil, err
	}
	return json.Marshal(buildLibrary(agents, projectRooms(deps)))
}

// buildLibrary loads every agent's standing kit and its kit in every project
// — the same loads plugins.list makes — and turns them around by plugin.
func buildLibrary(agents []coord.Agent, projects []coord.Channel) Library {
	lib := Library{Scoped: plugins.ProjectScopedDefault(), Core: plugins.Core(),
		Agents: []LibraryAgent{}, Plugins: []LibraryPlugin{}}
	rows := map[string]*LibraryPlugin{}
	row := func(name string, kind plugins.Kind, desc string) *LibraryPlugin {
		r := rows[name]
		if r == nil {
			r = &LibraryPlugin{Name: name, Kind: kind, Copies: []LibraryCopy{}, UsedIn: []LibraryUse{}}
			rows[name] = r
		}
		if r.Description == "" {
			r.Description = desc
		}
		return r
	}

	type agentKit struct {
		id, ws string
		st     plugins.State
	}
	var kits []agentKit
	for _, a := range agents {
		la := LibraryAgent{AgentID: a.ID, Online: a.Online, Provider: a.Provider}
		if a.Workspace == "" {
			la.Error = "no workspace registered — it has not started since workspaces were recorded"
			lib.Agents = append(lib.Agents, la)
			continue
		}
		lib.Agents = append(lib.Agents, la)
		st, _ := plugins.LoadState(a.Workspace)
		kits = append(kits, agentKit{a.ID, a.Workspace, st})
		k := plugins.Load(a.Workspace, "")
		for _, e := range k.Errors {
			lib.Warnings = append(lib.Warnings, a.ID+": "+e)
		}
		for _, p := range k.Plugins {
			h := standingRow(a.Workspace, p, st, projects)
			r := row(p.Name, p.Kind, p.Description)
			r.Copies = append(r.Copies, LibraryCopy{AgentID: a.ID, HubPlugin: h})
			for _, ref := range h.Only {
				r.UsedIn = append(r.UsedIn, LibraryUse{Project: ref, How: UsePinned, By: a.ID})
			}
		}
		for _, name := range st.Global {
			if r := rows[name]; r != nil {
				r.Global = append(r.Global, a.ID)
			}
		}
		// A pin outlives its plugin: plugins.yaml still names it, nothing
		// loads it, and nothing else would ever say so.
		for name, dirs := range st.Only {
			if k.Find(name) != nil {
				continue
			}
			names := make([]string, len(dirs))
			for i, d := range dirs {
				names[i] = projectRef(d, projects).Name
			}
			lib.Warnings = append(lib.Warnings, fmt.Sprintf("%s: plugins.yaml ghim %q vào %s, nhưng agent không còn plugin này",
				a.ID, name, strings.Join(names, ", ")))
		}
	}

	for _, c := range projects {
		ref := projectRef(c.Workspace, projects)
		loads := make(map[string]*plugins.Kit, len(kits))
		for _, ak := range kits {
			loads[ak.id] = plugins.Load(ak.ws, c.Workspace)
		}
		statuses := func(name string, only string) []LibraryAgentStatus {
			var out []LibraryAgentStatus
			for _, ak := range kits {
				if only != "" && ak.id != only {
					continue
				}
				s := LibraryAgentStatus{AgentID: ak.id}
				if p := loads[ak.id].Find(name); p != nil {
					s.Status, s.Reasons, s.Untrusted = p.Status, p.Reasons, p.Untrusted
					s.TrustedBy, s.UntrustedReason = p.TrustedBy, p.UntrustedReason
				}
				out = append(out, s)
			}
			return out
		}

		// What the repo carries: the same folder whichever agent loads it,
		// so one copy, from the first agent's load; the trust it runs under
		// can differ by agent, and the statuses say so.
		inRepo := map[string]bool{}
		for i, ak := range kits {
			for _, p := range loads[ak.id].Plugins {
				if !p.InProjectRepo() || inRepo[p.Name] {
					continue
				}
				inRepo[p.Name] = true
				h := hubRow(p, kits[i].st)
				h.Project = &ref
				r := row(p.Name, p.Kind, p.Description)
				r.Copies = append(r.Copies, LibraryCopy{HubPlugin: h})
				r.UsedIn = append(r.UsedIn, LibraryUse{Project: ref, How: UseRepo, Agents: statuses(p.Name, "")})
			}
		}

		// The bomclaw.json a turn here obeys: the room's own, or the nearest
		// one above it when the room is a folder inside a repo — the file the
		// loader and `plugins enable --project` read, not only the room's.
		file := plugins.ProjectFileFor(c.Workspace)
		declared, err := plugins.ProjectPlugins(filepath.Dir(file))
		if err != nil {
			lib.Warnings = append(lib.Warnings, "#"+c.Name+": "+err.Error())
		}
		for _, d := range declared {
			r := row(d.Name, plugins.KindPlugin, "")
			r.UsedIn = append(r.UsedIn, LibraryUse{Project: ref, How: UseDeclared,
				Source: d.Source, Ref: d.Ref, File: file, Agents: statuses(d.Name, "")})
		}

		// A pin names a folder; when it is this project's, say what the
		// pinning agent's turn here makes of it.
		for _, r := range rows {
			for i, u := range r.UsedIn {
				if u.How == UsePinned && u.Agents == nil && samePath(u.Project.Dir, c.Workspace) {
					r.UsedIn[i].Agents = statuses(r.Name, u.By)
				}
			}
		}
	}

	bundled := map[string]bool{}
	for _, n := range skills.DefaultNames() {
		bundled[n] = true
	}
	for _, r := range rows {
		r.Bundled = bundled[r.Name]
		r.Tier = tierOf(r)
		seen := map[string]int{}
		for i := range r.Copies {
			c := &r.Copies[i]
			if r.Bundled && c.AgentID != "" {
				c.Changes = bundledChanges(c.Dir, r.Name)
				c.Original = len(c.Changes) == 0
			}
			d := contentDigest(c.Dir)
			if d == "" {
				continue
			}
			if _, ok := seen[d]; !ok {
				seen[d] = len(seen) + 1
			}
			c.Variant = seen[d]
		}
		r.Variants = len(seen)
		sort.SliceStable(r.UsedIn, func(i, j int) bool {
			a, b := r.UsedIn[i], r.UsedIn[j]
			if a.Project.Name != b.Project.Name {
				return a.Project.Name < b.Project.Name
			}
			return a.How < b.How
		})
		lib.Plugins = append(lib.Plugins, *r)
	}
	order := map[string]int{TierCore: 0, TierLibrary: 1, TierProject: 2}
	sort.Slice(lib.Plugins, func(i, j int) bool {
		a, b := lib.Plugins[i], lib.Plugins[j]
		if order[a.Tier] != order[b.Tier] {
			return order[a.Tier] < order[b.Tier]
		}
		return a.Name < b.Name
	})
	sort.Strings(lib.Warnings)
	return lib
}

// tierOf places a plugin: core by name; a plugin only project repos carry is
// the project's; anything an agent holds, or a project names without anyone
// holding it yet, is the library's.
func tierOf(r *LibraryPlugin) string {
	if plugins.IsCore(r.Name) {
		return TierCore
	}
	if len(r.Copies) == 0 {
		return TierLibrary
	}
	for _, c := range r.Copies {
		if c.AgentID != "" {
			return TierLibrary
		}
	}
	return TierProject
}

func samePath(a, b string) bool {
	return a != "" && b != "" && filepath.Clean(a) == filepath.Clean(b)
}

// bundledChanges says how an agent's copy of a bundled plugin differs from
// what ships — the files that differ, and how many it added — or nil when it
// is the original. A default ships as SKILL.md and plugin.yaml
// (skills/defaults.go); anything else in the folder is the agent's own.
func bundledChanges(dir, name string) []string {
	var out []string
	same := func(file string, orig []byte) {
		got, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(orig)) {
			out = append(out, file)
		}
	}
	shipped := map[string]bool{skills.ManifestFile: true}
	if body, err := skills.Default(name); err == nil {
		shipped[skills.File] = true
		same(skills.File, body)
	}
	if m, err := skills.DefaultManifest(name); err == nil {
		same(skills.ManifestFile, m)
	}
	added, seen := 0, 0
	_ = walkPluginFiles(dir, func(rel string, _ string) bool {
		if seen++; seen > digestMaxFiles {
			return false // counted up to the bound, like a digest
		}
		if !shipped[rel] {
			added++
		}
		return true
	})
	if added > 0 {
		out = append(out, fmt.Sprintf("+%d file", added))
	}
	return out
}

// Bounds on what one digest reads: a copy past them has no digest (variant
// unknown) rather than slowing the page down.
const (
	digestMaxFiles = 2000
	digestMaxBytes = 32 << 20
)

// contentDigest is a hash of everything in a plugin folder — skills and
// Markdown included, unlike plugins.Fingerprint, because an agent's own
// edits to its SKILL.md are exactly the drift the library shows. "" when the
// folder cannot be read whole.
func contentDigest(dir string) string {
	h := sha256.New()
	var total int64
	files := 0
	ok := true
	err := walkPluginFiles(dir, func(rel, abs string) bool {
		files++
		if files > digestMaxFiles {
			ok = false
			return false
		}
		f, err := os.Open(abs)
		if err != nil {
			ok = false
			return false
		}
		defer f.Close()
		fmt.Fprintf(h, "%s\x00", rel)
		n, err := io.Copy(h, io.LimitReader(f, digestMaxBytes-total+1))
		total += n
		if err != nil || total > digestMaxBytes {
			ok = false
			return false
		}
		h.Write([]byte{0})
		return true
	})
	if err != nil || !ok || files == 0 {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// walkPluginFiles calls fn for every regular file under a plugin folder, in
// lexical order, with its slash-separated path inside the folder. The folder
// itself may be a link (a project links a plugin it vendors); what grows by
// running it — .git, dependencies, caches — is skipped. fn returns false to
// stop.
func walkPluginFiles(dir string, fn func(rel, abs string) bool) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	stop := fmt.Errorf("stop")
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && skipDigestDir[name] {
				return filepath.SkipDir
			}
			return nil
		}
		if name == ".DS_Store" || strings.HasSuffix(name, ".pyc") {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// A linked file counts as itself; a linked folder is not walked.
			if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
				return nil
			}
		} else if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !fn(filepath.ToSlash(rel), path) {
			return stop
		}
		return nil
	})
	if err == stop {
		return nil
	}
	return err
}

var skipDigestDir = map[string]bool{
	".git": true, "node_modules": true, "__pycache__": true, ".pytest_cache": true,
	".venv": true, "venv": true, ".cache": true,
}
