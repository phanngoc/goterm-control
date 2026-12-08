//go:build !windows

package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fast(t *testing.T) {
	t.Helper()
	old := []any{tickEvery, sampleEvery, stopGrace, stableAfter, backoffBase, backoffMax, maxFastFails}
	tickEvery, sampleEvery, stopGrace, stableAfter = 20*time.Millisecond, 50*time.Millisecond, time.Second, 300*time.Millisecond
	backoffBase, backoffMax, maxFastFails = 10*time.Millisecond, 50*time.Millisecond, 4
	t.Cleanup(func() {
		tickEvery, sampleEvery, stopGrace, stableAfter = old[0].(time.Duration), old[1].(time.Duration), old[2].(time.Duration), old[3].(time.Duration)
		backoffBase, backoffMax, maxFastFails = old[4].(time.Duration), old[5].(time.Duration), old[6].(int)
	})
}

// shortDir: unix socket paths are capped near 104 bytes on macOS, and
// t.TempDir() under $TMPDIR is long.
func shortDir(t *testing.T) string {
	d, err := os.MkdirTemp("/tmp", "sv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func runSV(t *testing.T, dir string) (*Supervisor, context.CancelFunc) {
	t.Helper()
	s := New(dir)
	s.Logf = t.Logf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()
	go func() { _ = s.Serve(ctx) }()
	return s, func() { cancel(); <-done }
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func status(s *Supervisor, name string) Status {
	for _, a := range s.List() {
		if a.Name == name {
			return a
		}
	}
	return Status{}
}

func sh(dir, name, script string) Spec {
	return Spec{Name: name, Project: "p", Cwd: dir, Argv: []string{"/bin/sh", "-c", script}, Env: map[string]string{"FOO": "bar"}}
}

func TestStartsWithOnlyItsOwnEnvironment(t *testing.T) {
	fast(t)
	dir := shortDir(t)
	t.Setenv("SUPERVISOR_LEAK", "secret")
	s, stop := runSV(t, dir)
	defer stop()
	if err := WriteSpec(dir, sh(dir, "envy", "env; sleep 30")); err != nil {
		t.Fatal(err)
	}
	s.Kick()
	waitFor(t, "running", func() bool { return status(s, "envy").State == "running" })
	out, _ := LogPaths(dir, "envy")
	waitFor(t, "env in log", func() bool { b, _ := os.ReadFile(out); return strings.Contains(string(b), "FOO=bar") })
	b, _ := os.ReadFile(out)
	if strings.Contains(string(b), "SUPERVISOR_LEAK") {
		t.Fatalf("the supervisor's own environment reached the app:\n%s", b)
	}
}

func TestRestartsACrashAndParksACrashloop(t *testing.T) {
	fast(t)
	dir := shortDir(t)
	s, stop := runSV(t, dir)
	defer stop()
	_ = WriteSpec(dir, sh(dir, "crashy", "exit 3"))
	s.Kick()
	waitFor(t, "errored", func() bool { return status(s, "crashy").State == "errored" })
	st := status(s, "crashy")
	if st.Restarts < maxFastFails-1 || !strings.Contains(st.LastExit, "exit status 3") {
		t.Fatalf("restarts=%d last=%q", st.Restarts, st.LastExit)
	}
	// Start clears the park.
	_ = s.SetStopped("crashy", false)
	waitFor(t, "tried again", func() bool { return status(s, "crashy").State != "errored" })
}

func TestStopStartRemove(t *testing.T) {
	fast(t)
	dir := shortDir(t)
	s, stop := runSV(t, dir)
	defer stop()
	c := Client{Dir: dir}
	if err := c.Apply(sh(dir, "srv", "sleep 30")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "running", func() bool { return status(s, "srv").State == "running" })
	pid := status(s, "srv").PID
	if err := c.Stop("srv"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool { return status(s, "srv").State == "stopped" && !alive(pid) })
	if err := c.Start("srv"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "running again", func() bool { return status(s, "srv").State == "running" })
	pid = status(s, "srv").PID
	if err := c.Remove("srv"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gone", func() bool { return !alive(pid) && len(s.List()) == 0 })
}

// The point of detaching: a new supervisor (a deploy) keeps the app's
// process instead of restarting it.
func TestAdoptsAppsAcrossItsOwnRestart(t *testing.T) {
	fast(t)
	dir := shortDir(t)
	s1, stop1 := runSV(t, dir)
	_ = WriteSpec(dir, sh(dir, "keep", "sleep 30"))
	s1.Kick()
	waitFor(t, "running", func() bool { return status(s1, "keep").State == "running" })
	pid := status(s1, "keep").PID
	stop1()
	if !alive(pid) {
		t.Fatal("the app died with its supervisor")
	}
	s2, stop2 := runSV(t, dir)
	defer stop2()
	waitFor(t, "adopted", func() bool { st := status(s2, "keep"); return st.State == "running" && st.Adopted })
	if got := status(s2, "keep").PID; got != pid {
		t.Fatalf("restarted instead of adopting: pid %d -> %d", pid, got)
	}
	// An adopted app that exits is still restarted.
	_ = killGroup(pid)
	waitFor(t, "restarted", func() bool { st := status(s2, "keep"); return st.State == "running" && st.PID != pid })
	_ = DeleteSpec(dir, "keep")
	s2.Kick()
	waitFor(t, "removed", func() bool { return len(s2.List()) == 0 })
}

func TestStopKillsTheWholeGroup(t *testing.T) {
	fast(t)
	dir := shortDir(t)
	s, stop := runSV(t, dir)
	defer stop()
	pidFile := filepath.Join(dir, "child.pid")
	_ = WriteSpec(dir, sh(dir, "tree", "sleep 30 & echo $! > "+pidFile+"; wait"))
	s.Kick()
	var child int
	waitFor(t, "child", func() bool {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		_, err = fmtSscan(strings.TrimSpace(string(b)), &child)
		return err == nil && child > 0
	})
	_ = s.SetStopped("tree", true)
	waitFor(t, "grandchild gone", func() bool { return !alive(child) })
}

func TestSecondSupervisorRefused(t *testing.T) {
	dir := shortDir(t)
	unlock, err := lockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := New(dir).Run(context.Background()); err == nil {
		t.Fatal("a second supervisor ran the same folder")
	}
}

func TestMemoryCapRestarts(t *testing.T) {
	fast(t)
	dir := shortDir(t)
	s, stop := runSV(t, dir)
	defer stop()
	sp := sh(dir, "fat", "sleep 30")
	sp.MaxMemory = 1 // every process is over a 1-byte cap
	_ = WriteSpec(dir, sp)
	s.Kick()
	waitFor(t, "restarted for memory", func() bool {
		return strings.Contains(status(s, "fat").LastExit, "memory")
	})
}

func fmtSscan(s string, n *int) (int, error) { return fmt.Sscan(s, n) }

// A first start on a machine: the folder does not exist yet, and the socket
// must still come up (Serve starts beside Run, which makes the folder).
func TestSocketComesUpInAFolderNotYetMade(t *testing.T) {
	fast(t)
	dir := filepath.Join(shortDir(t), "rt")
	_, stop := runSV(t, dir)
	defer stop()
	waitFor(t, "socket", func() bool { _, err := (Client{Dir: dir}).List(); return err == nil })
}
