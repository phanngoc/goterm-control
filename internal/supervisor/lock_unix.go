//go:build !windows

package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockDir makes sure one supervisor runs per folder. Two would each start
// every app and fight over the ports.
func lockDir(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, "supervisor.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another supervisor runs %s", dir)
	}
	return func() { f.Close() }, nil
}
