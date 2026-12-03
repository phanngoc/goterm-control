package taskrunner

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/fsguard"
)

// Running a goal's own checks (coord/checks.go) before anybody reads it.

var (
	// checkTimeout bounds one check. Long enough for a real test suite; a
	// check that needs longer is a job, and belongs in the work, not the bar.
	checkTimeout = 10 * time.Minute
	// checksStale is how long a gateway's claim on a goal's checks holds.
	// Past it the claimant is taken to have died mid-run.
	checksStale = time.Duration(coord.MaxChecks)*checkTimeout + 5*time.Minute
)

// maxCheckOutput is how much of a check's output is kept: the tail, which is
// where a test runner says what failed.
const maxCheckOutput = 3000

// runChecks runs each command in dir, in order, and reports how each ended.
// They all run even after one fails: the rework that follows should hear
// about every broken thing at once, not one per round.
//
// gated names the approval rule a command falls under, if any. Such a command
// is not run: a check is executed by the system with nobody asked, and the
// gate exists so that those commands are never run with nobody asked — a
// criterion reading "check: git push origin main" must not be the way around
// it.
func runChecks(ctx context.Context, dir string, commands []string, gated func(string) (string, bool)) []coord.CheckResult {
	results := make([]coord.CheckResult, 0, len(commands))
	for _, command := range commands {
		if gated != nil {
			if rule, yes := gated(command); yes {
				results = append(results, coord.CheckResult{Command: command,
					Skipped: "it is behind the approval rule \"" + rule + "\", and a check runs with nobody asked"})
				continue
			}
		}
		res := runCheck(ctx, dir, command)
		results = append(results, res)
		if res.Problem == problemInterrupted {
			// The gateway is going down. Starting the next check now would
			// leave it running with nobody to read its verdict.
			break
		}
	}
	return results
}

// RunChecks is runChecks for a caller outside the task queue: a chat /goal's
// check: lines (bot/goal.go), run the same way, under the same fence and the
// same approval gate.
func RunChecks(ctx context.Context, dir string, commands []string, gated func(string) (string, bool)) []coord.CheckResult {
	return runChecks(ctx, dir, commands, gated)
}

// problemInterrupted marks a check that was cut short rather than finished.
const problemInterrupted = "was interrupted"

func runCheck(ctx context.Context, dir, command string) coord.CheckResult {
	res := coord.CheckResult{Command: command}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	// The same fence the agents' own CLIs run inside: a check is a command an
	// agent or a person wrote into a task, and gets no more of the machine
	// than the agent that will be judged by it.
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = fsguard.CommandContext(ctx, "cmd", "/C", command)
	} else {
		cmd = fsguard.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	cmd.Dir = dir
	// Its own process group, so a check that starts a server does not leave
	// it running when the check is over or the gateway goes down.
	execution.Detach(cmd)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		res.Problem = "could not be started: " + err.Error()
		return res
	}
	defer execution.Track(cmd)()
	err := cmd.Wait()
	_ = execution.KillGroup(cmd.Process)

	res.Output = tail(out.String(), maxCheckOutput)
	var exit *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		res.Problem = "did not finish in " + checkTimeout.String()
	case ctx.Err() != nil:
		res.Problem = problemInterrupted
	case errors.As(err, &exit) && exit.ExitCode() < 0:
		// Ended by a signal, not by its own verdict: the gateway going down
		// kills everything it started. That says nothing about the work.
		res.Problem = problemInterrupted
	case errors.As(err, &exit) && (exit.ExitCode() == 127 || exit.ExitCode() == 126):
		// The shell could not run it at all: no such command here, or not
		// executable. That is a statement about this machine — or about a
		// criterion that began "Check:" and was a sentence, not a command —
		// and not about the work. Left to the reader.
		res.Skipped = "the shell could not run it here (exit " + strconv.Itoa(exit.ExitCode()) + ")"
	case errors.As(err, &exit):
		res.ExitCode = exit.ExitCode()
	case err != nil:
		res.Problem = err.Error()
	}
	return res
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// verifyWithChecks runs a finished goal's checks and then either sends it
// back (a check failed) or opens the reading, telling the reader what the
// machine already settled. It runs in the background: a test suite must not
// hold up the sweep that claims work and wakes parents.
func (r *Runner) verifyWithChecks(goal coord.Task, commands []string, peers []coord.Agent) {
	// The agent that did the work runs its checks: they need the tools it
	// built and tested with, and the three gateways do not share a PATH. A
	// peer's "pytest: command not found" would send back work that is fine.
	// A peer steps in only when the doer is not there to do it.
	if did := goal.ClaimedBy; did != "" && did != r.cfg.AgentID && agentOnline(peers, did) {
		return
	}
	dir := r.db.WorkFolder(goal)
	if dir == "" {
		// Not work done in a project folder: there is nowhere agreed to run
		// a command, so the checks are left to the reader like any criterion.
		r.openVerification(goal, peers, nil)
		return
	}
	won, err := r.db.ClaimChecks(goal.ID, time.Now(), checksStale)
	if err != nil {
		log.Printf("taskrunner: claim checks of %s: %v", goal.ID, err)
		return
	}
	if !won {
		return // a peer is running them
	}
	r.runs.Add(1)
	go func() {
		defer r.runs.Done()
		log.Printf("taskrunner: %s declared done — running its %d check(s) in %s", goal.ID, len(commands), dir)
		// Tied to the runner's own life: when its loop ends, so do its checks.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			select {
			case <-r.done:
				cancel()
			case <-ctx.Done():
			}
		}()
		results := runChecks(ctx, dir, commands, r.cfg.Gated)
		for _, res := range results {
			if res.Problem == problemInterrupted {
				// Shutting down. An interrupted check proves nothing; give
				// the claim back so the next gateway up runs them again.
				if err := r.db.ReleaseChecks(goal.ID); err != nil {
					log.Printf("taskrunner: release checks of %s: %v", goal.ID, err)
				}
				return
			}
		}
		if !coord.ChecksPassed(results) {
			v, err := r.db.RejectByChecks(goal, results)
			if err != nil {
				log.Printf("taskrunner: reject %s by its checks: %v", goal.ID, err)
				return
			}
			log.Printf("taskrunner: %s failed its own checks → %s rejected without a reader", goal.ID, v.ID)
			r.Poke() // the next sweep turns the rejection into rework
			return
		}
		r.openVerification(goal, peers, results)
	}()
}

// openVerification opens the reading of a goal by a peer and logs who got it.
func (r *Runner) openVerification(goal coord.Task, peers []coord.Agent, passed []coord.CheckResult) {
	v, err := r.db.OpenVerificationAfterChecks(goal, peers, passed)
	if err != nil {
		log.Printf("taskrunner: verify %s: %v", goal.ID, err)
		return
	}
	if v == nil {
		// Nobody else to ask. Said once per goal rather than every
		// sweep would need a marker; this is rare enough to repeat.
		log.Printf("taskrunner: %s finished with criteria but there is no peer to check it", goal.ID)
		return
	}
	log.Printf("taskrunner: %s → %s reads it against its criteria", goal.ID, v.AssignedTo)
}

func agentOnline(agents []coord.Agent, id string) bool {
	for _, a := range agents {
		if a.ID == id {
			return a.Online
		}
	}
	return false
}
