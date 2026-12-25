package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/infra"
)

// The Infra page's alerts (coord/alerts.go): one evaluator, in the dashboard
// process, turns every health signal the platform already has into one list.
//
//	prod        a project's PROD stopped answering (the ship monitor's row)
//	schedule    a schedule failing in a row, or turned off by its failures
//	machine     an app crashlooping or not answering, a LaunchAgent broken,
//	            the disk nearly full
//	agent       a gateway that was running and has stopped checking in
//	cloud       a provider's API failing, or its traffic mostly errors
//	credit      a workspace about to run out of AI credit, or out
//	credential  a model key that failed its check or is about to expire
//
// The owner hears about each bad alert once, from whichever gateway with a
// Telegram bot claims it first (AlertNotifier), and again when it clears.

// alertsEvery is how often the evaluator runs. Var for tests.
var alertsEvery = 2 * time.Minute

// alertGrace is how long a bad alert must stay open before the owner is
// told: one evaluation that saw a blip is not an outage.
const alertGrace = 3 * time.Minute

// alertCheck is one source: its name, and what it finds. An error means the
// source could not be read this time, and its open alerts are left as they
// are.
type alertCheck struct {
	source string
	run    func(ctx context.Context) ([]coord.Alert, error)
}

func alertChecks(deps Deps) []alertCheck {
	db := deps.Coord
	return []alertCheck{
		{"prod", func(context.Context) ([]coord.Alert, error) { return prodAlerts(db) }},
		{"schedule", func(context.Context) ([]coord.Alert, error) { return scheduleAlerts(db) }},
		{"agent", func(context.Context) ([]coord.Alert, error) { return agentAlerts(db, time.Now()) }},
		{"turn_stalled", func(context.Context) ([]coord.Alert, error) { return stallAlerts(db, time.Now()) }},
		{"credit", func(context.Context) ([]coord.Alert, error) { return creditAlerts(db) }},
		{"credential", func(context.Context) ([]coord.Alert, error) {
			return credentialAlerts(credentials.OpenTokenStore(db.Path()), time.Now())
		}},
		{"machine", func(ctx context.Context) ([]coord.Alert, error) {
			return machineAlerts(newInfra(deps).Snapshot(ctx)), nil
		}},
		{"cloud", func(ctx context.Context) ([]coord.Alert, error) {
			if deps.Envs == nil {
				return nil, fmt.Errorf("no ship engine here")
			}
			st, err := deps.Envs.Cloud(ctx, false)
			if err != nil {
				return nil, err
			}
			return cloudAlerts(st), nil
		}},
	}
}

// EvaluateAlerts runs every check once and records the result.
func EvaluateAlerts(ctx context.Context, deps Deps) error { return evaluateAlerts(ctx, deps, nil) }

// afterSleep are the sources not judged on the first evaluation after the
// machine slept: every gateway's heartbeat and every app's health check are
// as old as the sleep, which says nothing about whether they run. On a Mac
// that only dark-wakes for maintenance, every evaluation comes after a sleep,
// so these wait for the machine to be properly awake.
var afterSleep = map[string]bool{"agent": true, "machine": true, "prod": true}

func evaluateAlerts(ctx context.Context, deps Deps, skip map[string]bool) error {
	if deps.Coord == nil {
		return errNoCoord()
	}
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		sources []string
		found   []coord.Alert
	)
	for _, c := range alertChecks(deps) {
		if skip[c.source] {
			continue
		}
		wg.Add(1)
		go func(c alertCheck) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			got, err := c.run(cctx)
			if err != nil {
				log.Printf("alerts: %s not evaluated: %v", c.source, err)
				return
			}
			mu.Lock()
			sources = append(sources, c.source)
			found = append(found, got...)
			mu.Unlock()
		}(c)
	}
	wg.Wait()
	return deps.Coord.SyncAlerts(sources, found, time.Now())
}

// AlertsLoop evaluates now and then every alertsEvery, until ctx ends.
//
// The gap between runs is read on the wall clock (Round(0) drops the
// monotonic reading, which on macOS stops while asleep): a run far later
// than planned means the machine slept, and that run leaves the
// heartbeat-like sources as they were.
func AlertsLoop(ctx context.Context, deps Deps) {
	var last time.Time
	for {
		now := time.Now().Round(0)
		var skip map[string]bool
		if !last.IsZero() && now.Sub(last) > 3*alertsEvery {
			skip = afterSleep
			log.Printf("alerts: %s since the last check (asleep?) — agent, machine and prod wait for the next one", now.Sub(last).Round(time.Second))
		}
		last = now
		if err := evaluateAlerts(ctx, deps, skip); err != nil {
			log.Printf("alerts: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(alertsEvery):
		}
	}
}

// AlertNotifier delivers each bad alert once to the owner, and its clearing.
// Any number of gateways may run it; a notice is claimed before it is sent.
func AlertNotifier(ctx context.Context, db *coord.DB, dashboard string, notify func(string) error) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		notices, err := db.ClaimAlertNotices(alertGrace, time.Now())
		if err != nil {
			log.Printf("alerts: claim notices: %v", err)
			continue
		}
		for _, n := range notices {
			if err := notify(n.Text(dashboard)); err != nil {
				log.Printf("alerts: notify %s: %v", n.ID, err)
			}
		}
	}
}

// --- the checks ----------------------------------------------------------------

func alertRoom(db *coord.DB, channelID string) (name, ws string) {
	if c, err := db.GetChannel(channelID); err == nil {
		return "#" + c.Name, c.WorkspaceID
	}
	return channelID, ""
}

func prodAlerts(db *coord.DB) ([]coord.Alert, error) {
	rows, err := db.ListDeployHealth()
	if err != nil {
		return nil, err
	}
	var out []coord.Alert
	for _, h := range rows {
		if h.Status != "down" {
			continue
		}
		name, ws := alertRoom(db, h.ChannelID)
		out = append(out, coord.Alert{
			ID: "prod:" + h.ChannelID, Source: "prod", Severity: coord.AlertBad,
			Title:  fmt.Sprintf("PROD của %s không trả lời (%d lần liên tiếp)", name, h.Fails),
			Detail: truncateLine(h.Error, 300), Link: "/app/messages/" + url.PathEscape(h.ChannelID), WorkspaceID: ws,
		})
	}
	return out, nil
}

func scheduleAlerts(db *coord.DB) ([]coord.Alert, error) {
	all, err := db.ListSchedules("")
	if err != nil {
		return nil, err
	}
	var out []coord.Alert
	for _, sc := range all {
		if sc.ConsecutiveFailures < coord.AlertAfterFailures {
			continue
		}
		a := coord.Alert{ID: "schedule:" + sc.ID, Source: "schedule", Link: "/app/schedules"}
		if !sc.Enabled && sc.ConsecutiveFailures >= coord.DisableAfterFailures {
			// Warn, not bad: the scheduler told the owner the moment it
			// turned the schedule off, and nothing runs until someone acts.
			a.Severity = coord.AlertWarn
			a.Title = fmt.Sprintf("Lịch %s đã tự tắt sau %d lần lỗi liên tiếp", sc.Name, sc.ConsecutiveFailures)
		} else if sc.Enabled {
			a.Severity = coord.AlertWarn
			a.Title = fmt.Sprintf("Lịch %s lỗi %d lần liên tiếp", sc.Name, sc.ConsecutiveFailures)
		} else {
			continue
		}
		a.Detail = truncateLine(sc.LastStatus, 200)
		out = append(out, a)
	}
	return out, nil
}

// agentAlerts: a gateway seen in the last week that has stopped checking in.
// One retired long ago is history, not an outage.
func agentAlerts(db *coord.DB, now time.Time) ([]coord.Alert, error) {
	agents, err := db.ListAgents()
	if err != nil {
		return nil, err
	}
	var out []coord.Alert
	for _, a := range agents {
		gone := now.Sub(a.LastSeenAt)
		if a.LastSeenAt.IsZero() || gone <= coord.StaleAfter || gone > 7*24*time.Hour {
			continue
		}
		out = append(out, coord.Alert{
			ID: "agent:" + a.ID, Source: "agent", Severity: coord.AlertBad,
			Title:  fmt.Sprintf("Agent %s không chạy (lần cuối %s)", a.ID, a.LastSeenAt.Local().Format("15:04 02/01")),
			Detail: "Gateway không còn báo sống — xem tab Máy này, hoặc `bomclaw gateway restart`.",
			Link:   "/app/infra/machine",
		})
	}
	return out, nil
}

// stallAlerts: a turn that has shown no progress for a while (stall.go). A
// warning, never more: a turn waiting on CI looks just like a stuck one, and
// a person decides with ■ Dừng.
func stallAlerts(db *coord.DB, now time.Time) ([]coord.Alert, error) {
	stalls, err := db.TurnStalls()
	if err != nil {
		return nil, err
	}
	var out []coord.Alert
	for _, s := range stalls {
		name, ws := alertRoom(db, s.ChannelID)
		out = append(out, coord.Alert{
			ID: "turn_stalled:" + s.MessageID, Source: "turn_stalled", Severity: coord.AlertWarn,
			Title: fmt.Sprintf("Lượt của %s ở %s không có tiến độ %d phút", s.AgentID, name,
				int(now.Sub(s.Since).Minutes())),
			Detail:      "Không stream gì và gần như không dùng CPU. Có thể đang chạy một lệnh dài; nếu treo, bấm ■ Dừng trên card trong thread.",
			Link:        "/app/messages/" + url.PathEscape(s.ChannelID),
			WorkspaceID: ws,
		})
	}
	return out, nil
}

// creditFloor is the balance under which a workspace is warned: a tenth of
// its plan's monthly allowance, or a few credits for one living on trial or
// bought credit only. The Infra page uses the same rule.
func creditFloor(b coord.CreditBalance) float64 {
	if b.Included > 0 {
		return b.Included * 0.1
	}
	return 5
}

func creditAlerts(db *coord.DB) ([]coord.Alert, error) {
	wss, err := db.ListWorkspaces()
	if err != nil {
		return nil, err
	}
	var out []coord.Alert
	for _, w := range wss {
		b, err := db.CreditBalanceOf(w.ID)
		if err != nil || b.Unlimited {
			continue
		}
		a := coord.Alert{ID: "credit:" + w.ID, Source: "credit", WorkspaceID: w.ID, Link: "/app/infra/credit"}
		switch {
		case b.Total <= 0 && (b.Included > 0 || b.SpentThisMonth > 0):
			a.Severity = coord.AlertBad
			a.Title = fmt.Sprintf("Workspace %s hết credit AI", w.Name)
			a.Detail = fmt.Sprintf("Đã dùng %.0f credit tháng này; lượt AI mới bị từ chối tới %s hoặc khi được cộng thêm.",
				b.SpentThisMonth, b.MonthEnd.Local().Format("02/01"))
		case b.Total < creditFloor(b):
			a.Severity = coord.AlertWarn
			a.Title = fmt.Sprintf("Workspace %s sắp hết credit (còn %.0f)", w.Name, b.Total)
		default:
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

func credentialAlerts(store *credentials.TokenStore, now time.Time) ([]coord.Alert, error) {
	all, err := store.Load()
	if err != nil {
		return nil, err
	}
	var out []coord.Alert
	for provider, pt := range all {
		if pt == nil {
			continue
		}
		for _, t := range pt.Tokens {
			id := "credential:" + provider + "/" + t.Name
			switch {
			case t.Status == "auth_failed":
				out = append(out, coord.Alert{ID: id, Source: "credential", Severity: coord.AlertBad,
					Title:  fmt.Sprintf("Khoá %s/%s bị từ chối", provider, t.Name),
					Detail: truncateLine(t.StatusDetail, 200), Link: "/app/accounts"})
			case !t.ExpiresAt.IsZero() && t.ExpiresAt.Before(now):
				out = append(out, coord.Alert{ID: id, Source: "credential", Severity: coord.AlertBad,
					Title: fmt.Sprintf("Khoá %s/%s đã hết hạn", provider, t.Name), Link: "/app/accounts"})
			case !t.ExpiresAt.IsZero() && t.ExpiresAt.Before(now.Add(7*24*time.Hour)):
				out = append(out, coord.Alert{ID: id, Source: "credential", Severity: coord.AlertWarn,
					Title: fmt.Sprintf("Khoá %s/%s hết hạn %s", provider, t.Name, t.ExpiresAt.Local().Format("02/01")),
					Link:  "/app/accounts"})
			}
		}
	}
	return out, nil
}

func machineAlerts(s infra.Snapshot) []coord.Alert {
	var out []coord.Alert
	add := func(id, sev, title, detail string) {
		out = append(out, coord.Alert{ID: "machine:" + id, Source: "machine", Severity: sev, Title: title, Detail: detail, Link: "/app/infra/machine"})
	}
	for _, a := range s.Apps {
		switch {
		case a.Status == "errored" || a.Crashloop:
			add("app:"+a.Name, coord.AlertBad, fmt.Sprintf("App %s lỗi liên tục, đã dừng thử lại", a.Name), a.LastExit)
		case a.Status == "unsupervised":
			add("app:"+a.Name, coord.AlertBad, fmt.Sprintf("App %s: runtime supervisor không chạy", a.Name), "bomclaw runtime install")
		case a.Healthy != nil && !*a.Healthy:
			add("app:"+a.Name, coord.AlertWarn, fmt.Sprintf("App %s không trả lời trên cổng của nó", a.Name), "")
		}
	}
	for _, p := range s.PM2 {
		if p.Crashloop {
			add("pm2:"+p.Name, coord.AlertBad, fmt.Sprintf("pm2 %s crashloop (%d lần restart)", p.Name, p.Restarts), "")
		}
	}
	for _, sv := range s.Services {
		switch {
		case sv.Missing != "" && (sv.Loaded || sv.KeepAlive):
			add("launchd:"+sv.Label, coord.AlertBad, fmt.Sprintf("%s: %s không còn", sv.Label, sv.Missing), "Gỡ job này ở tab Máy này.")
		case sv.Loaded && sv.PID == 0 && !sv.Scheduled && sv.KeepAlive:
			add("launchd:"+sv.Label, coord.AlertBad, fmt.Sprintf("%s: KeepAlive nhưng không chạy (exit %d)", sv.Label, sv.LastExit), "")
		}
	}
	if h := s.Host; h.DiskTotal > 0 {
		free := float64(h.DiskFree) / float64(h.DiskTotal)
		gb := float64(h.DiskFree) / (1 << 30)
		switch {
		case free < 0.05:
			add("disk", coord.AlertBad, fmt.Sprintf("Ổ đĩa gần đầy: còn %.1f GB (%.0f%%)", gb, free*100), "")
		case free < 0.10:
			add("disk", coord.AlertWarn, fmt.Sprintf("Ổ đĩa còn ít: %.1f GB (%.0f%%)", gb, free*100), "")
		}
	}
	return out
}

func cloudAlerts(st *CloudStatus) []coord.Alert {
	var out []coord.Alert
	for _, p := range st.Providers {
		if !p.Built || !p.Connected || p.Metrics == nil {
			continue
		}
		m := p.Metrics
		id := "cloud:" + p.Name
		switch {
		case m.Error != "":
			out = append(out, coord.Alert{ID: id, Source: "cloud", Severity: coord.AlertWarn,
				Title: fmt.Sprintf("%s: không đọc được số liệu", p.Title), Detail: truncateLine(m.Error, 200), Link: "/app/infra/cloud"})
		case m.Requests >= 100 && float64(m.Errors) > 0.05*float64(m.Requests):
			sev := coord.AlertWarn
			if float64(m.Errors) > 0.25*float64(m.Requests) {
				sev = coord.AlertBad
			}
			out = append(out, coord.Alert{ID: id, Source: "cloud", Severity: sev,
				Title: fmt.Sprintf("%s: %.0f%% request lỗi trong 24 giờ (%d/%d)", p.Title,
					100*float64(m.Errors)/float64(m.Requests), m.Errors, m.Requests),
				Link: "/app/infra/cloud"})
		}
	}
	return out
}

// --- RPC -----------------------------------------------------------------------

func handleInfraAlerts(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		Refresh bool `json:"refresh,omitempty"`
	}
	_ = decodeParams(params, &p)
	if p.Refresh {
		if err := EvaluateAlerts(ctx, deps); err != nil {
			return nil, err
		}
	}
	open, err := deps.Coord.OpenAlerts()
	if err != nil {
		return nil, err
	}
	resolved, err := deps.Coord.RecentlyResolved(30)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"open": open, "resolved": resolved})
}

func handleInfraAlertAck(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.ID) == "" {
		return nil, fmt.Errorf("id is required")
	}
	if err := deps.Coord.AckAlert(p.ID, actorOf(auth.IdentityFrom(ctx)), time.Now()); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}

// handleInfraCredits is every workspace's AI credit at once, for the
// operator: the plan, what is left this month and what was spent.
func handleInfraCredits(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	wss, err := deps.Coord.ListWorkspaces()
	if err != nil {
		return nil, err
	}
	type row struct {
		ID      string              `json:"id"`
		Name    string              `json:"name"`
		Slug    string              `json:"slug"`
		Plan    string              `json:"plan"`
		Balance coord.CreditBalance `json:"balance"`
	}
	out := []row{}
	for _, w := range wss {
		r := row{ID: w.ID, Name: w.Name, Slug: w.Slug}
		if pl, err := deps.Coord.WorkspacePlan(w.ID); err == nil {
			r.Plan = pl.Name
		}
		if b, err := deps.Coord.CreditBalanceOf(w.ID); err == nil {
			r.Balance = b
		}
		out = append(out, r)
	}
	return json.Marshal(map[string]any{"workspaces": out, "credit_vnd": coord.CreditVND})
}
