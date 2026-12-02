package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/approvals"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/plugins"
)

func approveUsage() {
	fmt.Fprint(os.Stderr, `Usage: bomclaw approve <command>

  list                     requests waiting for a yes or a no
  yes <id> [--note why]    let that command run, once
  no  <id> [--note why]    refuse it

Commands the operator has put behind an approval (security.approvals.rules in
config.yaml) are refused until a person says yes to that exact command. The
same list is in the dashboard under "Chờ bạn", and each request is sent to
Telegram, where replying "ok" approves it.

  check                    not for people: the hook an agent's CLI runs before
                           each shell command (payload on stdin)
`)
}

func runApprove(args []string) {
	if len(args) == 0 {
		approveUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "check":
		fs := flag.NewFlagSet("approve check", flag.ExitOnError)
		dbPath := dbFlag(fs)
		fs.Parse(args[1:])
		os.Exit(approveCheck(os.Stdin, os.Stdout, *dbPath))
	case "list":
		fs := flag.NewFlagSet("approve list", flag.ExitOnError)
		dbPath := dbFlag(fs)
		fs.Parse(args[1:])
		db := openCoord(*dbPath)
		defer db.Close()
		pending, err := db.PendingApprovals(100)
		if err != nil {
			fmt.Fprintf(os.Stderr, "approve: %v\n", err)
			os.Exit(1)
		}
		if len(pending) == 0 {
			fmt.Println("Nothing is waiting for approval.")
			return
		}
		for _, a := range pending {
			fmt.Printf("%s  %s  %s  (%s, %s)\n    %s\n", a.ID, a.AgentID, a.Rule,
				a.CreatedAt.Local().Format("15:04 02/01"), taskOrNone(a.TaskID), a.Command)
		}
	case "yes", "no":
		fs := flag.NewFlagSet("approve "+args[0], flag.ExitOnError)
		dbPath := dbFlag(fs)
		note := fs.String("note", "", "Why — shown to the agent")
		by := fs.String("by", coord.OwnerUserID, "Who is deciding")
		// A person's command. An agent that could say yes to its own request
		// would not be behind a gate at all.
		if os.Getenv("BOMCLAW_AGENT_ID") != "" || os.Getenv("BOMCLAW_TASK_ID") != "" || os.Getenv(approvals.PolicyEnv) != "" {
			fmt.Fprintln(os.Stderr, "approve: this is the person's decision, and cannot be made from inside an agent's turn.")
			os.Exit(1)
		}
		id, _ := parseLeading(fs, args[1:])
		if id == "" {
			approveUsage()
			os.Exit(1)
		}
		db := openCoord(*dbPath)
		defer db.Close()
		a, task, wake, err := db.ResolveApproval(id, args[0] == "yes", *by, *note, time.Now(), 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "approve: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s %s: %s\n", a.ID, a.State, a.Command)
		switch {
		case task != nil:
			fmt.Printf("%s is back in the queue with the answer.\n", task.ID)
		case len(wake) > 0:
			fmt.Printf("%s was told in the thread it asked from.\n", a.AgentID)
		default:
			fmt.Printf("%s asked from its chat with you: tell it there to run the command again.\n", a.AgentID)
		}
		for _, who := range wake {
			gateway.NotifyAgents(db, who, "", "about a decided approval")
		}
	default:
		approveUsage()
		os.Exit(1)
	}
}

// approveCheck is the gate itself, run as a pre-tool hook inside an agent's
// CLI. It prints a decision for the hook dispatcher and exits 0; any other
// exit is a failure of the gate, which the dispatcher — fail-closed for this
// hook — turns into a refusal.
func approveCheck(stdin io.Reader, stdout io.Writer, dbPath string) int {
	var p plugins.HookPayload
	raw, _ := io.ReadAll(io.LimitReader(stdin, 8<<20))
	if err := json.Unmarshal(raw, &p); err != nil {
		fmt.Fprintf(os.Stderr, "approve check: unreadable payload: %v\n", err)
		return 1
	}
	command, _ := p.Input["command"].(string)
	if strings.TrimSpace(command) == "" {
		return 0
	}
	policy, err := approvals.PolicyFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "approve check: %v\n", err)
		return 1
	}
	// Most commands match no rule; they must not pay for opening a database.
	if _, gated := approvals.Matching(policy.Rules, command); !gated {
		return 0
	}
	agent := strings.TrimSpace(os.Getenv("BOMCLAW_AGENT_ID"))
	if agent == "" {
		fmt.Fprintln(os.Stderr, "approve check: BOMCLAW_AGENT_ID is not set, so the request has nobody to belong to")
		return 1
	}
	if policy.DB != "" {
		dbPath = policy.DB // the gateway's own, when it is not the default
	}
	db, err := coord.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "approve check: %v\n", err)
		return 1
	}
	defer db.Close()
	d, told, err := approvals.Check(db, policy, agent, strings.TrimSpace(os.Getenv("BOMCLAW_TASK_ID")),
		strings.TrimSpace(os.Getenv("BOMCLAW_MENTION_ID")), command, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "approve check: %v\n", err)
		return 1
	}
	if told != nil {
		// Ring the agent's own gateway: it is the one with a phone to reach.
		gateway.NotifyAgents(db, agent, "", "about an approval request")
	}
	if d.Decision != "" {
		_ = json.NewEncoder(stdout).Encode(d)
	}
	return 0
}

func taskOrNone(id string) string {
	if id == "" {
		return "no task"
	}
	return id
}
