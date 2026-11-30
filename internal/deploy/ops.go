package deploy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// What a provider can do besides publish. Each is optional: the ship engine
// asks, and falls back when the answer is no — a rollback on a provider that
// cannot switch versions is a rebuild of the older commit, which is slower
// and just as correct.

// Rollbacker switches PROD back to a version the provider still has, without
// building anything.
type Rollbacker interface {
	// Rollback makes version live again. message is recorded with it the way
	// a deploy's message is, so PROD can still say which commit it runs.
	Rollback(ctx context.Context, r Resolved, version, message string, log io.Writer) (*Result, error)
}

// Destroyer removes what a deploy created. Used for previews, never PROD.
type Destroyer interface {
	Destroy(ctx context.Context, r Resolved, log io.Writer) error
}

// Backuper copies the hosted database to a file on this machine.
type Backuper interface {
	// Backup writes the PROD database into dir and returns the file. A nil
	// error with an empty path means there is no database to copy yet.
	Backup(ctx context.Context, r Resolved, dir string, log io.Writer) (string, error)
	// Restore replaces the PROD database with a backup file.
	Restore(ctx context.Context, r Resolved, file string, log io.Writer) error
}

// RollbackMessage is the message a rollback to a commit carries.
func RollbackMessage(short string) string {
	if short == "" {
		return "bomclaw rollback"
	}
	return "bomclaw git " + short + ": rollback"
}

// --- Cloudflare ---------------------------------------------------------------

// Rollback creates a deployment that sends all traffic to an earlier version
// of the Worker. Cloudflare keeps versions, so nothing is rebuilt or uploaded.
func (d *Cloudflare) Rollback(ctx context.Context, r Resolved, version, message string, log io.Writer) (*Result, error) {
	if d.Client == nil || !d.Client.Creds.OK() {
		return nil, ErrNoCreds
	}
	if version == "" {
		return nil, fmt.Errorf("no Worker version to return to")
	}
	fmt.Fprintf(log, "▸ cloudflare: route 100%% of %s to version %s\n", r.Name, version)
	body := map[string]any{
		"strategy":    "percentage",
		"versions":    []map[string]any{{"version_id": version, "percentage": 100}},
		"annotations": map[string]string{"workers/message": message},
	}
	if err := d.Client.do(ctx, http.MethodPost, d.Client.acct()+"/workers/scripts/"+url.PathEscape(r.Name)+"/deployments", body, nil); err != nil {
		return nil, fmt.Errorf("rollback: %w", err)
	}
	res := &Result{}
	if r.Domain != "" {
		res.URL = "https://" + r.Domain
	} else if sub, _ := d.Client.Subdomain(ctx); sub != "" {
		res.URL = fmt.Sprintf("https://%s.%s.workers.dev", r.Name, sub)
	}
	return res, nil
}

// Destroy deletes a preview's Worker.
func (d *Cloudflare) Destroy(ctx context.Context, r Resolved, log io.Writer) error {
	if d.Client == nil || !d.Client.Creds.OK() {
		return ErrNoCreds
	}
	if !r.Preview {
		return fmt.Errorf("refusing to delete %s: it is not a preview", r.Name)
	}
	fmt.Fprintf(log, "▸ cloudflare: delete Worker %s\n", r.Name)
	err := d.Client.do(ctx, http.MethodDelete, d.Client.acct()+"/workers/scripts/"+url.PathEscape(r.Name)+"?force=true", nil, nil)
	if err == errNotFound {
		fmt.Fprintf(log, "  (already gone)\n")
		return nil
	}
	return err
}

// Backup exports the project's D1 database as SQL.
func (d *Cloudflare) Backup(ctx context.Context, r Resolved, dir string, log io.Writer) (string, error) {
	if r.Database == nil {
		return "", nil
	}
	if d.Client == nil || !d.Client.Creds.OK() {
		return "", ErrNoCreds
	}
	db, err := d.Client.FindD1(ctx, r.DBName)
	if err != nil {
		return "", fmt.Errorf("database %s: %w", r.DBName, err)
	}
	if db == nil || db.NumTables == 0 {
		return "", nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	out := filepath.Join(dir, time.Now().UTC().Format("20060102-150405")+".sql")
	run := d.Run
	if run == nil {
		run = ExecRunner
	}
	env := []string{"CLOUDFLARE_API_TOKEN=" + d.Client.Creds.Token, "CLOUDFLARE_ACCOUNT_ID=" + d.Client.Creds.AccountID}
	fmt.Fprintf(log, "▸ backup: D1 %s → %s\n", r.DBName, out)
	args := append(append([]string{}, Wrangler[1:]...), "d1", "export", r.DBName, "--remote", "--output", out)
	if err := run(ctx, dir, env, log, Wrangler[0], args...); err != nil {
		_ = os.Remove(out)
		return "", fmt.Errorf("database backup failed: %w", err)
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		_ = os.Remove(out)
		return "", fmt.Errorf("database backup failed: wrangler wrote nothing to %s", out)
	}
	_ = os.Chmod(out, 0o600)
	return out, nil
}

var createTableRe = regexp.MustCompile("(?i)CREATE TABLE (?:IF NOT EXISTS )?[\"`\\[]?([A-Za-z0-9_]+)[\"`\\]]?")

// Restore replaces the D1 database's tables with a backup's.
func (d *Cloudflare) Restore(ctx context.Context, r Resolved, file string, log io.Writer) error {
	if r.Database == nil {
		return fmt.Errorf("the project declares no database")
	}
	if d.Client == nil || !d.Client.Creds.OK() {
		return ErrNoCreds
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var tables []string
	for _, m := range createTableRe.FindAllStringSubmatch(string(raw), -1) {
		if t := m[1]; !seen[t] && t != "_cf_KV" && !strings.HasPrefix(t, "sqlite_") {
			seen[t] = true
			tables = append(tables, t)
		}
	}
	if len(tables) == 0 {
		return fmt.Errorf("%s holds no tables — not restoring an empty backup", file)
	}
	tmp, err := os.MkdirTemp("", "bomclaw-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	sqlPath := filepath.Join(tmp, "restore.sql")
	if err := os.WriteFile(sqlPath, SanitizeDump(raw, tables), 0o600); err != nil {
		return err
	}
	run := d.Run
	if run == nil {
		run = ExecRunner
	}
	env := []string{"CLOUDFLARE_API_TOKEN=" + d.Client.Creds.Token, "CLOUDFLARE_ACCOUNT_ID=" + d.Client.Creds.AccountID}
	fmt.Fprintf(log, "▸ restore: %s → D1 %s (replaces %d table(s))\n", file, r.DBName, len(tables))
	args := append(append([]string{}, Wrangler[1:]...), "d1", "execute", r.DBName, "--remote", "--file", sqlPath, "--yes")
	if err := run(ctx, tmp, env, log, Wrangler[0], args...); err != nil {
		return fmt.Errorf("database restore failed: %w", err)
	}
	return nil
}

// --- Vercel -------------------------------------------------------------------

// Rollback promotes an earlier deployment back to production.
func (v *Vercel) Rollback(ctx context.Context, r Resolved, version, message string, log io.Writer) (*Result, error) {
	if ok, hint := v.Connected(); !ok {
		return nil, fmt.Errorf("%s", hint)
	}
	if version == "" {
		return nil, fmt.Errorf("no Vercel deployment to return to")
	}
	p, err := v.project(ctx, r.Name)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("vercel project %s does not exist", r.Name)
	}
	fmt.Fprintf(log, "▸ vercel: promote deployment %s to production\n", version)
	if _, err := v.json(ctx, http.MethodPost, "/v10/projects/"+url.PathEscape(p.ID)+"/promote/"+url.PathEscape(version), map[string]any{}, nil); err != nil {
		return nil, fmt.Errorf("rollback: %w", err)
	}
	res := &Result{URL: "https://" + r.Name + ".vercel.app"}
	if r.Domain != "" {
		res.URL = "https://" + r.Domain
	}
	return res, nil
}

// --- backup files -------------------------------------------------------------

// BackupFile is one kept copy of a PROD database.
type BackupFile struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	At    string `json:"at"`
}

// Backups lists a project's kept copies, newest first.
func Backups(dir string) []BackupFile {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []BackupFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, BackupFile{Path: filepath.Join(dir, e.Name()), Name: e.Name(), Bytes: info.Size(),
			At: info.ModTime().UTC().Format(time.RFC3339)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

// PruneBackups keeps the newest keep copies.
func PruneBackups(dir string, keep int) {
	all := Backups(dir)
	for i := keep; i < len(all); i++ {
		_ = os.Remove(all[i].Path)
	}
}
