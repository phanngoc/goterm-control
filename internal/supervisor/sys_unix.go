//go:build !windows

package supervisor

import (
	"errors"
	"os/exec"
	"syscall"
)

// detach puts the app in its own session: it outlives the supervisor, and
// signalling -pid reaches everything it started.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// signalGroup signals the app's whole process group (its pid, as session
// leader), falling back to the pid alone if the group is gone.
func signalGroup(pid int, sig syscall.Signal) error {
	if pid <= 1 {
		return errors.New("bad pid")
	}
	if err := syscall.Kill(-pid, sig); err == nil {
		return nil
	}
	return syscall.Kill(pid, sig)
}

func termGroup(pid int) error { return signalGroup(pid, syscall.SIGTERM) }
func killGroup(pid int) error { return signalGroup(pid, syscall.SIGKILL) }

// alive: the pid exists and is not a zombie we have yet to reap.
func alive(pid int) bool { return pid > 1 && syscall.Kill(pid, 0) == nil }
