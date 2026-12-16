package coord

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// System alerts (v38): what is wrong with the platform right now, in one
// place. Every signal already existed somewhere — PROD health in its room,
// a failing schedule in the owner's Telegram, a crashlooping app on the
// Infra page, a workspace out of credit nowhere at all — and nobody looked at
// all of them. One evaluator (the dashboard process, gateway/alerts.go)
// computes the open set every few minutes and Syncs it here; an alert that
// stops being reported resolves on its own. The Infra page reads this table,
// and the owner is told once per alert, by whichever gateway claims it first.

const alertsSchema = `
CREATE TABLE IF NOT EXISTS system_alerts (
	id           TEXT PRIMARY KEY,
	source       TEXT NOT NULL,
	severity     TEXT NOT NULL,
	title        TEXT NOT NULL,
	detail       TEXT NOT NULL DEFAULT '',
	link         TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	first_seen   TEXT NOT NULL,
	last_seen    TEXT NOT NULL,
	resolved_at  TEXT NOT NULL DEFAULT '',
	notified_at  TEXT NOT NULL DEFAULT '',
	resolve_notified_at TEXT NOT NULL DEFAULT '',
	acked_at     TEXT NOT NULL DEFAULT '',
	acked_by     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS system_alerts_open ON system_alerts(resolved_at, severity);
`

// Alert severities. Bad is "something is down or about to stop"; warn is
// "look when you can". Only bad reaches the owner's Telegram.
const (
	AlertBad  = "bad"
	AlertWarn = "warn"
)

// Alert is one condition. ID is stable for the same condition (a source and
// what it is about), so the same outage seen twice is one row.
type Alert struct {
	ID          string `json:"id"`
	Source      string `json:"source"` // prod | schedule | machine | agent | cloud | credit | credential
	Severity    string `json:"severity"`
	Title       string `json:"title"`
	Detail      string `json:"detail,omitempty"`
	Link        string `json:"link,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	FirstSeen   string `json:"first_seen,omitempty"`
	LastSeen    string `json:"last_seen,omitempty"`
	ResolvedAt  string `json:"resolved_at,omitempty"`
	NotifiedAt  string `json:"notified_at,omitempty"`
	AckedAt     string `json:"acked_at,omitempty"`
	AckedBy     string `json:"acked_by,omitempty"`
}

// SyncAlerts records what one evaluation found. sources names every source
// that was evaluated: an open alert from one of them that is not in found has
// cleared and is resolved. A source that could not be evaluated this time
// (its check errored) is left out of sources, so its alerts stay as they were
// rather than flapping to resolved. A resolved alert seen again reopens, with
// a fresh first_seen and its notice and acknowledgement cleared.
func (db *DB) SyncAlerts(sources []string, found []Alert, now time.Time) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := ts(now)
	seen := map[string]bool{}
	for _, a := range found {
		if a.ID == "" || seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		if _, err := tx.Exec(`INSERT INTO system_alerts (id, source, severity, title, detail, link, workspace_id, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				severity = excluded.severity, title = excluded.title, detail = excluded.detail,
				link = excluded.link, workspace_id = excluded.workspace_id, last_seen = excluded.last_seen,
				first_seen = CASE WHEN system_alerts.resolved_at != '' THEN excluded.first_seen ELSE system_alerts.first_seen END,
				notified_at = CASE WHEN system_alerts.resolved_at != '' THEN '' ELSE system_alerts.notified_at END,
				resolve_notified_at = CASE WHEN system_alerts.resolved_at != '' THEN '' ELSE system_alerts.resolve_notified_at END,
				acked_at = CASE WHEN system_alerts.resolved_at != '' THEN '' ELSE system_alerts.acked_at END,
				acked_by = CASE WHEN system_alerts.resolved_at != '' THEN '' ELSE system_alerts.acked_by END,
				resolved_at = ''`,
			a.ID, a.Source, a.Severity, a.Title, a.Detail, a.Link, a.WorkspaceID, at, at); err != nil {
			return fmt.Errorf("alert %s: %w", a.ID, err)
		}
	}
	for _, src := range sources {
		rows, err := tx.Query(`SELECT id FROM system_alerts WHERE source = ? AND resolved_at = ''`, src)
		if err != nil {
			return err
		}
		var gone []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if !seen[id] {
				gone = append(gone, id)
			}
		}
		rows.Close()
		for _, id := range gone {
			if _, err := tx.Exec(`UPDATE system_alerts SET resolved_at = ? WHERE id = ?`, at, id); err != nil {
				return err
			}
		}
	}
	// Resolved alerts are history for a week, then gone.
	if _, err := tx.Exec(`DELETE FROM system_alerts WHERE resolved_at != '' AND resolved_at < ?`,
		ts(now.Add(-7*24*time.Hour))); err != nil {
		return err
	}
	return tx.Commit()
}

const alertCols = `id, source, severity, title, detail, link, workspace_id, first_seen, last_seen, resolved_at, notified_at, acked_at, acked_by`

func scanAlerts(rows *sql.Rows) ([]Alert, error) {
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.Source, &a.Severity, &a.Title, &a.Detail, &a.Link, &a.WorkspaceID,
			&a.FirstSeen, &a.LastSeen, &a.ResolvedAt, &a.NotifiedAt, &a.AckedAt, &a.AckedBy); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// OpenAlerts lists what is wrong now, worst first, newest first within that.
func (db *DB) OpenAlerts() ([]Alert, error) {
	rows, err := db.conn.Query(`SELECT ` + alertCols + ` FROM system_alerts WHERE resolved_at = ''
		ORDER BY CASE severity WHEN 'bad' THEN 0 ELSE 1 END, first_seen DESC`)
	if err != nil {
		return nil, err
	}
	return scanAlerts(rows)
}

// RecentlyResolved lists what cleared, newest first.
func (db *DB) RecentlyResolved(limit int) ([]Alert, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := db.conn.Query(`SELECT `+alertCols+` FROM system_alerts WHERE resolved_at != ''
		ORDER BY resolved_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scanAlerts(rows)
}

// AckAlert marks an open alert as seen by someone: it stays listed until it
// clears, but no longer counts as needing attention.
func (db *DB) AckAlert(id, by string, now time.Time) error {
	res, err := db.conn.Exec(`UPDATE system_alerts SET acked_at = ?, acked_by = ? WHERE id = ? AND resolved_at = ''`,
		ts(now), by, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("alert %s: not open", id)
	}
	return nil
}

// AlertNotice is one message for the owner: an alert that opened, or one
// that was announced and has now cleared.
type AlertNotice struct {
	Alert
	Cleared bool
}

// ClaimAlertNotices takes the notices nobody has sent yet, marking them sent
// in the same statement so two gateways never both deliver one. Only bad
// alerts are announced; an alert must have been open for minAge first, so a
// blip that clears on the next evaluation is never sent. Open means seen
// by evaluations at least minAge apart, not merely minAge of wall clock: a
// Mac asleep for the night advances the clock but evaluates nothing. A clearance is
// announced only for an alert whose opening was.
func (db *DB) ClaimAlertNotices(minAge time.Duration, now time.Time) ([]AlertNotice, error) {
	at := ts(now)
	var out []AlertNotice
	rows, err := db.conn.Query(`UPDATE system_alerts SET notified_at = ?
		WHERE resolved_at = '' AND notified_at = '' AND severity = 'bad' AND first_seen <= ?
			AND (julianday(last_seen) - julianday(first_seen)) * 86400 >= ?
		RETURNING `+alertCols, at, ts(now.Add(-minAge)), minAge.Seconds()-1)
	if err != nil {
		return nil, err
	}
	opened, err := scanAlerts(rows)
	if err != nil {
		return nil, err
	}
	for _, a := range opened {
		out = append(out, AlertNotice{Alert: a})
	}
	rows, err = db.conn.Query(`UPDATE system_alerts SET resolve_notified_at = ?
		WHERE resolved_at != '' AND notified_at != '' AND resolve_notified_at = ''
		RETURNING `+alertCols, at)
	if err != nil {
		return nil, err
	}
	cleared, err := scanAlerts(rows)
	if err != nil {
		return nil, err
	}
	for _, a := range cleared {
		out = append(out, AlertNotice{Alert: a, Cleared: true})
	}
	return out, nil
}

// Text is the notice as the owner reads it.
func (n AlertNotice) Text(dashboard string) string {
	var b strings.Builder
	if n.Cleared {
		b.WriteString("✅ Đã ổn: ")
	} else {
		b.WriteString("🔴 Cảnh báo: ")
	}
	b.WriteString(n.Title)
	if !n.Cleared && n.Detail != "" {
		b.WriteString("\n" + n.Detail)
	}
	if n.Link != "" {
		b.WriteString("\n" + strings.TrimRight(dashboard, "/") + n.Link)
	}
	return b.String()
}

// ListDeployHealth is every project's PROD monitor row.
func (db *DB) ListDeployHealth() ([]DeployHealth, error) {
	rows, err := db.conn.Query(`SELECT channel_id, status, fails, since, checked_at, error FROM deploy_health`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeployHealth
	for rows.Next() {
		var h DeployHealth
		if err := rows.Scan(&h.ChannelID, &h.Status, &h.Fails, &h.Since, &h.CheckedAt, &h.Error); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
