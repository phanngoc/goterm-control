//go:build !darwin && !linux && !windows

package supervisor

import "errors"

func startTime(pid int) (int64, error) { return 0, errors.New("start time not supported here") }
