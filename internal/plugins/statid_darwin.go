//go:build darwin

package plugins

import (
	"fmt"
	"os"
	"syscall"
)

// statID is what identifies one version of a file beyond its size and
// mtime: its device, inode and change time. ctime moves on every write and
// cannot be set back from user space, unlike mtime (touch -r).
func statID(info os.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d.%d", st.Dev, st.Ino, st.Ctimespec.Sec, st.Ctimespec.Nsec)
}
