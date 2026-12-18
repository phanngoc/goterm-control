package plugins

import (
	"sync/atomic"
)

// Project trust: one decision per (project, plugin), for every agent, held
// in the shared database (coord: project_plugin_trust) and tied to the
// plugin's Fingerprint. This package does not open that database. A process
// that has it installs a TrustLookup once (SetTrustLookup); every Load then
// asks it about the turn's folder.
//
// The rule, in a turn inside a project:
//   - a project plugin runs code only when the project trusts it and the
//     fingerprint still matches. The agent's own trust list, which is by name,
//     does not reach it: trusting "game-studio" must not trust every plugin
//     of that name in every repo (plugins/plugin-theo-du-an.md §1.4).
//   - a plugin from the agent's own folder — installed from a URL, or in a
//     repo checked out there — runs code when the project trusts it, or when
//     the agent trusts it as before: it is the agent's, not the project's.
//
// Outside every project, with no lookup installed, or when the lookup fails,
// trust is the agent's list by name, as it always was.

// ProjectTrust is what one project trusts.
type ProjectTrust struct {
	// Project is the project's room id.
	Project string
	// Plugins maps a plugin's name to the fingerprint it was trusted at.
	Plugins map[string]string
}

// TrustLookup finds the project a folder is in and what it trusts. A folder
// in no project is nil, nil. An error means the answer is unknown — the
// loader then falls back to each agent's own trust list.
type TrustLookup func(dir string) (*ProjectTrust, error)

var trustLookup atomic.Pointer[TrustLookup]

// SetTrustLookup installs how this process reads project trust; nil removes
// it. Set once, at start, by whatever opened the shared database.
func SetTrustLookup(f TrustLookup) {
	if f == nil {
		trustLookup.Store(nil)
		return
	}
	trustLookup.Store(&f)
}

// projectTrustFor asks the installed lookup about a turn's folder.
func projectTrustFor(turn string) (*ProjectTrust, error) {
	p := trustLookup.Load()
	if p == nil || turn == "" {
		return nil, nil
	}
	return (*p)(turn)
}

// Where a plugin's right to run code came from (Plugin.TrustedBy).
const (
	TrustedByProject = "project" // its project's trust, fingerprint matched
	TrustedByAgent   = "agent"   // the agent's own trust list, by name
)

// NeedsTrust says the plugin brings code that only runs once trusted. A bin
// folder counts even when nothing in it looks runnable today: it goes on
// PATH all the same, and what is runnable is up to the OS.
func (p *Plugin) NeedsTrust() bool {
	return p.Scope != ScopeAgent && p.Kind == KindPlugin && (p.runsCode() || p.BinDir != "")
}

// decideTrust settles p.TrustedBy, p.Untrusted and, where a project row
// exists, p.Fingerprint and p.TrustStale.
func decideTrust(p *Plugin, st State, pt *ProjectTrust) {
	if !p.NeedsTrust() {
		return
	}
	if pt != nil && (p.Scope == ScopeProject || p.Scope == ScopeInstalled) {
		p.TrustProject = pt.Project
		if want, ok := pt.Plugins[p.Name]; ok {
			fp, err := Fingerprint(p.Dir)
			p.Fingerprint = fp
			switch {
			case err == nil && fp == want:
				p.TrustedBy = TrustedByProject
			case err == nil && p.Scope == ScopeProject && !p.inAgentFolder:
				// The project trusted this, its own plugin, and the code
				// moved. A plugin of the agent's that only shares the name is
				// a different plugin, not a stale one.
				p.TrustStale = true
			}
		}
		if p.TrustedBy == "" && (p.Scope == ScopeInstalled || p.inAgentFolder) && st.trusted(p.Name) {
			p.TrustedBy = TrustedByAgent
		}
	} else if st.trusted(p.Name) {
		p.TrustedBy = TrustedByAgent
	}
	p.Untrusted = p.TrustedBy == ""
}
