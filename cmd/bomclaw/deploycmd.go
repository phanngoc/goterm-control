package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
)

// `bomclaw deploy resume` is the end of scripts/deploy.sh all: once the
// gateways answer again, the outcome goes back to every session that ran the
// deploy (gateway/deployresume.go), and to the room only when none of them
// was in it.
func runDeploy(args []string) {
	if len(args) == 0 || args[0] != "resume" {
		fmt.Fprintln(os.Stderr, "Usage: bomclaw deploy resume --sessions <file> --text <outcome> [--ok] [--log <file>] [--report <room>]\n\n"+
			"Deploying itself is scripts/deploy.sh (or ~/.bomclaw/deploy.sh); this is the step it ends with.")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("deploy resume", flag.ExitOnError)
	agent, dbPath := agentFlag(fs), dbFlag(fs)
	sessions := fs.String("sessions", "", "File of sessions that ran the deploy: agent<TAB>task<TAB>line per row")
	text := fs.String("text", "", "The outcome, as the room should read it")
	ok := fs.Bool("ok", false, "Every gateway and the dashboard answer health")
	logPath := fs.String("log", "", "The restart's log file")
	report := fs.String("report", "", "Room for the outcome when no session that ran the deploy is in it")
	_ = fs.Parse(args[1:])
	if strings.TrimSpace(*text) == "" {
		fmt.Fprintln(os.Stderr, "deploy resume: --text is required")
		os.Exit(2)
	}

	waiters, err := readDeployWaiters(*sessions)
	if err != nil {
		fmt.Fprintf(os.Stderr, "deploy resume: %v\n", err)
	}
	db := openCoord(*dbPath)
	defer db.Close()

	outcome := gateway.DeployOutcome{Text: *text, OK: *ok, Log: *logPath}
	inRoom := map[string]bool{}
	resumed := 0
	for _, w := range waiters {
		r, err := gateway.ResumeAfterDeploy(db, w, outcome)
		if err != nil {
			fmt.Fprintf(os.Stderr, "deploy resume: %s: %v\n", describeWaiter(w), err)
			continue
		}
		resumed++
		if r.ChannelID != "" {
			inRoom[r.ChannelID] = true
		}
		fmt.Printf("resumed %s → %s\n", describeWaiter(w), r)
	}
	// The room hears it once: in the thread of the session that ran it, or
	// as a line of its own when nobody there did.
	if *report != "" && !inRoom[*report] {
		who := strings.TrimSpace(*agent)
		if who == "" {
			who = "bomclaw"
		}
		if _, _, err := db.PostMessage(coord.NewChannelMessage{
			ChannelID: *report, AuthorKind: coord.MemberAgent, AuthorID: who, Body: *text,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "deploy resume: report to %s: %v\n", *report, err)
			if resumed == 0 {
				os.Exit(1) // nobody heard: deploy.sh posts the line itself
			}
			return
		}
		fmt.Printf("reported in %s\n", *report)
		return
	}
	if resumed == 0 && len(waiters) > 0 {
		os.Exit(1)
	}
}

// readDeployWaiters reads the sessions file deploy.sh appends to, one session
// per row, each once. A missing file is no sessions: a deploy started from a
// terminal has nobody to go back to.
func readDeployWaiters(path string) ([]gateway.DeployWaiter, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	seen := map[gateway.DeployWaiter]bool{}
	var out []gateway.DeployWaiter
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		w := gateway.DeployWaiter{
			Agent: strings.TrimSpace(parts[0]), TaskID: strings.TrimSpace(parts[1]), MentionID: strings.TrimSpace(parts[2]),
		}
		if (w.TaskID == "" && w.MentionID == "") || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out, sc.Err()
}

func describeWaiter(w gateway.DeployWaiter) string {
	switch {
	case w.MentionID != "":
		return w.Agent + " (line " + w.MentionID + ")"
	default:
		return w.Agent + " (task " + w.TaskID + ")"
	}
}
