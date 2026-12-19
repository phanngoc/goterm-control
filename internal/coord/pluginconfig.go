package coord

import (
	"fmt"
	"strings"
	"time"
)

// Project plugin settings (v44): a plugin's config, one value per project,
// for every agent (plans/plugin-theo-du-an.md §3.5).
//
// Settings used to live only in each agent's plugins.yaml, so the three
// agents of one project could run one plugin with three different values,
// and a person setting it had to do it three times. A row here is the
// project's value; the loader gives it to the plugin whether or not the
// agent vouches for it, and once a project sets any of a plugin's settings
// the agent's own and the gateway's environment fill in none of the rest
// (plugins.Load: open, agentVouches).
//
// A secret's value is stored sealed (vault.Keyring, by the caller): this
// table never holds one in the clear, and nothing reads it back out but the
// loader of a turn that hands it to the plugin. Plain settings are plain.
const pluginConfigSchema = `
CREATE TABLE IF NOT EXISTS project_plugin_config (
	channel_id TEXT NOT NULL,
	plugin     TEXT NOT NULL,
	key        TEXT NOT NULL,
	value      TEXT NOT NULL,
	secret     INTEGER NOT NULL DEFAULT 0,
	set_by     TEXT NOT NULL DEFAULT '',
	set_at     TEXT NOT NULL,
	PRIMARY KEY (channel_id, plugin, key)
);
`

// PluginSetting is one project's value for one setting of one plugin.
type PluginSetting struct {
	ChannelID string `json:"channel_id"`
	Plugin    string `json:"plugin"`
	Key       string `json:"key"`
	// Value is sealed when Secret: whoever stores it seals it, whoever reads
	// it opens it.
	Value  string    `json:"-"`
	Secret bool      `json:"secret"`
	SetBy  string    `json:"set_by"`
	SetAt  time.Time `json:"set_at"`
}

// SetProjectPluginConfig stores (or replaces) a project's value for a
// plugin setting; an empty value clears it.
func (db *DB) SetProjectPluginConfig(s PluginSetting) error {
	return db.SetProjectPluginConfigs([]PluginSetting{s})
}

// SetProjectPluginConfigs stores several settings at once: all of them or,
// on an error, none — a form saved halfway is a plugin running on a mix of
// old and new values.
func (db *DB) SetProjectPluginConfigs(list []PluginSetting) error {
	for _, s := range list {
		if strings.TrimSpace(s.ChannelID) == "" || strings.TrimSpace(s.Plugin) == "" || strings.TrimSpace(s.Key) == "" {
			return fmt.Errorf("plugin setting: channel, plugin and key are required")
		}
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()
	for _, s := range list {
		if s.Value == "" {
			if _, err := tx.Exec(`DELETE FROM project_plugin_config WHERE channel_id = ? AND plugin = ? AND key = ?`,
				s.ChannelID, s.Plugin, s.Key); err != nil {
				return err
			}
			continue
		}
		if s.SetAt.IsZero() {
			s.SetAt = now
		}
		if _, err := tx.Exec(`INSERT INTO project_plugin_config (channel_id, plugin, key, value, secret, set_by, set_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(channel_id, plugin, key) DO UPDATE SET
				value = excluded.value, secret = excluded.secret, set_by = excluded.set_by, set_at = excluded.set_at`,
			s.ChannelID, s.Plugin, s.Key, s.Value, boolInt(s.Secret), s.SetBy, ts(s.SetAt)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProjectPluginConfig lists one project's plugin settings, by plugin and key.
func (db *DB) ProjectPluginConfig(channelID string) ([]PluginSetting, error) {
	rows, err := db.conn.Query(`SELECT channel_id, plugin, key, value, secret, set_by, set_at
		FROM project_plugin_config WHERE channel_id = ? ORDER BY plugin, key`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PluginSetting
	for rows.Next() {
		var s PluginSetting
		var secret int
		var at string
		if err := rows.Scan(&s.ChannelID, &s.Plugin, &s.Key, &s.Value, &secret, &s.SetBy, &at); err != nil {
			return nil, err
		}
		s.Secret, s.SetAt = secret != 0, parseTS(at)
		out = append(out, s)
	}
	return out, rows.Err()
}
