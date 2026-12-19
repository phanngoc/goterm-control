package plugins

import (
	"bytes"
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

// LoadedPlugin is one plugin of a Loadout.
type LoadedPlugin struct {
	Name    string   `json:"name"`
	Kind    Kind     `json:"kind"`
	Source  string   `json:"source"`
	Status  Status   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
	Version string   `json:"version,omitempty"`
	// Fingerprint is the plugin's code fingerprint — the one a project's
	// trust is tied to — for a plugin that needs trust and was loaded (active
	// or pending), trusted or not. A plugin that brings no code has none:
	// Edited is what tells its versions apart.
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
	// MCPServers are the servers it declares; MCPStatus is what the CLI
	// reported for each once it started them (SetMCP) — absent when the
	// backend does not say or the server was never started (untrusted).
	// MCPTools counts the tools of its servers that had come up by then
	// ("connected"), nil while none of them had a settled status: a
	// "pending" server's tools are not known yet.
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
		if lp.Fingerprint == "" && needsFingerprint(p) {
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

// needsFingerprint: a trace shows a fingerprint where trust is decided by
// one — code that needs trust, in a plugin this turn loaded. Not for a
// plugin left out of the turn, one declared but not on this machine (no
// folder: Fingerprint("") would read the gateway's own working directory),
// or one that brings no code.
func needsFingerprint(p *Plugin) bool {
	return p.Dir != "" && !p.notHere && (p.Status == Active || p.Status == Pending) && p.NeedsTrust()
}

// Source says where the plugin came from: SourceCore, SourceLibrary,
// SourceRepo or SourceAgent.
func (p *Plugin) Source() string {
	switch {
	case p.notHere:
		// Declared in bomclaw.json, not on this machine: by name it is
		// looked for in the library, with a source it is installed there.
		return SourceLibrary
	case p.Scope == ScopeProject:
		return SourceRepo
	case p.Scope == ScopeInstalled:
		return SourceLibrary
	case p.bundled() && IsCore(p.Name):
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
// as the plugins hub does for its Edited mark. It reads only what the loader
// took as the plugin's own skill (a broken plugin has none worth reading),
// only if it is a regular file, and no more than it takes to tell: a link
// to /dev/zero or a FIFO there must not stall the turn the trace is for.
func (p *Plugin) editedDefault() bool {
	if p.Status == Broken || !p.bundled() {
		return false
	}
	orig, err := skills.Default(p.Name)
	if err != nil {
		return false // MCP-only: nothing an agent revises
	}
	path := ""
	for _, s := range p.SkillList {
		if s.Dir == p.Dir && s.Path != "" {
			path = s.Path
		}
	}
	if path == "" {
		return false
	}
	// Twice the bundled text and some: a copy that long is edited whatever
	// the rest says.
	body, truncated, err := readRegular(path, int64(2*len(orig)+4096))
	if err != nil {
		return false
	}
	return truncated || !bytes.Equal(bytes.TrimSpace(body), bytes.TrimSpace(orig))
}

// SetMCP records what the CLI said when it came up: each server's status
// ("connected", "failed", …) and the tools it offers, named
// mcp__<server>__<tool>. owner maps a server to its plugin (Kit.Owner).
func (l *Loadout) SetMCP(status map[string]string, tools []string, owner map[string]string) {
	if l == nil {
		return
	}
	byPlugin := map[string]int{}
	settled := map[string]bool{} // a server of the plugin has a final status
	for server, plugin := range owner {
		st := status[server]
		if st == "" || st == "pending" {
			continue // not up yet: its tools are not in the list
		}
		settled[plugin] = true
		if st != "connected" {
			continue
		}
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
		for _, server := range lp.MCPServers {
			if s, ok := status[server]; ok && owner[server] == lp.Name {
				if lp.MCPStatus == nil {
					lp.MCPStatus = map[string]string{}
				}
				lp.MCPStatus[server] = s
			}
		}
		if settled[lp.Name] {
			n := byPlugin[lp.Name]
			lp.MCPTools = &n
		}
	}
}
