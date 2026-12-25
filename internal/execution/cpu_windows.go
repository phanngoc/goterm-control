//go:build windows

package execution

import (
	"errors"
	"time"
)

// GroupCPU is not measured on Windows; the stall watch then goes by the
// stream alone.
func GroupCPU(pgid int) (time.Duration, error) {
	return 0, errors.New("process group CPU is not measured on windows")
}
