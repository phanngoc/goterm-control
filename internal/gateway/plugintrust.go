package gateway

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/vault"
)

// Project plugin trust (coord v40, v41), the glue between the shared database and
// the plugin loader: plugins.Load asks about a folder, this answers from
// project_plugin_trust. See internal/plugins/trust.go for the rule.

// PluginTrustLookup reads project trust from db, for plugins.SetTrustLookup.
func PluginTrustLookup(db *coord.DB) plugins.TrustLookup {
	return func(dir string) (*plugins.ProjectTrust, error) {
		c, err := db.ProjectForDir(dir)
		if err != nil || c == nil {
			return nil, err
		}
		rows, err := db.ProjectPluginTrust(c.ID)
		if err != nil {
			return nil, err
		}
		pt := &plugins.ProjectTrust{Project: c.ID, Plugins: map[string]string{}, About: map[string]plugins.TrustRecord{},
			Owner: c.WorkspaceID == coord.DefaultWorkspaceID}
		labels := map[string]string{} // one account read per person, not per plugin
		for _, r := range rows {
			by, ok := labels[r.TrustedBy]
			if !ok {
				by = trustedByLabel(db, r.TrustedBy)
				labels[r.TrustedBy] = by
			}
			pt.Plugins[r.Plugin] = r.Fingerprint
			pt.About[r.Plugin] = plugins.TrustRecord{By: by, At: r.TrustedAt, Notified: r.NotifiedFingerprint}
		}
		pt.Config = projectPluginSettings(db, c.ID)
		return pt, nil
	}
}

// projectPluginSettings reads a project's plugin settings for a load,
// secrets opened. A setting that cannot be read is left out and logged: the
// plugin then runs on the agent's value or its default, as it did before the
// project set one, and the trust that came with the same lookup still holds.
func projectPluginSettings(db *coord.DB, channelID string) map[string]map[string]plugins.ConfigValue {
	rows, err := db.ProjectPluginConfig(channelID)
	if err != nil {
		log.Printf("plugins: settings of %s: %v", channelID, err)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	out := map[string]map[string]plugins.ConfigValue{}
	for _, r := range rows {
		v := r.Value
		if r.Secret {
			if v, err = openPluginSecret(db, r); err != nil {
				log.Printf("plugins: %s setting %s of %s: %v", channelID, r.Key, r.Plugin, err)
				continue
			}
		}
		if out[r.Plugin] == nil {
			out[r.Plugin] = map[string]plugins.ConfigValue{}
		}
		out[r.Plugin][r.Key] = plugins.ConfigValue{Value: v, Secret: r.Secret}
	}
	return out
}

// pluginKeyrings holds one vault keyring per database path: the key is read
// once per process, not on every turn's load.
var pluginKeyrings sync.Map // coord path → *vault.Keyring

func pluginKeyring(db *coord.DB) (*vault.Keyring, error) {
	if k, ok := pluginKeyrings.Load(db.Path()); ok {
		return k.(*vault.Keyring), nil
	}
	k, err := vault.KeyringBeside(db.Path())
	if err != nil {
		return nil, fmt.Errorf("vault key: %w", err)
	}
	pluginKeyrings.Store(db.Path(), k)
	return k, nil
}

// pluginSecretContext binds a sealed setting to its row: a value copied onto
// another project, plugin or key does not open there.
func pluginSecretContext(channelID, plugin, key string) string {
	return "plugin-config:" + channelID + "/" + plugin + "/" + key
}

func sealPluginSecret(db *coord.DB, channelID, plugin, key, value string) (string, error) {
	k, err := pluginKeyring(db)
	if err != nil {
		return "", err
	}
	return k.Seal(pluginSecretContext(channelID, plugin, key), value)
}

func openPluginSecret(db *coord.DB, r coord.PluginSetting) (string, error) {
	k, err := pluginKeyring(db)
	if err != nil {
		return "", err
	}
	return k.Open(pluginSecretContext(r.ChannelID, r.Plugin, r.Key), r.Value)
}

// trustedByLabel is who trusted a plugin, as the room reads it: a name, not
// an @mention — the notice must not ping whoever trusted it months ago.
func trustedByLabel(db *coord.DB, by string) string {
	if from, ok := strings.CutPrefix(by, "migrated:"); ok {
		return "trust cũ của " + from
	}
	if a, err := db.AccountByID(by); err == nil && a.Username != "" {
		return a.Username
	}
	return by
}

// PluginsAuthor signs what the plugin system says in a room, the way "bop"
// signs a business rule's lines: a name, not an agent that answers.
const PluginsAuthor = "plugins"

// AnnounceStaleTrust is the stale-trust listener: it tells the project's room,
// once per trust, that a plugin it trusted changed code and is off until
// trusted again. Several gateways load the same plugin at once; the claim in
// the shared database lets exactly one of them speak.
//
// The line is posted as a record (Mirror), the way a business rule's is: it
// mentions nobody and wakes nobody, and an error from PostMessage then means
// the line was not written, so handing the claim back cannot post it twice.
func AnnounceStaleTrust(db *coord.DB) func(plugins.StaleTrust) {
	return func(s plugins.StaleTrust) {
		ok, err := db.ClaimPluginTrustNotice(s.Project, s.Plugin, s.Trusted, s.Now)
		if err != nil {
			log.Printf("plugins: %s in %s changed code; telling the room: %v", s.Plugin, s.Project, err)
			return
		}
		if !ok {
			return
		}
		if _, _, err := db.PostMessage(coord.NewChannelMessage{
			ChannelID: s.Project, AuthorKind: coord.MemberAgent, AuthorID: PluginsAuthor,
			Body: StaleTrustMessage(s), Mirror: true,
		}); err != nil {
			log.Printf("plugins: %s in %s changed code; telling the room: %v", s.Plugin, s.Project, err)
			// Hand the claim back: the next load tries again.
			if rerr := db.ReleasePluginTrustNotice(s.Project, s.Plugin, s.Now); rerr != nil {
				log.Printf("plugins: release notice %s/%s: %v", s.Project, s.Plugin, rerr)
			}
			return
		}
		log.Printf("plugins: %s in %s changed code since it was trusted; told the room", s.Plugin, s.Project)
	}
}

// StaleTrustMessage is the line a project's room gets when a plugin it
// trusted changed code.
func StaleTrustMessage(s plugins.StaleTrust) string {
	return fmt.Sprintf("⚠️ %s đổi code, cần trust lại: `bomclaw plugins trust %s --project %s`\n\n"+
		"%s. Đến khi trust lại, agent trong phòng này vẫn có skill của %s nhưng không có lệnh, env và MCP server của nó. "+
		"Owner hoặc admin của workspace chạy lệnh trên trong terminal của mình.",
		s.Plugin, s.Plugin, s.Project, upperFirst(s.Reason), s.Plugin)
}

func upperFirst(s string) string {
	for i, r := range s {
		return strings.ToUpper(string(r)) + s[i+len(string(r)):]
	}
	return s
}

// InstallPluginTrust makes this process's plugin loads read project trust
// from db, after moving the agents' old trust lists over once. Every process
// that has the shared database open and loads plugins calls it at start.
func InstallPluginTrust(db *coord.DB) {
	if db == nil {
		return
	}
	plugins.SetTrustLookup(PluginTrustLookup(db))
	plugins.SetStaleTrustListener(AnnounceStaleTrust(db))
	added, err := MigratePluginTrust(db)
	if err != nil {
		log.Printf("plugins: moving trust to projects: %v", err)
	}
	for _, t := range added {
		log.Printf("plugins: %s trusted in %s from the agents' old trust lists (%s)", t.Plugin, t.ChannelID, t.TrustedBy)
	}
}

// ErrNotProjectAdmin refuses a trust decision from someone who may not make it.
var ErrNotProjectAdmin = errors.New("only an owner or admin of the project's workspace may trust its plugins")

// ResolveProject finds the project room a person means: a room id, a room's
// name, or a folder inside a project.
func ResolveProject(db *coord.DB, ref string) (*coord.Channel, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("which project? pass a room id or a project folder")
	}
	if st, err := os.Stat(ref); err == nil && st.IsDir() {
		abs, _ := filepath.Abs(ref)
		c, err := db.ProjectForDir(abs)
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, fmt.Errorf("%s is not inside any project's folder", abs)
		}
		return c, nil
	}
	for _, id := range []string{ref, "ch_" + strings.TrimPrefix(ref, "#")} {
		if c, err := db.GetChannel(id); err == nil {
			if c.Workspace == "" {
				return nil, fmt.Errorf("%s has no project folder, so it has no plugins to trust", c.ID)
			}
			if !c.ArchivedAt.IsZero() {
				return nil, fmt.Errorf("%s is archived", c.ID)
			}
			return c, nil
		}
	}
	return nil, fmt.Errorf("%q is neither a project folder nor a room", ref)
}

// canTrustIn says whether account by may decide trust for c's plugins.
func canTrustIn(db *coord.DB, c *coord.Channel, by string) error {
	if strings.TrimSpace(by) == "" {
		return ErrNotProjectAdmin
	}
	role, err := db.WorkspaceRole(c.WorkspaceID, coord.MemberUser, by)
	if err != nil {
		return err
	}
	if !coord.CanManage(role) {
		return fmt.Errorf("%w (%s is %q in %s)", ErrNotProjectAdmin, by, orNoRole(role), c.WorkspaceID)
	}
	return nil
}

func orNoRole(r string) string {
	if r == "" {
		return "not a member"
	}
	return r
}

// ErrTrustCodeChanged refuses a trust in code other than the code the person
// was shown: the plugin changed between the panel listing it and the click.
var ErrTrustCodeChanged = errors.New("the plugin's code changed since it was shown — look at it again before trusting it")

// TrustPluginForProject records that the project ref trusts its plugin name
// as it is now, for every agent: one row, the plugin's current fingerprint.
// by is the account deciding. The plugin is looked for in the project's
// folder, then among agentWS's installed plugins ("" = the project only).
func TrustPluginForProject(db *coord.DB, ref, name, by, agentWS string) (*coord.PluginTrust, error) {
	return TrustPluginForProjectAt(db, ref, name, by, agentWS, "")
}

// TrustPluginForProjectAt is TrustPluginForProject held to the code the
// person saw: shown is the fingerprint they were shown, and a plugin whose
// code is no longer that is refused with ErrTrustCodeChanged. "" trusts the
// code as it is (the CLI, where the person is looking at it).
func TrustPluginForProjectAt(db *coord.DB, ref, name, by, agentWS, shown string) (*coord.PluginTrust, error) {
	c, err := ResolveProject(db, ref)
	if err != nil {
		return nil, err
	}
	if err := canTrustIn(db, c, by); err != nil {
		return nil, err
	}
	// Quiet: whoever is trusting it again needs no "trust it again" line.
	// Scoped, so the machine library is looked in too: a plugin the project
	// declares by source lives there, whether or not the flag is on yet.
	// Every plugin the unscoped load finds, this one finds the same.
	p := plugins.Load(agentWS, c.Workspace, plugins.Quiet(), plugins.ProjectScoped(true)).Find(name)
	switch {
	case p == nil:
		return nil, fmt.Errorf("no plugin %q in %s (%s)", name, c.ID, c.Workspace)
	case p.Dir == "":
		return nil, fmt.Errorf("%s has no copy this project's turns load: %s", name, strings.Join(p.Reasons, "; "))
	case p.Kind != plugins.KindPlugin || p.Status == plugins.Broken:
		return nil, fmt.Errorf("%s is not a plugin that can run code here", name)
	case p.Scope == plugins.ScopeAgent:
		return nil, fmt.Errorf("%s is the agent's own plugin, which needs no trust", name)
	case !p.NeedsTrust():
		return nil, fmt.Errorf("%s brings no commands, MCP servers, env or hooks — there is nothing to trust", name)
	}
	fp, err := plugins.Fingerprint(p.Dir)
	if err != nil {
		return nil, err
	}
	if shown != "" && fp != shown {
		return nil, fmt.Errorf("%w (shown %s, now %s)", ErrTrustCodeChanged, shortFingerprint(shown), shortFingerprint(fp))
	}
	if err := migratedBeforeDeciding(db); err != nil {
		return nil, err
	}
	t := coord.PluginTrust{ChannelID: c.ID, Plugin: name, Fingerprint: fp, TrustedBy: by}
	if err := db.TrustProjectPlugin(t); err != nil {
		return nil, err
	}
	return &t, nil
}

// UntrustPluginForProject withdraws a project's trust in a plugin. Returns
// the project and whether there was a trust to withdraw.
func UntrustPluginForProject(db *coord.DB, ref, name, by string) (*coord.Channel, bool, error) {
	c, err := ResolveProject(db, ref)
	if err != nil {
		return nil, false, err
	}
	if err := canTrustIn(db, c, by); err != nil {
		return nil, false, err
	}
	if err := migratedBeforeDeciding(db); err != nil {
		return nil, false, err
	}
	gone, err := db.UntrustProjectPlugin(c.ID, name)
	return c, gone, err
}

// pluginTrustMigratedKey marks, in meta, that the agents' old trust lists
// have been moved into project trust on this database.
const pluginTrustMigratedKey = "plugin_trust_migrated"

// MigratePluginTrust moves trust by name into trust by project, once per
// database: every plugin that some agent's plugins.yaml trusts by name, and
// that sits in a project's folder now, becomes that project's trust at its
// current fingerprint — for every agent, the way trust works from now on.
//
// Only projects of the default workspace. Those are the owner's, where the
// names in the agents' lists were trusted. A customer workspace's repo is
// its own code: that the host agent once trusted some plugin of the same
// name is no decision about it, and its admins decide.
//
// Never overwrites a decision already in the table. Two gateways starting at
// once both run it and reach the same rows.
func MigratePluginTrust(db *coord.DB) ([]coord.PluginTrust, error) {
	if done, err := db.MetaDone(pluginTrustMigratedKey); err != nil || done {
		return nil, err
	}
	agents, err := db.ListAgents()
	if err != nil {
		return nil, err
	}
	trusters := map[string][]string{} // plugin name → agents trusting it
	for _, a := range agents {
		if a.Workspace == "" {
			continue
		}
		st, err := plugins.LoadState(a.Workspace)
		if err != nil {
			// The loader reads an unreadable state as empty: nothing of this
			// agent's was trusted, so nothing is lost by skipping it.
			log.Printf("plugins: trust migration: %s: %v", a.ID, err)
			continue
		}
		for _, name := range st.Trust {
			trusters[name] = append(trusters[name], a.ID)
		}
	}
	rooms, err := db.ListChannels("", "")
	if err != nil {
		return nil, err
	}
	var added []coord.PluginTrust
	var problems []string
	for _, c := range rooms {
		if c.Workspace == "" || c.WorkspaceID != coord.DefaultWorkspaceID {
			continue
		}
		for _, p := range plugins.Load("", c.Workspace).Plugins {
			who := trusters[p.Name]
			if len(who) == 0 || p.Kind != plugins.KindPlugin || p.Scope != plugins.ScopeProject || !p.NeedsTrust() {
				continue
			}
			fp, err := plugins.Fingerprint(p.Dir)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s/%s: %v", c.ID, p.Name, err))
				continue
			}
			sort.Strings(who)
			t := coord.PluginTrust{ChannelID: c.ID, Plugin: p.Name, Fingerprint: fp,
				TrustedBy: "migrated:" + strings.Join(who, ",")}
			ok, err := db.AddProjectPluginTrust(t)
			if err != nil {
				return added, err
			}
			if ok {
				added = append(added, t)
			}
		}
	}
	// Marked done even when a plugin could not be fingerprinted. Running
	// again would re-add every row that is missing, and a row is missing
	// because the owner untrusted it as often as because it was never there:
	// the migration must not outlive the first decision made after it. A
	// plugin it could not read is simply not trusted, and says so.
	if err := db.MarkMetaDone(pluginTrustMigratedKey); err != nil {
		return added, err
	}
	if len(problems) > 0 {
		return added, fmt.Errorf("could not fingerprint %s — not trusted; trust it again with `bomclaw plugins trust <name> --project <room>`",
			strings.Join(problems, "; "))
	}
	return added, nil
}

// migratedBeforeDeciding runs the migration, if it has not run, before a
// trust decision changes the table, so that the decision is never undone by
// a migration that runs after it.
func migratedBeforeDeciding(db *coord.DB) error {
	if _, err := MigratePluginTrust(db); err != nil {
		log.Printf("plugins: moving trust to projects: %v", err)
	}
	done, err := db.MetaDone(pluginTrustMigratedKey)
	if err != nil {
		return err
	}
	if !done {
		return errors.New("the agents' old plugin trust could not be moved to projects yet; try again")
	}
	return nil
}

// shortFingerprint is enough of a fingerprint to tell two apart in a message.
func shortFingerprint(fp string) string {
	fp = strings.TrimPrefix(fp, plugins.FingerprintPrefix)
	if len(fp) > 12 {
		fp = fp[:12]
	}
	return fp
}
