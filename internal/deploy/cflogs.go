package deploy

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/redact"
)

// A Worker's logs, from Cloudflare's Workers Observability. Only a Worker
// published with observability on has any, and only one with code: files
// alone run nothing that could log.

// cfEvent is one stored event. The API sends the visitor's request with all
// its headers, address included; what is not named here is never read.
type cfEvent struct {
	Timestamp int64 `json:"timestamp"`
	Source    any   `json:"source"`
	Meta      struct {
		Level   string `json:"level"`
		Message string `json:"message"`
		Error   string `json:"error"`
		Type    string `json:"type"`
	} `json:"$metadata"`
	Workers struct {
		Outcome string `json:"outcome"`
		CPUMs   int64  `json:"cpuTimeMs"`
		WallMs  int64  `json:"wallTimeMs"`
		Event   struct {
			Request struct {
				Method string `json:"method"`
				URL    string `json:"url"`
			} `json:"request"`
			Response struct {
				Status int `json:"status"`
			} `json:"response"`
		} `json:"event"`
	} `json:"$workers"`
}

// cfFetch is how many events one question asks for; the answer's filters on
// errors are applied here, where outcome and status can both count.
const cfFetch = 1000

// AppLogs reads the project's Worker.
func (d *Cloudflare) AppLogs(ctx context.Context, r Resolved, q LogQuery) (*AppLogs, error) {
	if ok, hint := d.Connected(); !ok {
		return nil, fmt.Errorf("%s", hint)
	}
	q = q.Bounded()
	now := time.Now()
	out := &AppLogs{Since: now.Add(-q.Since), Lines: []LogLine{}}
	if r.Main == "" {
		out.Note = "Site chỉ có file tĩnh: không có code chạy trên server nên không có log. Xem env_status (health check) để biết site có trả lời không."
		return out, nil
	}
	params := map[string]any{
		"filters": []map[string]any{
			{"key": "$metadata.service", "operation": "eq", "type": "string", "value": r.Name},
		},
		"filterCombination": "and",
	}
	if q.Contains != "" {
		params["needle"] = map[string]any{"value": q.Contains, "isRegex": false, "matchCase": false}
	}
	var res struct {
		Events struct {
			Count  int       `json:"count"`
			Events []cfEvent `json:"events"`
		} `json:"events"`
	}
	err := d.Client.do(ctx, http.MethodPost, d.Client.acct()+"/workers/observability/telemetry/query", map[string]any{
		"queryId": "bomclaw", "view": "events", "limit": cfFetch, "dry": true,
		"timeframe":  map[string]int64{"from": out.Since.UnixMilli(), "to": now.UnixMilli()},
		"parameters": params,
	}, &res)
	if err != nil {
		return nil, fmt.Errorf("đọc log của Worker %s: %w", r.Name, err)
	}
	for _, e := range res.Events.Events {
		l, bad := e.line()
		if q.Errors && !bad {
			continue
		}
		l.Service = r.Name
		out.Lines = append(out.Lines, l)
	}
	sort.SliceStable(out.Lines, func(i, j int) bool { return out.Lines[i].At.Before(out.Lines[j].At) })
	out.Matched = len(out.Lines)
	if len(out.Lines) > q.Limit {
		out.Lines = out.Lines[len(out.Lines)-q.Limit:]
	}
	var notes []string
	if len(res.Events.Events) >= cfFetch {
		notes = append(notes, fmt.Sprintf("Chỉ đọc %d sự kiện mới nhất trong khoảng này; thu hẹp thời gian hoặc lọc theo chữ để xem đủ.", cfFetch))
	}
	if len(res.Events.Events) == 0 {
		if on, err := d.Client.observability(ctx, r.Name); err == nil && !on {
			notes = append(notes, "Worker này CHƯA bật ghi log, nên không có dòng nào không có nghĩa là không có lỗi. Lần publish tới bằng bomclaw sẽ bật; env_metrics vẫn cho số request và số lỗi.")
		}
	}
	out.Note = strings.Join(notes, " ")
	return out, nil
}

// line is the event as one line, and whether it is an error: logged as one, a
// run that did not end well, or an answer of 500 and up. "canceled" is a
// visitor who left.
func (e cfEvent) line() (LogLine, bool) {
	l := LogLine{At: time.UnixMilli(e.Timestamp), Level: strings.ToLower(e.Meta.Level)}
	msg := e.Meta.Message
	if msg == "" {
		msg = e.Meta.Error
	}
	if msg == "" {
		switch s := e.Source.(type) {
		case string:
			msg = s
		case map[string]any:
			msg, _ = s["message"].(string)
		}
	}
	w := e.Workers
	bad := l.Level == "error" || l.Level == "fatal" || e.Meta.Error != ""
	if e.Meta.Type == "cf-worker-event" {
		// The run itself: its request without the query, which may carry a
		// visitor's token, and how it ended.
		if w.Event.Request.URL != "" {
			msg = w.Event.Request.Method + " " + bareURL(w.Event.Request.URL)
		}
		if s := w.Event.Response.Status; s != 0 {
			msg += fmt.Sprintf(" → %d", s)
			bad = bad || s >= 500
		}
		if w.Outcome != "" && w.Outcome != "ok" {
			msg += " (" + w.Outcome + ")"
			bad = bad || (w.Outcome != "canceled" && w.Outcome != "responseStreamDisconnected")
		}
		msg += fmt.Sprintf(" cpu %dms, %dms", w.CPUMs, w.WallMs)
		if e.Meta.Error != "" {
			msg += " — " + e.Meta.Error
		}
	}
	if l.Level == "" {
		l.Level = "log"
	}
	if bad {
		l.Level = "error"
	}
	l.Text = cutLine(redact.Text(msg))
	return l, bad
}

// bareURL drops a URL's query and credentials.
func bareURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(url)"
	}
	return u.Host + u.Path
}

// cutLine keeps one entry from filling the answer.
func cutLine(s string) string {
	const max = 2000
	s = strings.TrimRight(s, "\n")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// observability reports whether a Worker keeps its logs.
func (c *Client) observability(ctx context.Context, name string) (bool, error) {
	var s struct {
		Observability *struct {
			Enabled bool `json:"enabled"`
		} `json:"observability"`
	}
	if err := c.do(ctx, http.MethodGet, c.acct()+"/workers/scripts/"+url.PathEscape(name)+"/script-settings", nil, &s); err != nil {
		return false, err
	}
	return s.Observability != nil && s.Observability.Enabled, nil
}

// ProjectMetrics is the project's own share of the account's usage.
func (d *Cloudflare) ProjectMetrics(ctx context.Context, r Resolved, window time.Duration) (*ProjectMetrics, error) {
	if ok, hint := d.Connected(); !ok {
		return nil, fmt.Errorf("%s", hint)
	}
	m := d.Client.Metrics(ctx, window)
	out := &ProjectMetrics{Window: window.String()}
	for i := range m.Workers {
		if m.Workers[i].Name == r.Name {
			w := m.Workers[i]
			out.Worker = &w
		}
	}
	for i := range m.Databases {
		if r.DBName != "" && m.Databases[i].Name == r.DBName {
			db := m.Databases[i]
			out.Database = &db
		}
	}
	var notes []string
	switch {
	case out.Worker != nil:
		if r.StaticDir != "" {
			notes = append(notes, "Chỉ đếm request chạy vào code của Worker; file tĩnh Cloudflare trả thẳng, không đếm.")
		}
	case r.Main == "":
		notes = append(notes, "Site chỉ có file tĩnh: Cloudflare không đếm request của nó theo Worker, nên KHÔNG có số liệu (không phải bằng 0). Muốn có cần token thêm quyền Zone › Analytics › Read.")
	case m.Error == "":
		notes = append(notes, "Không có request nào chạy vào Worker trong khoảng này.")
	}
	if m.Error != "" {
		notes = append(notes, m.Error)
	}
	out.Note = strings.Join(notes, " ")
	return out, nil
}
