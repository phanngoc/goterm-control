package plugins

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/skills"
)

// A Loadout is what one turn loaded, for its trace: every plugin the kit
// resolved — active or not, since "why did that turn not have tool X" is
// answered by the ones that did not load — with where each came from and
// which code it ran. The trace stores it as JSON; the dashboard reads it.
type Loadout struct {
	Plugins []LoadedPlugin `json:"plugins"`
	Errors  []string       `json:"errors,omitempty"`
}

// Where a plugin came from (LoadedPlugin.Source), in the words of plan
// plugins/plugin-theo-du-an.md §3.1.
const (
	// SourceCore ships with bomclaw and loads in every turn.
	SourceCore = "core"
	// SourceLibrary ships with bomclaw for the projects that want it, or
	// was installed from git.
	SourceLibrary = "library"
	// SourceRepo came with the project's repo (.agents/plugins, plugins/).
	SourceRepo = "repo"
	// SourceAgent is the agent's own: written in its workspace.
	SourceAgent = "agent"
)

// sourceCore is the core of plan §3.1. PR A (#388) brings the same list as
// plugins.Core(); once it is on main this gives way to IsCore.
var sourceCore = []string{"artifacts", "browser", "channels", "plugins", "projects", "wiki"}

// LoadedPlugin is one plugin of a Loadout.
type LoadedPlugin struct {
	Name    string   `json:"name"`
	Kind    Kind     `json:"kind"`
	Source  string   `json:"source"`
	Status  Status   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
	Version string   `json:"version,omitempty"`
	// Fingerprint is the plugin's code fingerprint — the one a project's
	// trust is tied to — for every plugin with a manifest, trusted or not.
	Fingerprint      string `json:"fingerprint,omitempty"`
	FingerprintError string `json:"fingerprint_error,omitempty"`
	// NeedsTrust: it brings code that runs only once trusted. Trusted says
	// it had that trust in this turn, TrustedBy from where.
	NeedsTrust      bool   `json:"needs_trust,omitempty"`
	Trusted         bool   `json:"trusted,omitempty"`
	TrustedBy       string `json:"trusted_by,omitempty"`
	TrustProject    string `json:"trust_project,omitempty"`
	UntrustedReason string `json:"untrusted_reason,omitempty"`
	// Edited: the agent's copy of a bundled plugin no longer matches the
	// bundled SKILL.md, which the fingerprint does not cover.
	Edited   bool `json:"edited,omitempty"`
	Skills   int  `json:"skills,omitempty"`
	Commands int  `json:"commands,omitempty"`
	Hooks    int  `json:"hooks,omitempty"`
	// MCPServers are the servers it declares; MCPStatus and MCPTools are
	// what the CLI reported once it started them (SetMCP) — absent when the
	// backend does not say, or the server was never started.
	MCPServers []string          `json:"mcp_servers,omitempty"`
	MCPStatus  map[string]string `json:"mcp_status,omitempty"`
	MCPTools   *int              `json:"mcp_tools,omitempty"`
	Dir        string            `json:"dir,omitempty"`
}

// Loadout describes the kit for a trace. Never fails: a fingerprint that
// cannot be computed is said in FingerprintError. A nil kit is an empty
// loadout.
func (k *Kit) Loadout() *Loadout {
	l := &Loadout{Plugins: []LoadedPlugin{}}
	if k == nil {
		return l
	}
	l.Errors = append(l.Errors, k.Errors...)
	for _, p := range k.Plugins {
		lp := LoadedPlugin{
			Name: p.Name, Kind: p.Kind, Source: p.Source(), Status: p.Status,
			Reasons: p.Reasons, Version: p.Version, Fingerprint: p.Fingerprint,
			NeedsTrust: p.NeedsTrust(), TrustedBy: p.TrustedBy, TrustProject: p.TrustProject,
			UntrustedReason: p.UntrustedReason, Skills: len(p.SkillList),
			Commands: len(p.Commands), Hooks: len(p.HookList), Dir: p.Dir,
		}
		lp.Trusted = lp.NeedsTrust && !p.Untrusted && p.TrustedBy != ""
		if p.Kind == KindPlugin && p.Status != Broken && lp.Fingerprint == "" {
			if fp, err := Fingerprint(p.Dir); err == nil {
				lp.Fingerprint = fp
			} else {
				lp.FingerprintError = err.Error()
			}
		}
		for name := range p.Servers {
			lp.MCPServers = append(lp.MCPServers, name)
		}
		sort.Strings(lp.MCPServers)
		lp.Edited = p.editedDefault()
		l.Plugins = append(l.Plugins, lp)
	}
	return l
}

// Source says where the plugin came from: SourceCore, SourceLibrary,
// SourceRepo or SourceAgent.
func (p *Plugin) Source() string {
	switch {
	case p.Scope == ScopeProject:
		return SourceRepo
	case p.Scope == ScopeInstalled:
		return SourceLibrary
	case p.bundled() && contains(sourceCore, p.Name):
		return SourceCore
	case p.bundled():
		return SourceLibrary
	}
	return SourceAgent
}

// bundled: the agent's copy of a plugin that ships with bomclaw.
func (p *Plugin) bundled() bool {
	if p.Kind != KindPlugin || p.Scope != ScopeAgent {
		return false
	}
	_, err := skills.DefaultManifest(p.Name)
	return err == nil
}

// editedDefault compares a bundled plugin's SKILL.md with the bundled one,
// as the plugins hub does for its Edited mark.
func (p *Plugin) editedDefault() bool {
	if !p.bundled() {
		return false
	}
	orig, err := skills.Default(p.Name)
	if err != nil {
		return false // MCP-only: nothing an agent revises
	}
	body, err := os.ReadFile(filepath.Join(p.Dir, skills.File))
	if err != nil {
		return false
	}
	return !bytes.Equal(bytes.TrimSpace(body), bytes.TrimSpace(orig))
}

// SetMCP records what the CLI said when it came up: each server's status
// ("connected", "failed", …) and the tools it offers, named
// mcp__<server>__<tool>. owner maps a server to its plugin (Kit.Owner).
func (l *Loadout) SetMCP(status map[string]string, tools []string, owner map[string]string) {
	if l == nil {
		return
	}
	byPlugin := map[string]int{}
	has := map[string]bool{}
	for server, plugin := range owner {
		has[plugin] = true
		// Manifests allow [a-z0-9_-] in a server's name, which the CLI
		// keeps as is in its tools' names.
		prefix := "mcp__" + server + "__"
		for _, t := range tools {
			if strings.HasPrefix(t, prefix) {
				byPlugin[plugin]++
			}
		}
	}
	for i := range l.Plugins {
		lp := &l.Plugins[i]
		if !has[lp.Name] {
			continue
		}
		n := byPlugin[lp.Name]
		lp.MCPTools = &n
		for _, server := range lp.MCPServers {
			if s, ok := status[server]; ok {
				if lp.MCPStatus == nil {
					lp.MCPStatus = map[string]string{}
				}
				lp.MCPStatus[server] = s
			}
		}
	}
}
