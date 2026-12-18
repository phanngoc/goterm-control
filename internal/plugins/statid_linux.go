//go:build linux

package plugins

import (
	"fmt"
	"os"
	"syscall"
)

// statID: see statid_darwin.go.
func statID(info os.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d.%d", st.Dev, st.Ino, st.Ctim.Sec, st.Ctim.Nsec)
}
