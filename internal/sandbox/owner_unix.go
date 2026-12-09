//go:build unix

package sandbox

import (
	"os"
	"syscall"
)

// owner is the uid that owns path, -1 when it cannot be read.
func owner(path string) int {
	fi, err := os.Lstat(path)
	if err != nil {
		return -1
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}
