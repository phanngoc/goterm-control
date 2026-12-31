package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/infra"
	"github.com/ngocp/goterm-control/internal/redact"
	"github.com/ngocp/goterm-control/internal/selfinfo"
)

// HostTarget is the deploy.target of a PROD that is processes on this
// machine rather than something published to a provider. A recipe, compiled
// in, says which processes: a project file cannot point it at others, so a
// bomclaw.json never becomes a way to read a log its author picked.
const HostTarget = "host"

type hostService struct {
	Name string
	Port int      // answers /health and selfinfo.Path; 0: none
	Logs []string // under the home folder
}

type hostRecipe struct {
	Title    string
	Binary   string // under the home folder; its time is the deploy's
	HowTo    string
	Runtime  bool // the app supervisor is part of it
	Services []hostService
}

var hostRecipes = map[string]hostRecipe{
	"bomclaw": {
		Title:   "Máy này (Mac)",
		Binary:  ".bomclaw/bomclaw",
		HowTo:   "~/.bomclaw/deploy.sh all (hoặc `dashboard` khi chỉ đổi giao diện) — nhờ agent chạy sau khi merge",
		Runtime: true,
		Services: []hostService{
			{Name: "dashboard", Port: 18780, Logs: []string{".goterm/logs/dashboard.log", ".goterm/logs/dashboard.err.log"}},
			{Name: "gateway-1", Port: 18789, Logs: []string{".goterm/logs/gateway.log", ".goterm/logs/gateway.err.log"}},
			{Name: "gateway-2", Port: 18790, Logs: []string{".bomclaw2/gateway.log"}},
			{Name: "gateway-3", Port: 18791, Logs: []string{".goterm3/logs/gateway.log", ".goterm3/logs/gateway.err.log"}},
			{Name: "runtime", Logs: []string{".goterm/logs/runtime.log", ".goterm/logs/runtime.err.log"}},
		},
	},
}

// Host is the provider of a PROD on this machine. It looks and never
// publishes: that is the recipe's own script (Manual).
type Host struct {
	Home string
	// URL is where a service's port answers. Swapped in tests.
	URL func(port int) string
	// Machine reads the machine's load, memory and disk, and Runtime
	// reports whether the app supervisor answers.
	Machine func(ctx context.Context) infra.Host
	Runtime func() error
}

func init() {
	Register(HostTarget, func() Provider {
		home, _ := os.UserHomeDir()
		in := infra.New()
		return &Host{Home: home, Machine: in.Machine, Runtime: in.RuntimeUp,
			URL: func(p int) string { return fmt.Sprintf("http://127.0.0.1:%d", p) }}
	})
}

func (h *Host) Name() string              { return HostTarget }
func (h *Host) Title() string             { return "Máy này (Mac)" }
func (h *Host) Connected() (bool, string) { return true, "" }
func (h *Host) HowTo(r Resolved) string   { return hostRecipes[r.Recipe].HowTo }

// Validate: a known recipe, and nothing that asks for a publish.
func (h *Host) Validate(s *Spec) error {
	if _, ok := hostRecipes[s.Recipe]; !ok {
		var names []string
		for n := range hostRecipes {
			names = append(names, n)
		}
		sort.Strings(names)
		return fmt.Errorf("deploy.recipe %q: \"host\" needs one of %s", s.Recipe, strings.Join(names, ", "))
	}
	if s.Static != "" || s.Main != "" || s.Dockerfile != "" || s.Framework != "" || s.Build != "" ||
		s.Database != nil || s.Auto != nil || s.Previews {
		return fmt.Errorf("deploy.target \"host\" only takes recipe, domain, cwd, health and notify: bomclaw watches it and does not publish it")
	}
	return nil
}

// Deploy refuses: see Manual.
func (h *Host) Deploy(_ context.Context, r Resolved, _ Options, _ io.Writer) (*Result, error) {
	return nil, fmt.Errorf("PROD này không publish từ đây: %s", h.HowTo(r))
}

// Status asks every process.
func (h *Host) Status(ctx context.Context, r Resolved) ProdStatus {
	rec := hostRecipes[r.Recipe]
	st := ProdStatus{Provider: HostTarget, Title: rec.Title, Declared: true, Connected: true,
		Name: r.Recipe, Manual: rec.HowTo, Services: []string{"launchd"}, Processes: h.processes(ctx, rec)}
	if r.Domain != "" {
		st.URL, st.Domains = "https://"+r.Domain, []string{r.Domain}
	}
	if info, err := os.Stat(filepath.Join(h.Home, rec.Binary)); err == nil {
		st.DeployedAt = info.ModTime().UTC().Format(time.RFC3339)
	}
	var down []string
	commits := map[string]bool{}
	for _, p := range st.Processes {
		if !p.Up {
			down = append(down, p.Name)
			continue
		}
		st.Deployed = true
		if p.Commit != "" {
			commits[p.Commit] = true
			if st.Version == nil {
				st.Version = &ProdVersion{Commit: p.Commit, By: "deploy.sh"}
			}
		}
	}
	if len(commits) > 1 {
		st.Version.Message = "các tiến trình đang chạy khác bản nhau (deploy `dashboard` không khởi động lại gateway)"
	}
	if len(down) > 0 {
		st.Error = "không trả lời: " + strings.Join(down, ", ")
	}
	return st
}

// hostClient asks this machine only, never through a proxy.
var hostClient = &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}

func (h *Host) processes(ctx context.Context, rec hostRecipe) []HostProcess {
	out := make([]HostProcess, 0, len(rec.Services))
	for _, s := range rec.Services {
		if s.Port != 0 || rec.Runtime {
			out = append(out, HostProcess{Name: s.Name, Port: s.Port})
		}
	}
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func(p *HostProcess) {
			defer wg.Done()
			var err error
			if p.Port == 0 {
				err = h.Runtime()
			} else {
				err = h.ask(ctx, p)
			}
			p.Up = err == nil
			if err != nil {
				p.Error = err.Error()
			}
		}(&out[i])
	}
	wg.Wait()
	return out
}

// ask probes /health, then what the process says of itself — which one that
// predates selfinfo does not, and is up all the same.
func (h *Host) ask(ctx context.Context, p *HostProcess) error {
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL(p.Port)+path, nil)
		if err != nil {
			return nil, err
		}
		return hostClient.Do(req)
	}
	resp, err := get("/health")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/health answered %d", resp.StatusCode)
	}
	if resp, err = get(selfinfo.Path); err != nil {
		return nil
	}
	defer resp.Body.Close()
	var i selfinfo.Info
	if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&i) == nil {
		p.Commit, p.PID, p.StartedAt, p.MemBytes, p.CPUSeconds = i.Commit, i.PID, i.StartedAt, i.MemBytes, i.CPUSeconds
	}
	return nil
}

// ProjectMetrics is the machine and each process, as they are now.
func (h *Host) ProjectMetrics(ctx context.Context, r Resolved, _ time.Duration) (*ProjectMetrics, error) {
	m := h.Machine(ctx)
	return &ProjectMetrics{Window: "now",
		Host: &HostMetrics{Load: m.Load, CPUs: m.CPUs, MemTotal: m.MemTotal, MemUsed: m.MemUsed,
			DiskTotal: m.DiskTotal, DiskFree: m.DiskFree, BootedAt: m.BootedAt},
		Processes: h.processes(ctx, hostRecipes[r.Recipe]),
		Note:      "Số tức thời: máy này không lưu lịch sử metric. CPU của tiến trình là tổng số giây từ lúc chạy."}, nil
}

// hostTail is how much of each log file's end is read: gateway logs grow
// past a hundred megabytes, and the last hours are what is asked for.
const hostTail = 4 << 20

var (
	hostStamp = regexp.MustCompile(`^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d)(?:\.\d+)? `)
	hostBad   = regexp.MustCompile(`(?i)\b(error|errors|fail|failed|failure|panic|fatal|conflict|refused|reset by peer|timed out)\b|\btimeout(?:[^=\w]|$)`)
)

// AppLogs reads the recipe's log files.
func (h *Host) AppLogs(_ context.Context, r Resolved, q LogQuery) (*AppLogs, error) {
	q = q.Bounded()
	rec := hostRecipes[r.Recipe]
	out := &AppLogs{Since: time.Now().Add(-q.Since), Lines: []LogLine{}}
	var names, notes []string
	found := false
	for _, s := range rec.Services {
		names = append(names, s.Name)
		if q.Service != "" && q.Service != s.Name {
			continue
		}
		found = true
		for _, f := range s.Logs {
			lines, cut, err := readHostLog(filepath.Join(h.Home, f), s.Name, out.Since)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					notes = append(notes, fmt.Sprintf("%s: %v.", s.Name, err))
				}
				continue
			}
			if cut {
				notes = append(notes, fmt.Sprintf("%s: log dài, chỉ đọc %d MB cuối.", s.Name, hostTail>>20))
			}
			for _, l := range lines {
				if q.Errors && l.Level != "error" {
					continue
				}
				if q.Contains != "" && !strings.Contains(strings.ToLower(l.Text), strings.ToLower(q.Contains)) {
					continue
				}
				out.Lines = append(out.Lines, l)
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("không có tiến trình %q; có: %s", q.Service, strings.Join(names, ", "))
	}
	sort.SliceStable(out.Lines, func(i, j int) bool { return out.Lines[i].At.Before(out.Lines[j].At) })
	out.Matched = len(out.Lines)
	if len(out.Lines) > q.Limit {
		out.Lines = out.Lines[len(out.Lines)-q.Limit:]
	}
	out.Note = strings.Join(notes, " ")
	return out, nil
}

// readHostLog returns the entries written since then. A line without a time
// belongs to the one before it (a stack trace). cut: the window starts before
// the part that was read.
func readHostLog(path, service string, since time.Time) (lines []LogLine, cut bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	partial := false
	if st, err := f.Stat(); err != nil {
		return nil, false, err
	} else if st.Size() > hostTail {
		if _, err := f.Seek(-hostTail, io.SeekEnd); err != nil {
			return nil, false, err
		}
		partial = true
	}
	raw, err := io.ReadAll(io.LimitReader(f, hostTail))
	if err != nil {
		return nil, false, err
	}
	var at, first time.Time
	for _, s := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(s) == "" {
			continue
		}
		stamped := false
		if m := hostStamp.FindStringSubmatch(s); m != nil {
			if t, err := time.ParseInLocation("2006/01/02 15:04:05", m[1], time.Local); err == nil {
				at, stamped, s = t, true, s[len(m[0]):]
				if first.IsZero() {
					first = t
				}
			}
		}
		if at.IsZero() || at.Before(since.Truncate(time.Second)) {
			continue
		}
		s = redact.Text(s)
		if !stamped && len(lines) > 0 {
			last := &lines[len(lines)-1]
			if len(last.Text) < 2000 {
				last.Text = cutLine(last.Text + "\n" + s)
				if hostBad.MatchString(s) {
					last.Level = "error"
				}
			}
			continue
		}
		l := LogLine{At: at, Service: service, Level: "log", Text: cutLine(s)}
		if hostBad.MatchString(s) {
			l.Level = "error"
		}
		lines = append(lines, l)
	}
	return lines, partial && first.After(since), nil
}
