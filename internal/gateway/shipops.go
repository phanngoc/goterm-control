package gateway

import (
	"context"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
)

// What the ship engine does between deploys: watch PROD, and keep copies of
// its database. Both run in the process that serves the queue.

// monitorEvery is how often PROD is checked; monitorFails how many checks in
// a row have to fail before the room is told — one slow answer is not an
// outage. Vars for tests.
var (
	monitorEvery = time.Minute
	monitorFails = 3
)

// monitor checks every project that declares a health check and has a PROD,
// and says in its room when PROD stops answering and when it answers again.
//
// PROD is what bomclaw last published, or — for a site that went out another
// way, or runs on this machine — the domain the project declares. That one is
// only watched for going down once it has been seen up: a declared domain may
// never have been published at all.
func (m *EnvManager) monitor(ctx context.Context) {
	chans, err := m.coord.ListChannels("", "")
	if err != nil {
		return
	}
	for _, c := range chans {
		if c.Workspace == "" || ctx.Err() != nil {
			continue
		}
		spec, err := deploy.Read(c.Workspace)
		if err != nil || spec == nil || !spec.Health.Monitored() {
			continue
		}
		// A deploy in flight explains a blip; the health gate judges it.
		if m.coord.PendingDeployments(c.ID) > 0 {
			continue
		}
		live, _ := m.coord.LastGoodDeployment(c.ID, "", "")
		if live != nil && live.URL != "" {
			m.checkOne(ctx, c.ID, live.URL, spec)
			continue
		}
		if spec.Domain == "" || !operatorRoom(&c) {
			continue // a customer's site is never on the domain it names
		}
		url := "https://" + spec.Domain
		if m.coord.GetDeployHealth(c.ID).Status == "" {
			pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := deploy.Probe(pctx, url, spec.Health)
			cancel()
			if err != nil {
				continue
			}
		}
		m.checkOne(ctx, c.ID, url, spec)
	}
}

func (m *EnvManager) checkOne(ctx context.Context, channelID, url string, spec *deploy.Spec) {
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err := deploy.Probe(pctx, url, spec.Health)
	cancel()
	now := time.Now().UTC().Format(time.RFC3339)
	h := m.coord.GetDeployHealth(channelID)
	h.ChannelID, h.CheckedAt = channelID, now
	was := h.Status
	if err == nil {
		h.Fails, h.Error = 0, ""
		if h.Status != "up" {
			h.Status, h.Since = "up", now
		}
		_ = m.coord.SetDeployHealth(h)
		if was == "down" && spec.Notifies("up") {
			m.say(channelID, coord.Member{Kind: coord.MemberAgent, ID: "bomclaw"}, "🟢 PROD đã trả lời lại: "+url)
		}
		return
	}
	h.Fails++
	h.Error = err.Error()
	if h.Fails >= monitorFails && h.Status != "down" {
		h.Status, h.Since = "down", now
		if spec.Notifies("down") {
			m.say(channelID, coord.Member{Kind: coord.MemberAgent, ID: "bomclaw"},
				fmt.Sprintf("🔴 PROD không trả lời (%d lần kiểm tra liên tiếp): %s — %s", h.Fails, url, truncateLine(err.Error(), 200)))
		}
	}
	_ = m.coord.SetDeployHealth(h)
}

// scheduledBackups copies the PROD database of every project that asks for
// it ("database": {"backup": "daily"}) when its newest copy is too old.
func (m *EnvManager) scheduledBackups(ctx context.Context) {
	chans, err := m.coord.ListChannels("", "")
	if err != nil {
		return
	}
	for _, c := range chans {
		if c.Workspace == "" || ctx.Err() != nil {
			continue
		}
		spec, err := deploy.Read(c.Workspace)
		if err != nil || spec == nil || spec.Database == nil || spec.Database.Backup == "" || spec.Database.Backup == "off" {
			continue
		}
		every := 24 * time.Hour
		if spec.Database.Backup == "weekly" {
			every = 7 * 24 * time.Hour
		}
		if all := deploy.Backups(m.backupDir(c.ID)); len(all) > 0 {
			if t, err := time.Parse(time.RFC3339, all[0].At); err == nil && time.Since(t) < every {
				continue
			}
		}
		bctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		if _, err := m.Backup(bctx, c.ID, io.Discard); err != nil {
			log.Printf("ship: scheduled backup of %s: %v", c.ID, err)
		}
		cancel()
	}
}

// Backup copies a project's PROD database to this machine now.
func (m *EnvManager) Backup(ctx context.Context, channelID string, logw io.Writer) (*deploy.BackupFile, error) {
	c, spec, err := m.resolve(channelID)
	if err != nil {
		return nil, err
	}
	if spec == nil || spec.Database == nil {
		return nil, fmt.Errorf("%s declares no database", channelID)
	}
	prov, err := m.Provider(spec.Target)
	if err != nil {
		return nil, err
	}
	b, ok := prov.(deploy.Backuper)
	if !ok {
		return nil, fmt.Errorf("%s databases cannot be backed up by bomclaw", prov.Title())
	}
	dir := m.backupDir(c.ID)
	file, err := b.Backup(ctx, spec.Resolve(c.Workspace, c.ID), dir, logw)
	if err != nil {
		return nil, err
	}
	if file == "" {
		return nil, fmt.Errorf("PROD has no database to copy yet")
	}
	deploy.PruneBackups(dir, 14)
	for _, f := range deploy.Backups(dir) {
		if f.Path == file {
			return &f, nil
		}
	}
	return &deploy.BackupFile{Path: file}, nil
}

// Restore replaces a project's PROD database with one of its kept copies,
// after keeping a copy of what is there now.
func (m *EnvManager) Restore(ctx context.Context, channelID, name string, logw io.Writer) error {
	c, spec, err := m.resolve(channelID)
	if err != nil {
		return err
	}
	if spec == nil || spec.Database == nil {
		return fmt.Errorf("%s declares no database", channelID)
	}
	prov, err := m.Provider(spec.Target)
	if err != nil {
		return err
	}
	b, ok := prov.(deploy.Backuper)
	if !ok {
		return fmt.Errorf("%s databases cannot be restored by bomclaw", prov.Title())
	}
	var file string
	for _, f := range deploy.Backups(m.backupDir(c.ID)) {
		if f.Name == name || f.Path == name {
			file = f.Path
		}
	}
	if file == "" {
		return fmt.Errorf("no backup %q of %s (bomclaw env backups %s)", name, c.ID, c.ID)
	}
	r := spec.Resolve(c.Workspace, c.ID)
	if _, err := b.Backup(ctx, r, m.backupDir(c.ID), logw); err != nil {
		return fmt.Errorf("PROD's database was not replaced because it could not be backed up first: %w", err)
	}
	return b.Restore(ctx, r, file, logw)
}
