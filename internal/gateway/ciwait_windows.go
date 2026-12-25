package gateway

import "os/exec"

// ownSession: deploy.sh does not exist on Windows, so there is nothing to keep.
func ownSession(*exec.Cmd) {}
