//go:build !windows

package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A child that leaves the command's process group escapes the group kill but
// still holds the output pipe. Without a WaitDelay the run then lasts as long
// as that child does, not as long as the timeout says (runs logged "timed out
// after 1m0s" with a duration of three hours).
func TestTimeoutDoesNotWaitForAnEscapedChild(t *testing.T) {
	sc := &coord.Schedule{ID: "sch_x", Name: "x"}
	p := &coord.CommandPayload{Cmd: `perl -e 'setpgrp(0,0); sleep 20' & echo started; sleep 20`}
	start := time.Now()
	out, code, err := runCommand(context.Background(), sc, p, time.Second)
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "timed out") || code != -1 {
		t.Fatalf("want a timeout, got code=%d err=%v out=%q", code, err, out)
	}
	if took > 10*time.Second {
		t.Fatalf("a 1s timeout took %s: the run waited on a child outside its group", took.Round(time.Second))
	}
	if !strings.Contains(out, "started") {
		t.Errorf("output before the timeout was lost: %q", out)
	}
}
