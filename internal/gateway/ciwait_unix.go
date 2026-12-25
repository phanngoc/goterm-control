//go:build !windows

package gateway

import (
	"os/exec"
	"syscall"
)

// ownSession puts cmd in a session of its own: launchd and KillSpawned signal
// this gateway's process group, and cmd must outlive the gateway.
func ownSession(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
