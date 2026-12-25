//go:build unix

package execution

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// GroupCPU is the CPU time used so far by every process in process group
// pgid: the CLI of a turn and everything it started (Detach puts them in one
// group). A turn that streams nothing for half an hour may be waiting on a
// build or a CI run, which burns CPU, or truly stuck, which does not — this
// is how the stall watch tells the two apart (gateway/stall.go).
func GroupCPU(pgid int) (time.Duration, error) {
	if pgid <= 0 {
		return 0, fmt.Errorf("no process group")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pgid=", "-o", "time=").Output()
	if err != nil {
		return 0, fmt.Errorf("ps: %w", err)
	}
	return sumGroupCPU(string(out), pgid)
}

// sumGroupCPU adds up the time column of ps output for the rows of pgid.
func sumGroupCPU(out string, pgid int) (time.Duration, error) {
	var total time.Duration
	found := false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if g, err := strconv.Atoi(f[0]); err != nil || g != pgid {
			continue
		}
		d, err := parsePSTime(f[1])
		if err != nil {
			continue
		}
		total += d
		found = true
	}
	if !found {
		return 0, fmt.Errorf("process group %d not found", pgid)
	}
	return total, nil
}

// parsePSTime reads ps's cumulative CPU time: "M:SS.ss" on macOS,
// "[DD-]HH:MM:SS" on Linux.
func parsePSTime(s string) (time.Duration, error) {
	var days int
	if i := strings.IndexByte(s, '-'); i >= 0 {
		d, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, err
		}
		days, s = d, s[i+1:]
	}
	parts := strings.Split(s, ":")
	var secs float64
	for _, p := range parts {
		v, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return 0, err
		}
		secs = secs*60 + v
	}
	return time.Duration(days)*24*time.Hour + time.Duration(secs*float64(time.Second)), nil
}
