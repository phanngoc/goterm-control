package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Status of one app, as the supervisor sees it now.
type Status struct {
	Spec
	State     string    `json:"state"` // running | stopped | backoff | errored | starting
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Restarts  int       `json:"restarts"`
	// FastFails counts exits in a row that came sooner than stableAfter.
	FastFails  int       `json:"fast_fails,omitempty"`
	LastExit   string    `json:"last_exit,omitempty"`
	LastExitAt time.Time `json:"last_exit_at,omitempty"`
	RSS        int64     `json:"rss"`               // bytes, whole process group
	CPU        float64   `json:"cpu"`               // percent, whole process group
	Healthy    *bool     `json:"healthy,omitempty"` // nil = no port to probe
	OutLog     string    `json:"out_log"`
	ErrLog     string    `json:"err_log"`
	Adopted    bool      `json:"adopted,omitempty"` // started by an earlier supervisor
}

// Tunables. Variables so tests can shrink them.
var (
	tickEvery          = time.Second
	sampleEvery        = 10 * time.Second
	stopGrace          = 8 * time.Second
	stableAfter        = 30 * time.Second
	backoffBase        = 200 * time.Millisecond
	backoffMax         = 30 * time.Second
	maxFastFails       = 15
	probeFails         = 3
	logMax       int64 = 20 << 20 // rotate a log above this
)

// run is one started child: Wait's message, written before done closes
// (the close is what publishes it), so readers need no lock.
type run struct {
	done chan struct{}
	msg  string
}

type proc struct {
	spec       Spec
	pid        int
	start      int64 // startTime(pid): the identity that survives our restart
	startedAt  time.Time
	adopted    bool
	run        *run // own child's wait state (nil when adopted)
	exitMsg    string
	restarts   int
	fastFails  int
	nextTry    time.Time
	errored    bool
	lastExit   string
	lastExitAt time.Time
	rss        int64
	cpu        float64
	probeBad   int
	healthy    *bool
	stopping   bool
}

// Supervisor runs the apps under dir. One per machine: Run takes a lock.
type Supervisor struct {
	Dir  string
	Logf func(format string, args ...any)

	mu    sync.Mutex
	procs map[string]*proc
	kick  chan struct{}
	now   func() time.Time
}

// New makes a supervisor for dir (DefaultDir when empty).
func New(dir string) *Supervisor {
	if dir == "" {
		dir = DefaultDir()
	}
	return &Supervisor{Dir: dir, Logf: log.Printf, procs: map[string]*proc{}, kick: make(chan struct{}, 1), now: time.Now}
}

// Kick asks for a reconcile now instead of on the next tick.
func (s *Supervisor) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// savedProc is one line of state.json: enough to adopt an app's process
// after the supervisor itself restarted.
type savedProc struct {
	PID       int       `json:"pid"`
	Start     int64     `json:"start"`
	StartedAt time.Time `json:"started_at"`
	Restarts  int       `json:"restarts"`
}

func (s *Supervisor) loadState() {
	b, err := os.ReadFile(statePath(s.Dir))
	if err != nil {
		return
	}
	var saved map[string]savedProc
	if json.Unmarshal(b, &saved) != nil {
		return
	}
	for name, sp := range saved {
		spec, err := ReadSpec(s.Dir, name)
		if err != nil {
			// Its definition is gone: it was removed while we were down.
			if alive(sp.PID) && sameProcess(sp.PID, sp.Start) {
				s.Logf("supervisor: %s (pid %d) has no spec any more, stopping it", name, sp.PID)
				stopPID(sp.PID)
			}
			continue
		}
		if !alive(sp.PID) || !sameProcess(sp.PID, sp.Start) {
			continue
		}
		s.procs[name] = &proc{spec: spec, pid: sp.PID, start: sp.Start, startedAt: sp.StartedAt,
			restarts: sp.Restarts, adopted: true}
		s.Logf("supervisor: adopted %s (pid %d)", name, sp.PID)
	}
}

func (s *Supervisor) saveState() {
	saved := map[string]savedProc{}
	for name, p := range s.procs {
		if p.pid > 0 {
			saved[name] = savedProc{PID: p.pid, Start: p.start, StartedAt: p.startedAt, Restarts: p.restarts}
		}
	}
	b, _ := json.MarshalIndent(saved, "", "  ")
	tmp := statePath(s.Dir) + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, statePath(s.Dir))
	}
}

func sameProcess(pid int, start int64) bool {
	got, err := startTime(pid)
	return err == nil && got == start
}

// Run supervises until ctx ends. The apps keep running after it returns:
// they are detached, and the next supervisor adopts them.
func (s *Supervisor) Run(ctx context.Context) error {
	if err := os.MkdirAll(logsDir(s.Dir), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(appsDir(s.Dir), 0o700); err != nil {
		return err
	}
	unlock, err := lockDir(s.Dir)
	if err != nil {
		return err
	}
	defer unlock()
	s.mu.Lock()
	s.loadState()
	s.mu.Unlock()

	t := time.NewTicker(tickEvery)
	defer t.Stop()
	lastSample := time.Time{}
	for {
		s.mu.Lock()
		s.reconcile()
		if s.now().Sub(lastSample) >= sampleEvery {
			lastSample = s.now()
			s.sample()
		}
		s.saveState()
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.saveState()
			s.mu.Unlock()
			return nil
		case <-t.C:
		case <-s.kick:
		}
	}
}

// reconcile makes what runs match the specs on disk. Called with mu held.
func (s *Supervisor) reconcile() {
	specs, errs := ListSpecs(s.Dir)
	for _, err := range errs {
		s.Logf("supervisor: %v", err)
	}
	want := map[string]Spec{}
	for _, sp := range specs {
		want[sp.Name] = sp
	}
	now := s.now()

	// Gone from disk: stop and forget.
	for name, p := range s.procs {
		if _, ok := want[name]; !ok {
			if p.pid > 0 {
				s.Logf("supervisor: %s removed, stopping pid %d", name, p.pid)
				s.stop(p)
			}
			delete(s.procs, name)
		}
	}

	for name, spec := range want {
		p := s.procs[name]
		if p == nil {
			p = &proc{spec: spec}
			s.procs[name] = p
		}
		s.reap(p, now)
		changed := !sameSpec(p.spec, spec)
		p.spec = spec
		switch {
		case spec.Stopped:
			if p.pid > 0 {
				s.stop(p)
			}
			p.errored, p.fastFails = false, 0
		case p.pid > 0 && changed:
			s.Logf("supervisor: %s changed, restarting", name)
			s.stop(p)
			p.errored, p.fastFails, p.nextTry = false, 0, time.Time{}
			s.start(p, now)
		case p.pid == 0 && !p.errored && !now.Before(p.nextTry):
			s.start(p, now)
		}
	}
}

// reap notices an exit, own child or adopted, and schedules the restart.
func (s *Supervisor) reap(p *proc, now time.Time) {
	if p.pid == 0 {
		return
	}
	exited := false
	if p.run != nil {
		select {
		case <-p.run.done:
			exited, p.exitMsg = true, firstNonEmpty(p.exitMsg, p.run.msg)
		default:
		}
	} else if !alive(p.pid) || !sameProcess(p.pid, p.start) {
		exited, p.exitMsg = true, firstNonEmpty(p.exitMsg, "exited (adopted: status unknown)")
	}
	if !exited {
		return
	}
	ran := now.Sub(p.startedAt)
	p.lastExit, p.lastExitAt = p.exitMsg, now
	s.Logf("supervisor: %s pid %d %s after %s", p.spec.Name, p.pid, p.exitMsg, ran.Round(time.Millisecond))
	p.pid, p.run, p.adopted, p.rss, p.cpu, p.healthy, p.probeBad = 0, nil, false, 0, 0, nil, 0
	if p.stopping {
		p.stopping = false
		return
	}
	if ran >= stableAfter {
		p.fastFails = 0
	} else {
		p.fastFails++
	}
	if p.fastFails >= maxFastFails {
		p.errored = true
		s.Logf("supervisor: %s failed %d times in a row, parked as errored until started again", p.spec.Name, p.fastFails)
		return
	}
	p.nextTry = now.Add(backoff(p.fastFails))
}

func backoff(fails int) time.Duration {
	d := backoffBase
	for i := 1; i < fails && d < backoffMax; i++ {
		d *= 2
	}
	if d > backoffMax {
		d = backoffMax
	}
	return d
}

func (s *Supervisor) start(p *proc, now time.Time) {
	spec := p.spec
	outPath, errPath := LogPaths(s.Dir, spec.Name)
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		s.failStart(p, now, err)
		return
	}
	errF, err := os.OpenFile(errPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		out.Close()
		s.failStart(p, now, err)
		return
	}
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = spec.Cwd
	cmd.Env = envList(spec.Env)
	cmd.Stdout, cmd.Stderr = out, errF
	detach(cmd)
	err = cmd.Start()
	// The child holds its own copies; ours would only keep the files open.
	out.Close()
	errF.Close()
	if err != nil {
		s.failStart(p, now, err)
		return
	}
	p.pid = cmd.Process.Pid
	p.start, _ = startTime(p.pid)
	if !p.startedAt.IsZero() {
		p.restarts++
	}
	p.startedAt, p.adopted, p.errored, p.exitMsg = now, false, false, ""
	r := &run{done: make(chan struct{})}
	p.run = r
	go func() {
		err := cmd.Wait()
		r.msg = "exited 0"
		if err != nil {
			r.msg = err.Error()
		}
		close(r.done)
		s.Kick()
	}()
	s.Logf("supervisor: started %s pid %d", spec.Name, p.pid)
}

func (s *Supervisor) failStart(p *proc, now time.Time, err error) {
	p.fastFails++
	p.lastExit, p.lastExitAt = "start: "+err.Error(), now
	s.Logf("supervisor: %s: start: %v", p.spec.Name, err)
	if p.fastFails >= maxFastFails {
		p.errored = true
		return
	}
	p.nextTry = now.Add(backoff(p.fastFails))
}

// stop TERMs the app's group and waits for it, KILLing after stopGrace. It
// holds mu meanwhile: a stop is rare and the wait is bounded.
func (s *Supervisor) stop(p *proc) {
	if p.pid == 0 {
		return
	}
	p.stopping = true
	pid := p.pid
	var done chan struct{}
	if p.run != nil {
		done = p.run.done
	}
	_ = termGroup(pid)
	deadline := time.Now().Add(stopGrace)
	for time.Now().Before(deadline) {
		if gone(pid, p.start, done) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !gone(pid, p.start, done) {
		_ = killGroup(pid)
		for i := 0; i < 40 && !gone(pid, p.start, done); i++ {
			time.Sleep(50 * time.Millisecond)
		}
	} else {
		// The leader is gone; its group may not be.
		_ = killGroup(pid)
	}
	p.exitMsg = "stopped"
	s.reap(p, s.now())
	p.exitMsg = ""
	p.stopping = false
}

func gone(pid int, start int64, done chan struct{}) bool {
	if done != nil {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	return !alive(pid) || !sameProcess(pid, start)
}

func stopPID(pid int) {
	_ = termGroup(pid)
	for i := 0; i < int(stopGrace/(50*time.Millisecond)) && alive(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	_ = killGroup(pid)
}

func sameSpec(a, b Spec) bool {
	a.Stopped, b.Stopped = false, false
	a.Meta, b.Meta = nil, nil
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

func envList(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(m))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	// An empty, non-nil Env: exec.Cmd would hand a nil one the
	// supervisor's own environment.
	if out == nil {
		out = []string{}
	}
	return out
}

// sample reads every app group's RSS and CPU in one ps, enforces memory
// caps, probes ports and rotates logs. Called with mu held.
func (s *Supervisor) sample() {
	groups := groupUsage()
	for _, p := range s.procs {
		if p.pid == 0 {
			continue
		}
		u := groups[p.pid]
		p.rss, p.cpu = u.rss, u.cpu
		if p.spec.MaxMemory > 0 && p.rss > p.spec.MaxMemory {
			s.Logf("supervisor: %s uses %d MB > cap %d MB, restarting", p.spec.Name, p.rss>>20, p.spec.MaxMemory>>20)
			s.stop(p)
			p.lastExit = fmt.Sprintf("restarted: memory %d MB over cap", p.rss>>20)
			p.nextTry = time.Time{}
			continue
		}
		if p.spec.Port > 0 && s.now().Sub(p.startedAt) > stableAfter {
			ok := probe(p.spec.Port)
			p.healthy = &ok
			if ok {
				p.probeBad = 0
			} else if p.probeBad++; p.probeBad >= probeFails {
				s.Logf("supervisor: %s does not answer on :%d (%d probes), restarting", p.spec.Name, p.spec.Port, p.probeBad)
				s.stop(p)
				p.lastExit = fmt.Sprintf("restarted: no answer on :%d", p.spec.Port)
				p.nextTry = time.Time{}
				continue
			}
		}
		o, e := LogPaths(s.Dir, p.spec.Name)
		rotate(o)
		rotate(e)
	}
}

func probe(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// rotate keeps a log under logMax: the file is copied to .1 and truncated
// in place. The app writes with O_APPEND, so after the truncate its next
// write lands at the new end — no restart, no reopen signal needed.
func rotate(path string) {
	st, err := os.Stat(path)
	if err != nil || st.Size() <= logMax {
		return
	}
	src, err := os.Open(path)
	if err != nil {
		return
	}
	defer src.Close()
	dst, err := os.OpenFile(path+".1", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	_, _ = io.Copy(dst, src)
	dst.Close()
	_ = os.Truncate(path, 0)
}

type usage struct {
	rss int64
	cpu float64
}

// groupUsage sums RSS and CPU per process group, from one `ps` (the same
// columns on macOS and Linux procps).
func groupUsage() map[int]usage {
	out, err := exec.Command("ps", "-axo", "pgid=,rss=,%cpu=").Output()
	if err != nil {
		return nil
	}
	m := map[int]usage{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 {
			continue
		}
		pg, _ := strconv.Atoi(f[0])
		rss, _ := strconv.ParseInt(f[1], 10, 64)
		cpu, _ := strconv.ParseFloat(strings.Replace(f[2], ",", ".", 1), 64)
		u := m[pg]
		u.rss += rss << 10
		u.cpu += cpu
		m[pg] = u
	}
	return m
}

// List is the status of every app, defined or still running.
func (s *Supervisor) List() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	specs, _ := ListSpecs(s.Dir)
	out := make([]Status, 0, len(specs))
	for _, sp := range specs {
		st := Status{Spec: sp, State: "starting"}
		st.OutLog, st.ErrLog = LogPaths(s.Dir, sp.Name)
		if p := s.procs[sp.Name]; p != nil {
			st.PID, st.StartedAt, st.Restarts, st.FastFails = p.pid, p.startedAt, p.restarts, p.fastFails
			st.LastExit, st.LastExitAt, st.RSS, st.CPU, st.Healthy, st.Adopted = p.lastExit, p.lastExitAt, p.rss, p.cpu, p.healthy, p.adopted
			switch {
			case p.pid > 0:
				st.State = "running"
			case sp.Stopped:
				st.State = "stopped"
			case p.errored:
				st.State = "errored"
			case !p.nextTry.IsZero():
				st.State = "backoff"
			}
		} else if sp.Stopped {
			st.State = "stopped"
		}
		st.Env = redactEnv(st.Env)
		out = append(out, st)
	}
	return out
}

// redactEnv keeps the names an app was given, not secret-looking values.
func redactEnv(env map[string]string) map[string]string {
	if env == nil {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		u := strings.ToUpper(k)
		if strings.Contains(u, "KEY") || strings.Contains(u, "TOKEN") || strings.Contains(u, "SECRET") || strings.Contains(u, "PASS") {
			v = "***"
		}
		out[k] = v
	}
	return out
}

// Restart stops an app's process now and starts it again, clearing an
// errored park. Start does the same for a stopped or errored app.
func (s *Supervisor) Restart(name string) error {
	spec, err := ReadSpec(s.Dir, name)
	if err != nil {
		return err
	}
	if spec.Stopped {
		spec.Stopped = false
		if err := WriteSpec(s.Dir, spec); err != nil {
			return err
		}
	}
	s.mu.Lock()
	if p := s.procs[name]; p != nil {
		s.stop(p)
		p.errored, p.fastFails, p.nextTry = false, 0, time.Time{}
	}
	s.mu.Unlock()
	s.Kick()
	return nil
}

// SetStopped writes the stopped flag; the reconcile does the rest.
func (s *Supervisor) SetStopped(name string, stopped bool) error {
	spec, err := ReadSpec(s.Dir, name)
	if err != nil {
		return err
	}
	spec.Stopped = stopped
	if err := WriteSpec(s.Dir, spec); err != nil {
		return err
	}
	if !stopped {
		s.mu.Lock()
		if p := s.procs[name]; p != nil {
			p.errored, p.fastFails, p.nextTry = false, 0, time.Time{}
		}
		s.mu.Unlock()
	}
	s.Kick()
	return nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
