package plugins

import (
	"sync/atomic"
	"time"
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
//   - a plugin from the machine library (library.go) runs code only when the
//     project trusts it: the project's bomclaw.json put it there. The library
//     is read in the owner's rooms only (ProjectTrust.Owner): outside a
//     project, in a guest workspace's, or when the lookup fails, it is not
//     there at all.
//
// Outside every project, with no lookup installed, or when the lookup fails,
// trust is the agent's list by name, as it always was — the library aside.

// ProjectTrust is what one project trusts.
type ProjectTrust struct {
	// Project is the project's room id.
	Project string
	// Plugins maps a plugin's name to the fingerprint it was trusted at.
	Plugins map[string]string
	// About tells, by plugin name, who trusted it and when, and what the room
	// has been told since. Optional: without it a stale trust is still
	// untrusted, only its reason is vaguer.
	About map[string]TrustRecord
	// Config holds the project's plugin settings, by plugin name then key,
	// secrets opened (coord: project_plugin_config). They sit above the
	// agent's own plugins.yaml values in every turn inside the project, so
	// every agent runs a plugin with the same settings (plan §3.5); and
	// unlike those they reach a plugin the agent does not vouch for.
	Config map[string]map[string]ConfigValue
	// Owner says the project is one of the machine owner's — a room of the
	// default workspace. Only its turns read the machine library: the owner
	// fills it, private sources included, and a guest workspace's turn must
	// not see what they installed (review #396 I5).
	Owner bool
}

// ConfigValue is one setting a project stored. Secret is how it was stored:
// a value saved as a secret stays one whatever the plugin's manifest says
// now — a manifest edited to drop `secret: true` must not turn the
// project's key into prompt text.
type ConfigValue struct {
	Value  string
	Secret bool
}

// TrustRecord is the story of one project trust, for people.
type TrustRecord struct {
	By string    // who trusted it, as a person reads it
	At time.Time // when
	// Notified is the changed fingerprint the project's room was told about
	// since this trust, "" while it has not been: once told, the listener is
	// not called again until the plugin is trusted again.
	Notified string
}

// StaleTrust is a project plugin whose code changed after it was trusted:
// what the stale-trust listener receives.
type StaleTrust struct {
	Project string // the project's room id
	Plugin  string
	Dir     string
	Trusted string // the fingerprint the project trusted
	Now     string // the fingerprint the code has now
	By      string // who trusted it
	At      time.Time
	Reason  string // "code đổi từ lần trust … — cần trust lại"
}

var staleListener atomic.Pointer[func(StaleTrust)]

// SetStaleTrustListener installs what this process does when a load finds
// a project plugin whose code changed since it was trusted — the gateway
// tells the project's room, once (gateway/plugintrust.go). It is called from
// inside Load, at most once per plugin per load, only for a plugin the load
// turned off, and only while the project's record says the room has not been
// told since this trust (TrustRecord.Notified). nil removes it.
func SetStaleTrustListener(f func(StaleTrust)) {
	if f == nil {
		staleListener.Store(nil)
		return
	}
	staleListener.Store(&f)
}

// LoadOption adjusts one Load.
type LoadOption func(*loadOptions)

type loadOptions struct {
	quiet   bool
	scoped  *bool   // nil: the process default (SetProjectScoped)
	library *string // nil: the process default (SetLibraryDir)
}

// Quiet is a load that tells no listener what it found: neither a stale
// trust — for a caller about to act on the answer itself, trusting the plugin
// again, so the room is not told "trust it again" a moment before it is —
// nor a declared plugin the library lacks (SetLibraryListener).
func Quiet() LoadOption { return func(o *loadOptions) { o.quiet = true } }

// announceStale passes each newly stale project plugin to the listener.
func announceStale(list []*Plugin, pt *ProjectTrust) {
	f := staleListener.Load()
	if f == nil || pt == nil {
		return
	}
	for _, p := range list {
		// Only a plugin this load actually turned off: one the agent's own
		// trust still runs has nothing to announce.
		if !p.TrustStale || !p.Untrusted || p.Fingerprint == "" {
			continue
		}
		rec := pt.About[p.Name]
		if rec.Notified != "" {
			continue // told since this trust: any later change asks the same
		}
		(*f)(StaleTrust{Project: pt.Project, Plugin: p.Name, Dir: p.Dir,
			Trusted: pt.Plugins[p.Name], Now: p.Fingerprint,
			By: rec.By, At: rec.At, Reason: staleReason(rec)})
	}
}

// staleReason is UntrustedReason for a trust the code has moved away from.
func staleReason(rec TrustRecord) string {
	when := "trước"
	if !rec.At.IsZero() {
		when = rec.At.Local().Format("02/01/2006")
	}
	if rec.By != "" {
		when += " (" + rec.By + ")"
	}
	return "code đổi từ lần trust " + when + " — cần trust lại"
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
			case err == nil && (p.Library || p.Scope == ScopeProject && !p.inAgentFolder):
				// The project trusted this, its own plugin — from its repo, or
				// the library folder of the ref it declares — and the code
				// moved. A plugin of the agent's that only shares the name is
				// a different plugin, not a stale one.
				p.TrustStale = true
				p.UntrustedReason = staleReason(pt.About[p.Name])
			case err != nil:
				// Unreadable code cannot be the code that was trusted.
				p.UntrustedReason = "không tính được vân tay code: " + err.Error()
			}
		}
		if p.TrustedBy == "" && agentTrusts(p, st, pt) {
			p.TrustedBy = TrustedByAgent
		}
	} else if agentTrusts(p, st, pt) {
		p.TrustedBy = TrustedByAgent
	}
	p.Untrusted = p.TrustedBy == ""
	if !p.Untrusted {
		// The agent's own trust still runs it: nothing is off, so nothing
		// for the room to hear about.
		p.UntrustedReason = ""
		p.TrustStale = false
	}
}
