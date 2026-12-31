package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/deploy"
)

// Where DEV runs: this machine, behind the dashboard's login, at
// /dev/<channel>/. One release is live per project. Built files are served
// from the release's own copy; a Worker script or a server is a process on a
// free port that this one starts, proxies and stops. The next release is
// started and checked beside the live one and takes its place only when it
// answers, so a broken commit leaves DEV as it was.
//
// A process that is not running — the dashboard restarted — is started again
// by the first request for it.

// DevPrefix is where DEV is served.
const DevPrefix = "/dev/"

// devKeep is how many releases of a project stay on disk.
const devKeep = 5

// DevRelease is one commit deployed to DEV, as kept beside its files.
type DevRelease struct {
	ID        string    `json:"id"` // the deployment's
	ChannelID string    `json:"channel_id"`
	Commit    string    `json:"commit"`
	Subject   string    `json:"subject,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	Kind      string    `json:"kind"` // deploy.DevStatic, DevWorker, DevRun
	Created   time.Time `json:"created"`

	// Static: the files are in <release>/files; Digest is theirs and Print
	// what they were built from (deploy.BuildPrint). SPA as in deploy.
	Digest string `json:"digest,omitempty"`
	Print  string `json:"print,omitempty"`
	Files  int    `json:"files,omitempty"`
	SPA    bool   `json:"spa,omitempty"`

	// Worker and run: the command, and the checkout it runs in, which no
	// other release may be built in while this one is live.
	Source  string   `json:"source,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Command []string `json:"command,omitempty"` // $PORT is replaced
	Strip   bool     `json:"strip,omitempty"`

	folder string
	// env is not kept: it holds secrets, and is asked for on every start.
	env []string
}

func (r *DevRelease) files() string { return filepath.Join(r.folder, "files") }

type devProc struct {
	cmd     *exec.Cmd
	port    int
	logs    *ringLog
	done    chan struct{}
	started time.Time
}

func (p *devProc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

type devSlot struct {
	rel      *DevRelease
	proc     *devProc
	starting bool
	failed   time.Time // the last start that did not come up
	lastErr  string
}

// DevHost serves every project's DEV. One per machine: the dashboard's.
type DevHost struct {
	dir string // <data>/releases
	// Env is a release's environment, asked for when a process starts.
	Env func(r *DevRelease) ([]string, error)

	mu    sync.Mutex
	slots map[string]*devSlot
}

func NewDevHost(dataDir string) *DevHost {
	return &DevHost{dir: filepath.Join(dataDir, "releases"), slots: map[string]*devSlot{}}
}

// DevBasePath is the address a project's DEV is served under.
func DevBasePath(channelID string) string { return DevPrefix + url.PathEscape(channelID) + "/" }

func (h *DevHost) projectDir(channelID string) string {
	return filepath.Join(h.dir, deploy.DefaultName(channelID))
}

// NewFolder is an empty folder for a release about to be made.
func (h *DevHost) NewFolder(channelID, id string) (string, error) {
	dir := filepath.Join(h.projectDir(channelID), id)
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0o700)
}

// StateDir is where a project's DEV keeps its data, across releases.
func (h *DevHost) StateDir(channelID string) string {
	return filepath.Join(h.projectDir(channelID), "state")
}

const releaseFile = "release.json"

// Release reads one release from disk; nil when it is no longer kept.
func (h *DevHost) Release(channelID, id string) *DevRelease {
	folder := filepath.Join(h.projectDir(channelID), filepath.Base(id))
	b, err := os.ReadFile(filepath.Join(folder, releaseFile))
	if err != nil {
		return nil
	}
	r := &DevRelease{}
	if json.Unmarshal(b, r) != nil || r.ID != id {
		return nil
	}
	r.folder = folder
	return r
}

// slot is a project's live release. After a restart that is the one written
// down on disk.
func (h *DevHost) slot(channelID string) *devSlot {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.slots[channelID]; s != nil {
		return s
	}
	b, err := os.ReadFile(filepath.Join(h.projectDir(channelID), "live"))
	if err != nil {
		return nil
	}
	rel := h.Release(channelID, strings.TrimSpace(string(b)))
	if rel == nil {
		return nil
	}
	s := &devSlot{rel: rel}
	h.slots[channelID] = s
	return s
}

// Live is a project's live release, or nil.
func (h *DevHost) Live(channelID string) *DevRelease {
	if s := h.slot(channelID); s != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		return s.rel
	}
	return nil
}

// Candidate is a release started beside the live one, at URL.
type Candidate struct {
	URL  string
	rel  *DevRelease
	proc *devProc
	srv  *http.Server
	host *DevHost
}

// Try starts a release without giving it the address yet.
func (h *DevHost) Try(rel *DevRelease) (*Candidate, error) {
	c := &Candidate{rel: rel, host: h}
	if rel.Kind == deploy.DevStatic {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		c.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveBuilt(w, r, rel, r.URL.Path) })}
		go func() { _ = c.srv.Serve(l) }()
		c.URL = "http://" + l.Addr().String()
		return c, nil
	}
	proc, err := h.start(rel)
	if err != nil {
		return nil, err
	}
	c.proc, c.URL = proc, fmt.Sprintf("http://127.0.0.1:%d", proc.port)
	if !rel.Strip {
		c.URL += strings.TrimSuffix(DevBasePath(rel.ChannelID), "/")
	}
	return c, nil
}

// Listening waits for the candidate's process to open its port.
func (c *Candidate) Listening(ctx context.Context, limit time.Duration) error {
	if c.proc == nil {
		return nil
	}
	return c.proc.listening(ctx, limit)
}

// Logs is what the candidate's process printed.
func (c *Candidate) Logs() string {
	if c.proc == nil {
		return ""
	}
	return c.proc.logs.String()
}

// Drop stops a candidate that did not pass.
func (c *Candidate) Drop() {
	if c.srv != nil {
		_ = c.srv.Close()
	}
	if c.proc != nil {
		c.proc.stop()
	}
	_ = os.RemoveAll(c.rel.folder)
}

// Promote gives the candidate the project's address and retires the old one.
func (c *Candidate) Promote() error {
	h, rel := c.host, c.rel
	b, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rel.folder, releaseFile), b, 0o600); err != nil {
		return err
	}
	live := filepath.Join(h.projectDir(rel.ChannelID), "live")
	if err := os.WriteFile(live+".tmp", []byte(rel.ID), 0o600); err != nil {
		return err
	}
	if err := os.Rename(live+".tmp", live); err != nil {
		return err
	}
	if c.srv != nil {
		_ = c.srv.Close()
	}
	h.mu.Lock()
	old := h.slots[rel.ChannelID]
	h.slots[rel.ChannelID] = &devSlot{rel: rel, proc: c.proc}
	var retired *devProc
	if old != nil {
		retired, old.proc = old.proc, nil
	}
	h.mu.Unlock()
	if retired != nil {
		retired.stop()
	}
	h.prune(rel.ChannelID, rel.ID)
	return nil
}

// prune keeps the newest releases and the live one.
func (h *DevHost) prune(channelID, live string) {
	entries, err := os.ReadDir(h.projectDir(channelID))
	if err != nil {
		return
	}
	var rels []*DevRelease
	for _, e := range entries {
		if r := h.Release(channelID, e.Name()); e.IsDir() && r != nil {
			rels = append(rels, r)
		}
	}
	sort.Slice(rels, func(i, j int) bool { return rels[i].Created.After(rels[j].Created) })
	for i, r := range rels {
		if i >= devKeep && r.ID != live {
			_ = os.RemoveAll(r.folder)
		}
	}
}

// platformSecret are names in this process's environment that are the
// machine's own keys: DEV must not be able to reach PROD with them.
var platformSecret = regexp.MustCompile(`(?i)(token|secret|passw|api_?key|private_?key|credential|vault)|^(CLOUDFLARE|AWS|FLY|VERCEL|GITHUB|GH|ANTHROPIC|OPENAI|TELEGRAM|BOMCLAW)_`)

// devBaseEnv is this process's environment without its keys.
func devBaseEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !platformSecret.MatchString(name) {
			out = append(out, kv)
		}
	}
	return out
}

func (h *DevHost) start(rel *DevRelease) (*devProc, error) {
	if len(rel.Command) == 0 {
		return nil, fmt.Errorf("release %s has no command", rel.ID)
	}
	env := rel.env
	if env == nil && h.Env != nil {
		var err error
		if env, err = h.Env(rel); err != nil {
			return nil, err
		}
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	args := make([]string, len(rel.Command))
	for i, a := range rel.Command {
		if args[i] = a; a == "$PORT" {
			args[i] = strconv.Itoa(port)
		}
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = rel.Dir
	cmd.Env = append(append(devBaseEnv(), "PORT="+strconv.Itoa(port), "HOST=127.0.0.1", "BASE_PATH="+DevBasePath(rel.ChannelID),
		"BROWSER=none", "CI=1", "BOMCLAW_PROJECT="+rel.ChannelID, "BOMCLAW_ENV=development"), env...)
	p := &devProc{cmd: cmd, port: port, logs: &ringLog{max: previewLogBytes}, done: make(chan struct{}), started: time.Now()}
	cmd.Stdout, cmd.Stderr = p.logs, p.logs
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	log.Printf("dev: %s %s started on :%d", rel.ChannelID, shortSHA(rel.Commit), port)
	go func() {
		_ = cmd.Wait()
		fmt.Fprintf(p.logs, "\n[exited: %s]\n", cmd.ProcessState)
		close(p.done)
	}()
	go p.keepLog(filepath.Join(rel.folder, devLogFile))
	return p, nil
}

// devLogFile is where an app's newest output is kept, so an agent's tool, in
// another process, can read it.
const devLogFile = "app.log"

func (p *devProc) keepLog(file string) {
	last := ""
	save := func() {
		if s := p.logs.String(); s != last {
			last = s
			_ = os.WriteFile(file, []byte(s), 0o600)
		}
	}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			save()
			return
		case <-t.C:
			save()
		}
	}
}

func (p *devProc) listening(ctx context.Context, limit time.Duration) error {
	deadline := time.After(limit)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p.port), time.Second)
		if err == nil {
			c.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return fmt.Errorf("the app exited before it listened on $PORT")
		case <-deadline:
			return fmt.Errorf("nothing listened on $PORT within %s", limit)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (p *devProc) stop() {
	if p.exited() {
		return
	}
	killGroup(p.cmd.Process, false)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		killGroup(p.cmd.Process, true)
		<-p.done
	}
}

// StopAll ends every DEV process: none may outlive the one that proxies it.
func (h *DevHost) StopAll() {
	h.mu.Lock()
	var procs []*devProc
	for _, s := range h.slots {
		if s.proc != nil {
			procs = append(procs, s.proc)
		}
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func() { defer wg.Done(); p.stop() }()
	}
	wg.Wait()
}

// wake returns the live process's port, starting it when it is not running.
// 0 and a word when it is not up yet.
func (h *DevHost) wake(channelID string, s *devSlot) (int, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.proc != nil && !s.proc.exited() {
		return s.proc.port, ""
	}
	if s.starting {
		return 0, "đang khởi động"
	}
	if time.Since(s.failed) < 15*time.Second {
		return 0, "không khởi động được: " + s.lastErr
	}
	s.starting = true
	go func() {
		p, err := h.start(s.rel)
		if err == nil {
			if err = p.listening(context.Background(), 2*time.Minute); err != nil {
				p.stop()
			}
		}
		h.mu.Lock()
		s.starting = false
		replaced := h.slots[channelID] != s
		if err != nil {
			s.failed, s.lastErr = time.Now(), err.Error()
			if p != nil {
				s.proc = p // exited; its log says why
			}
		} else if !replaced {
			s.proc = p
		}
		h.mu.Unlock()
		if err == nil && replaced {
			p.stop()
		}
		if err != nil {
			log.Printf("dev: %s did not start: %v", channelID, err)
		}
	}()
	return 0, "đang khởi động"
}

// State is a project's DEV in one word: "none", "running", or "stopped" (it
// starts on the first request).
func (h *DevHost) State(channelID string) string {
	s := h.slot(channelID)
	if s == nil {
		return "none"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.rel.Kind == deploy.DevStatic || s.proc != nil && !s.proc.exited() {
		return "running"
	}
	return "stopped"
}

// Handler serves /dev/<channel>/… behind the dashboard's login.
func (h *DevHost) Handler(authMgr *auth.Manager) http.HandlerFunc {
	return authMgr.RequireAuthExceptLocal(func(w http.ResponseWriter, r *http.Request) {
		escaped, _, slash := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), DevPrefix), "/")
		channelID, err := url.PathUnescape(escaped)
		if err != nil || channelID == "" {
			http.NotFound(w, r)
			return
		}
		if !slash {
			http.Redirect(w, r, DevBasePath(channelID), http.StatusFound)
			return
		}
		s := h.slot(channelID)
		if s == nil {
			devPage(w, http.StatusNotFound, "Dự án này chưa có bản nào trên DEV.", false)
			return
		}
		h.mu.Lock()
		rel := s.rel
		h.mu.Unlock()
		prefix := DevBasePath(channelID)
		rest := "/" + strings.TrimPrefix(r.URL.Path, DevPrefix+channelID+"/")
		if rel.Kind == deploy.DevStatic {
			serveBuilt(w, r, rel, rest)
			return
		}
		port, why := h.wake(channelID, s)
		if port == 0 {
			devPage(w, http.StatusServiceUnavailable, "DEV "+why+"…", true)
			return
		}
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)})
				pr.SetXForwarded()
				if rel.Strip {
					pr.Out.URL.Path, pr.Out.URL.RawPath = rest, ""
				}
				dropCookie(pr.Out.Header, auth.CookieName)
			},
			ModifyResponse: func(resp *http.Response) error {
				// "/login" from an app that knows only "/" is a page of the
				// app, not of the dashboard.
				if loc := resp.Header.Get("Location"); rel.Strip && strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
					resp.Header.Set("Location", strings.TrimSuffix(prefix, "/")+loc)
				}
				return nil
			},
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				http.Error(w, "dev: "+err.Error(), http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	})
}

func devPage(w http.ResponseWriter, code int, text string, again bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	refresh := ""
	if again {
		refresh = `<meta http-equiv="refresh" content="2">`
	}
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8">%s<body style="font:14px system-ui;background:#1e1e1e;color:#aaa;display:grid;place-items:center;height:90vh">%s</body>`,
		refresh, htmlEscape(text))
}

// serveBuilt answers from a release's files the way Cloudflare's static assets
// do: /about is about.html or about/index.html, an unknown path is 404.html,
// or index.html for a single-page app. No folder is ever listed.
func serveBuilt(w http.ResponseWriter, r *http.Request, rel *DevRelease, p string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	root, err := os.OpenRoot(rel.files())
	if err != nil {
		http.Error(w, "dev: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer root.Close()
	w.Header().Set("Cache-Control", "no-cache")
	clean := strings.TrimPrefix(path.Clean("/"+p), "/")
	try := []string{clean, clean + ".html"}
	if clean == "" || strings.HasSuffix(p, "/") {
		try = []string{path.Join(clean, "index.html")}
	}
	for _, name := range try {
		if sendFile(w, r, root, name, http.StatusOK) {
			return
		}
	}
	if clean != "" && !strings.HasSuffix(p, "/") {
		if st, err := root.Stat(path.Join(clean, "index.html")); err == nil && !st.IsDir() {
			// A relative link in the page needs the slash.
			w.Header().Set("Location", path.Base(clean)+"/")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
	}
	if rel.SPA && sendFile(w, r, root, "index.html", http.StatusOK) {
		return
	}
	if !sendFile(w, r, root, "404.html", http.StatusNotFound) {
		http.NotFound(w, r)
	}
}

func sendFile(w http.ResponseWriter, r *http.Request, root *os.Root, name string, code int) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		_, _ = io.Copy(w, f)
		return true
	}
	http.ServeContent(w, r, name, st.ModTime(), f)
	return true
}

// DevLinks sends a DEV page's absolute links back into DEV. A page at
// /dev/ch_x/ that asks for /assets/app.js or /api/items means its own, and at
// this address those would be the dashboard's: the Referer says which page
// asked. A redirect rather than an answer, so what the asset itself refers to
// (a font from a stylesheet) carries a /dev/ address too.
func DevLinks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, DevPrefix) && r.Header.Get("Upgrade") == "" {
			if ref, err := url.Parse(r.Header.Get("Referer")); err == nil && ref.Host == r.Host && strings.HasPrefix(ref.Path, DevPrefix) {
				if ch, _, ok := strings.Cut(strings.TrimPrefix(ref.EscapedPath(), DevPrefix), "/"); ok && ch != "" {
					w.Header().Set("Location", DevPrefix+ch+r.URL.RequestURI())
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusTemporaryRedirect)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
