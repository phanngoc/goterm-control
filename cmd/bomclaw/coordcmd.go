package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
)

// The task/inbox commands are the surface an agent uses to hand work to its
// peer. They talk straight to the shared coordination database rather than
// through a gateway: an agent already has shell access, and a direct write
// keeps working when the peer's gateway is down.

// openCoord resolves the shared database from flags, falling back to the same
// default path the gateways use.
//
// Inside a customer's sandbox the database is out of reach on purpose (it
// holds every workspace), and the commands that work there go through the
// gateway (remotecli.go) before getting here. Anything else says so plainly:
// the raw error is a confusing "mkdir … file exists".
func openCoord(dbPath string) *coord.DB {
	if turnScope() == nil && inSandbox() {
		fmt.Fprintf(os.Stderr, "bomclaw: this command needs the shared database, which a sandboxed turn cannot open.\n"+
			"Available here: %s\n", remoteList())
		os.Exit(1)
	}
	if turnScope() != nil && dbPath != coord.DefaultPath() {
		fmt.Fprintln(os.Stderr, "bomclaw: --db is not available inside a sandboxed turn")
		os.Exit(1)
	}
	db, err := coord.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "coord: %v\n", err)
		os.Exit(1)
	}
	return db
}

// agentFlag registers the identity flag. The gateway exports BOMCLAW_AGENT_ID
// into every CLI subprocess it spawns, so an agent's own shell commands are
// attributed correctly.
//
// There is deliberately NO fallback default. A wrong-but-plausible id is worse
// than no id: it silently files one agent's tasks, notes and messages under
// another agent's name, and nothing about the output looks wrong.
func agentFlag(fs *flag.FlagSet) *string {
	return fs.String("agent", os.Getenv("BOMCLAW_AGENT_ID"),
		"This agent's id (default $BOMCLAW_AGENT_ID)")
}

// requireAgent exits with a clear message when identity is unknown, rather than
// writing rows under a guessed name.
func requireAgent(id string) string {
	if strings.TrimSpace(id) == "" {
		fmt.Fprintln(os.Stderr,
			"error: this agent's id is unknown.\n"+
				"Pass --agent <id>, or set BOMCLAW_AGENT_ID (the gateway exports it automatically).")
		os.Exit(1)
	}
	// A sandboxed turn is the agent its token says, whatever a flag says.
	if sc := turnScope(); sc != nil && id != sc.Agent {
		fmt.Fprintln(os.Stderr, "error: a sandboxed turn acts only as its own agent")
		os.Exit(1)
	}
	return id
}

// parseLeading lets flags follow a positional argument. Go's flag package
// stops at the first non-flag token, so `ch post ch_general --thread X "hi"`
// silently ignored --thread and then failed on a missing identity — while
// being exactly how anyone, agent or person, would type it.
//
// It peels off one leading positional, re-parses what is left for flags, and
// returns the remainder. A body that itself starts with "-" would still be
// taken for a flag; quote it, as you would anywhere else.
func parseLeading(fs *flag.FlagSet, args []string) (first string, rest []string) {
	fs.Parse(args)
	if fs.NArg() == 0 {
		return "", nil
	}
	first = fs.Arg(0)
	fs.Parse(fs.Args()[1:])
	return first, fs.Args()
}

func dbFlag(fs *flag.FlagSet) *string {
	return fs.String("db", coord.DefaultPath(), "Shared coordination database")
}

func runTask(args []string) {
	if len(args) == 0 {
		taskUsage()
		os.Exit(1)
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "new":
		fs := flag.NewFlagSet("task new", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		title := fs.String("title", "", "Short summary of the work (required)")
		body := fs.String("body", "", "Full description")
		to := fs.String("to", "", "Assign to a specific agent (default: any agent may claim)")
		priority := fs.Int("priority", 0, "Higher is claimed first")
		depth := fs.Int("depth", 0, "Chain depth when an agent spawns follow-up work")
		context := fs.String("context", "", "Existing context id to attach this task to")
		thread := fs.String("thread", "", "Root message id of the conversation this work came out of")
		channel := fs.String("channel", "", "Project this work belongs to (default: the thread's)")
		// A goal is a root task with a bar written on it. Until now only
		// `task sub` could set one, so the only tasks that could carry criteria
		// were the ones nobody was opening a goal with.
		acceptance := fs.String("acceptance", "", "How anyone knows this is done — the bar it is judged against")
		wakeMe := fs.Bool("wake-me", false, "Name me in the thread when it finishes, so I pick the result up and carry on (needs --thread)")
		level, backlog, after := ticketFlags(fs)
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		me := requireAgent(*agent)
		afterIDs := splitIDs(*after)
		// The return leg needs somewhere to come back to: the result is
		// posted into the thread, and that post is what names the caller.
		if *wakeMe && *thread == "" {
			fmt.Fprintln(os.Stderr, "task new: --wake-me needs --thread: the result comes back as a line in that thread naming you. "+
				"From inside a task, use `bomclaw task sub` and `task block --on children` instead — that is the same wait, for a task.")
			os.Exit(1)
		}
		// Work opened from a conversation belongs to that conversation's
		// project. Without this the board loses it the moment it is scoped.
		channelID := *channel
		if channelID == "" && *thread != "" {
			channelID = threadChannel(db, *thread)
		}
		// Work handed to a peer from inside a task stays in that task's
		// project. `task sub` inherits it from the parent row; this is the
		// other half — `task new --to <peer>` opens a root task with nothing to
		// inherit from, and five real pieces of work left a project this way
		// before anybody noticed. The gateway exports it per run.
		if channelID == "" {
			channelID = strings.TrimSpace(os.Getenv("BOMCLAW_TASK_CHANNEL"))
		}
		// A sandboxed turn opens work in its workspace's rooms only, for
		// agents of that workspace, out of its own threads.
		if sc := turnScope(); sc != nil {
			if *thread != "" {
				scopedThread(db, "task new", *thread)
			}
			channelID = scopedChannel(db, "task new", channelID)
			if *to != "" && !agentInScope(db, sc, *to) {
				outOfScope("task new", "agent "+*to)
			}
			for _, id := range afterIDs {
				scopedTask(db, "task new", id)
			}
		}
		task, err := db.CreateTask(coord.NewTask{
			CreatedBy: me, AssignedTo: *to, Title: *title, Body: *body,
			Priority: *priority, Depth: *depth, ContextID: *context,
			ChannelID: channelID, Acceptance: *acceptance,
			Level: *level, Backlog: *backlog, After: afterIDs,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "task new: %v\n", err)
			os.Exit(1)
		}
		// Work that came out of a conversation stays attached to it, in both
		// directions: the thread knows which task it produced, and the task
		// knows where to report back. Without this the agent does as it is
		// told — open a task for the big thing — and the context stays behind.
		if *thread != "" {
			if err := db.BindThreadToTask(*thread, task.ID); err != nil {
				fmt.Fprintf(os.Stderr, "task new: created %s but could not bind it to the thread: %v\n", task.ID, err)
				os.Exit(1)
			}
			if _, _, err := db.PostMessage(coord.NewChannelMessage{
				ChannelID: threadRoom(db, *thread), ThreadRoot: *thread, AuthorID: me,
				Body: fmt.Sprintf("Đã mở task %s cho việc này: %s", task.ID, *title),
			}); err != nil {
				fmt.Fprintf(os.Stderr, "task new: bound, but could not say so in the thread: %v\n", err)
			}
		}
		if *wakeMe {
			if err := db.SetTaskReturn(task.ID, me); err != nil {
				fmt.Fprintf(os.Stderr, "task new: created %s but could not record the return leg: %v\n", task.ID, err)
				os.Exit(1)
			}
		}
		// Ring the agent that can take it. Failure is fine — its poll finds
		// the task anyway; this only removes the wait.
		gateway.NotifyTaskCreated(db, task)
		fmt.Println(task.ID)
		backlogHint(task)
		afterHint(db, task)

	case "sub":
		// A child of a task this agent holds: inherits context, one level deeper.
		fs := flag.NewFlagSet("task sub", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		parent := fs.String("parent", "", "The task you are splitting (required)")
		title := fs.String("title", "", "Short summary of the piece (required)")
		body := fs.String("body", "", "Full description — enough that whoever claims it needs nothing else (required)")
		acceptance := fs.String("acceptance", "", "How the claimer knows it is done")
		inputs := fs.String("input", "", "Comma-separated artifact ids to hand down")
		to := fs.String("to", "", "Assign to a specific agent (default: any agent may claim)")
		priority := fs.Int("priority", 0, "Higher is claimed first")
		level, backlog, after := ticketFlags(fs)
		fs.Parse(rest)
		if *parent == "" {
			fmt.Fprintln(os.Stderr, "task sub: --parent is required")
			os.Exit(1)
		}
		// The piece is handed to an agent that has none of this conversation,
		// and comes back as a few hundred characters. What tells either side
		// it is finished has to be written down at the handover.
		if strings.TrimSpace(*acceptance) == "" {
			fmt.Fprintln(os.Stderr, "task sub: --acceptance is required: say how whoever claims this knows it is done — "+
				"numbered and checkable, and `check: <command>` on a line of its own where a command can settle it.")
			os.Exit(1)
		}
		var inputIDs []string
		for _, id := range strings.Split(*inputs, ",") {
			if id = strings.TrimSpace(id); id != "" {
				inputIDs = append(inputIDs, id)
			}
		}

		db := openCoord(*dbPath)
		defer db.Close()
		// A turn splits its workspace's work, for its workspace's agents,
		// handing down its workspace's artifacts.
		scopedTask(db, "task sub", *parent)
		if *to != "" {
			scopedAgent(db, "task sub", *to)
		}
		for _, id := range inputIDs {
			scopedArtifact(db, "task sub", id)
		}
		afterIDs := splitIDs(*after)
		for _, id := range afterIDs {
			scopedTask(db, "task sub", id)
		}
		child, err := db.CreateSubTask(*parent, requireAgent(*agent), coord.NewTask{
			AssignedTo: *to, Title: *title, Body: *body, Priority: *priority,
			Acceptance: *acceptance, Inputs: inputIDs,
			Level: *level, Backlog: *backlog, After: afterIDs,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "task sub: %v\n", err)
			os.Exit(1)
		}
		gateway.NotifyTaskCreated(db, child)
		fmt.Println(child.ID)
		afterHint(db, child)
		// A backlog child never finishes until it is started, so the usual
		// promise would be false; backlogHint says what to do instead.
		if child.State == coord.TaskBacklog {
			backlogHint(child)
		}
		if p, err := db.GetTask(*parent); err == nil && p.State == coord.TaskBlocked && p.BlockedOn == coord.BlockedOnChildren {
			// An epic or story nobody held is parked by the split itself
			// (coord.parkOnChildren); one already waiting stays waiting.
			fmt.Fprintf(os.Stderr, "(%s waits on its children; the last one to finish wakes it with their results)\n", *parent)
		} else if child.State != coord.TaskBacklog {
			fmt.Fprintf(os.Stderr, "(when every child is done, `bomclaw task block --id %s --on children` wakes you with their results)\n", *parent)
		}

	case "after":
		// Dependencies on a ticket that already exists: order backlog tickets
		// after the fact, or drop one that failed or was closed so the work
		// goes ahead. See coord/deps.go.
		fs := flag.NewFlagSet("task after", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "The ticket that waits (required)")
		on := fs.String("on", "", "Comma-separated task ids it should wait for")
		drop := fs.String("drop", "", "Comma-separated task ids it should no longer wait for")
		fs.Parse(rest)
		if *id == "" || (*on == "") == (*drop == "") {
			fmt.Fprintln(os.Stderr, "Usage: bomclaw task after --id <task> (--on id1,id2 | --drop id1,id2)")
			os.Exit(1)
		}
		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task after", *id)
		// Both lists are scoped: a turn may not make its ticket wait on one it
		// cannot see, nor lift a wait the host put on it for one outside its
		// workspace — that is a person's call, like cancel and answer.
		onIDs, dropIDs := splitIDs(*on), splitIDs(*drop)
		for _, n := range append(append([]string{}, onIDs...), dropIDs...) {
			scopedTask(db, "task after", n)
		}
		me := requireAgent(*agent)
		var err error
		if len(onIDs) > 0 {
			err = db.AddTaskDeps(*id, me, onIDs)
		} else {
			err = db.DropTaskDeps(*id, me, dropIDs)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "task after: %v\n", err)
			os.Exit(1)
		}
		deps, _ := db.TaskDeps(*id)
		if len(deps) == 0 {
			fmt.Printf("%s waits for nothing now\n", *id)
			return
		}
		fmt.Printf("%s waits for:\n", *id)
		printDeps(os.Stdout, db, *id, deps, "  ")

	case "start":
		// Backlog → queue, through the workflow's gate: a task needs its plan
		// and acceptance, an epic or story a child. See coord/ticket.go.
		fs := flag.NewFlagSet("task start", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		fs.Parse(rest)
		if *id == "" {
			fmt.Fprintln(os.Stderr, "Usage: bomclaw task start --id <task>")
			os.Exit(1)
		}
		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task start", *id)
		by := *agent
		if strings.TrimSpace(by) == "" {
			by = "human"
		}
		if turnScope() != nil {
			by = requireAgent(by)
		}
		task, err := db.StartTask(*id, by)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task start: %v\n", err)
			os.Exit(1)
		}
		gateway.NotifyTaskCreated(db, task)
		fmt.Printf("%s → %s\n", task.ID, task.State)

	case "plan":
		// The plan is an artifact titled "plan" — artifact put underneath; a
		// second plan is a new version, and the newest is the plan.
		fs := flag.NewFlagSet("task plan", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		file := fs.String("file", "", "The plan, as markdown (default: stdin)")
		fs.Parse(rest)
		if *id == "" {
			fmt.Fprintln(os.Stderr, "Usage: bomclaw task plan --id <task> --file plan.md")
			os.Exit(1)
		}
		if *file != "" && turnScope() != nil {
			fmt.Fprintln(os.Stderr, "task plan: --file is read on the sandbox's side; pipe the content in instead")
			os.Exit(1)
		}
		content, err := readContent(*file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task plan: %v\n", err)
			os.Exit(1)
		}
		name := ""
		if *file != "" {
			name = filepath.Base(*file)
		}
		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task plan", *id)
		a, version, err := db.PutPlan(*id, requireAgent(*agent), content, name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task plan: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s plan v%d: %s\n", *id, version, a.ID)

	case "review":
		// Step 4 of the workflow on the board: the ticket's PR is waiting for
		// a review. A stage beside the state, not a state — the task stays
		// open, and `task done` ends the review. See coord/review.go.
		fs := flag.NewFlagSet("task review", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		pr := fs.String("pr", "", "The PR in review: its link, owner/name#N, or its number (the project's repo this folder's git origin is, else its primary repo)")
		clear := fs.Bool("clear", false, "Take it out of review without finishing it (changes asked for, PR closed)")
		originFlag := fs.String("origin", "", "owner/name of the GitHub origin a bare --pr number was typed under (a sandbox's client sets it; on the host it is read from git)")
		fs.Parse(rest)
		if *id == "" || (*pr == "") == !*clear {
			fmt.Fprintln(os.Stderr, "Usage: bomclaw task review --id <task> (--pr <url|owner/name#N|N> | --clear)")
			os.Exit(1)
		}
		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task review", *id)
		by := *agent
		if strings.TrimSpace(by) == "" {
			by = "human"
		}
		if turnScope() != nil {
			by = requireAgent(by)
		}
		var (
			task *coord.Task
			err  error
		)
		if *clear {
			task, err = db.ClearTaskReview(*id, by)
		} else {
			// A bare number picks among the project's repos by the folder it
			// was typed in: `git remote origin` here (coord.ResolvePR). Not
			// for a sandboxed turn's command, which runs in the gateway's
			// folder — its client read the sandbox's origin and passed it as
			// --origin (runRemote).
			origin := strings.TrimSpace(*originFlag)
			if origin != "" {
				if _, err := coord.ParseGitHubRepo(origin); err != nil {
					fmt.Fprintf(os.Stderr, "task review: --origin: %v\n", err)
					os.Exit(1)
				}
			} else if turnScope() == nil && isBarePR(*pr) {
				repo, present := gitOrigin(".")
				if present && repo == "" {
					fmt.Fprintln(os.Stderr, "task review: this folder's git origin is not a GitHub repo, so a PR number names nothing — give the PR's link")
					os.Exit(1)
				}
				origin = repo
			}
			var link string
			channel := ""
			if t, gerr := db.GetTask(*id); gerr == nil {
				channel = t.ChannelID
			}
			if link, err = db.ResolvePR(channel, origin, *pr); err == nil {
				task, err = db.SetTaskReview(*id, by, link)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "task review: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s [%s] %s\n", task.ID, task.State, stageLine(task))

	case "claim":
		fs := flag.NewFlagSet("task claim", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		asJSON := fs.Bool("json", false, "Print the whole task as JSON")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		me := requireAgent(*agent)
		var (
			task *coord.Task
			err  error
		)
		// A turn takes work from its own workspace's queue only.
		if sc := turnScope(); sc != nil {
			var rooms []string
			if rooms, err = scopedRooms(db, sc); err == nil {
				task, err = db.ClaimTaskIn(me, rooms)
			}
		} else {
			task, err = db.ClaimTask(me)
		}
		if errors.Is(err, coord.ErrNoTask) {
			fmt.Fprintln(os.Stderr, "no claimable task")
			os.Exit(2) // distinct from a real failure so scripts can branch
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "task claim: %v\n", err)
			os.Exit(1)
		}
		if *asJSON {
			b, _ := json.MarshalIndent(task, "", "  ")
			fmt.Println(string(b))
			return
		}
		fmt.Printf("%s\nattempts: %d (pass this to `task done --attempts`)\n\n%s\n\n%s\n",
			task.ID, task.Attempts, task.Title, task.Body)

	case "done", "fail", "reject":
		fs := flag.NewFlagSet("task "+sub, flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		result := fs.String("result", "", "What came of it")
		attempts := fs.Int("attempts", 0, "The attempts value from claim — guards against a lost lease")
		score := fs.Int("score", 0, "A verification's grade of the goal it read, 1–10")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task "+sub, *id)

		// A verification's verdict carries a grade: pass/fail says whether
		// the bar was met, the score says by how much, and the economics
		// report compares agents on it. Asked for here rather than trusted to
		// the prompt, so a verdict without one is sent back at once.
		if t, err := db.GetTask(*id); err == nil && t.Kind == coord.KindVerify && sub != "fail" {
			if *score == 0 {
				fmt.Fprintf(os.Stderr, "task %s: %s is a verification: add --score 1-10 (see the rubric in its body)\n", sub, *id)
				os.Exit(1)
			}
			if err := db.SetScore(*id, *score); err != nil {
				fmt.Fprintf(os.Stderr, "task %s: %v\n", sub, err)
				os.Exit(1)
			}
		} else if *score != 0 {
			fmt.Fprintf(os.Stderr, "task %s: --score is only for verifications; ignored\n", sub)
		}

		state := coord.TaskCompleted
		switch sub {
		case "fail":
			// The work broke.
			state = coord.TaskFailed
		case "reject":
			// The work ran and the answer is no. A different fact from `fail`,
			// and the state for it has existed unused since the table was
			// written — this is where it belongs.
			state = coord.TaskRejected
		}
		// Without an explicit fencing token, fall back to whatever the row
		// says now: still correct for the common single-claim case.
		if *attempts == 0 {
			t, err := db.GetTask(*id)
			if err != nil {
				fmt.Fprintf(os.Stderr, "task %s: %v\n", sub, err)
				os.Exit(1)
			}
			*attempts = t.Attempts
		}
		if err := db.FinishTask(*id, requireAgent(*agent), state, *result, *attempts); err != nil {
			fmt.Fprintf(os.Stderr, "task %s: %v\n", sub, err)
			os.Exit(1)
		}
		fmt.Printf("%s → %s\n", *id, state)

	case "cancel":
		// A person stopping work. Takes every unfinished child with it: a
		// canceled parent never comes back for their results.
		fs := flag.NewFlagSet("task cancel", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()
		children, err := db.CancelTaskTree(*id, requireAgent(*agent))
		if err != nil {
			fmt.Fprintf(os.Stderr, "task cancel: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s canceled", *id)
		if len(children) > 0 {
			fmt.Printf(" — and %d unfinished child task(s): %s", len(children), strings.Join(children, ", "))
		}
		fmt.Println()

	case "close":
		// An agent ending a task that should not run — a duplicate, work done
		// another way — with the reason on the record. Cancel stays the
		// person's "stop".
		fs := flag.NewFlagSet("task close", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		reason := fs.String("reason", "", "Why it ends without running: duplicate of t_…, already done in …, plan changed (required)")
		fs.Parse(rest)
		if *id == "" {
			fmt.Fprintln(os.Stderr, "Usage: bomclaw task close --id <task> --reason \"duplicate of t_…\"")
			os.Exit(1)
		}
		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task close", *id)
		children, err := db.CloseTask(*id, requireAgent(*agent), *reason)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task close: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s closed: %s", *id, strings.TrimSpace(*reason))
		if len(children) > 0 {
			fmt.Printf(" — and %d unfinished child task(s)", len(children))
		}
		fmt.Println()

	case "progress":
		// The agent's own "here is how far I got". Fed into the next run's
		// prompt, so a run that hits its time cap loses nothing it wrote down.
		fs := flag.NewFlagSet("task progress", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		note := fs.String("note", "", "Where the work stands and what is left (required)")
		attempts := fs.Int("attempts", 0, "The attempts value from claim (default: read from the task)")
		fs.Parse(rest)
		if *note == "" && fs.NArg() > 0 {
			*note = strings.Join(fs.Args(), " ")
		}

		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task progress", *id)
		if *attempts == 0 {
			*attempts = currentAttempts(db, *id, "task progress")
		}
		if err := db.SetCheckpoint(*id, requireAgent(*agent), *attempts, *note); err != nil {
			fmt.Fprintf(os.Stderr, "task progress: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s checkpoint recorded\n", *id)

	case "block":
		// Park the task until a person answers or its children finish. The
		// run ends right after; the system calls you back when it is unblocked.
		fs := flag.NewFlagSet("task block", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		on := fs.String("on", coord.BlockedOnHuman, "What it waits for: human | children")
		note := fs.String("note", "", "Where the work stands and the evidence behind the ask (kept for the next run)")
		ask := fs.String("ask", "", "The one question the person must answer (--on human); shown to them as written")
		attempts := fs.Int("attempts", 0, "The attempts value from claim (default: read from the task)")
		fs.Parse(rest)
		if *on == coord.BlockedOnHuman && strings.TrimSpace(*ask) == "" && strings.TrimSpace(*note) == "" {
			fmt.Fprintln(os.Stderr, "task block: --on human needs --ask \"<one question>\" (and usually --note)")
			os.Exit(2)
		}

		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task block", *id)
		if *attempts == 0 {
			*attempts = currentAttempts(db, *id, "task block")
		}
		if err := db.BlockTaskAsking(*id, requireAgent(*agent), *attempts, *on, *note, *ask); err != nil {
			fmt.Fprintf(os.Stderr, "task block: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s → blocked on %s\n", *id, *on)
		// The wake comes when every child has finished, and a child in the
		// backlog is never claimed, so it never finishes on its own — nor
		// does one queued behind it (coord.ChildWait). Said now, while the
		// agent can still act on it, rather than discovered as a parent
		// that waits forever.
		if *on == coord.BlockedOnChildren {
			if w, err := db.WaitOnChildren(*id); err == nil && len(w.Backlog)+len(w.Parked) > 0 {
				fmt.Fprintf(os.Stderr, "warning: %d child task(s) wait on the backlog — nothing claims them, so %s is not woken "+
					"until they are started and finish:\n", len(w.Backlog)+len(w.Parked), *id)
				for _, c := range w.Backlog {
					fmt.Fprintf(os.Stderr, "  bomclaw task start --id %s\n", c.ID)
				}
				for _, c := range w.Parked {
					fmt.Fprintf(os.Stderr, "  %s waits on a ticket in the backlog (bomclaw task show --id %s)\n", c.ID, c.ID)
				}
			}
		}

	case "unblock", "answer":
		// A person (or the last child) freeing a blocked task. --note is the
		// answer; it lands in the checkpoint so the next run reads it.
		fs := flag.NewFlagSet("task "+sub, flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		note := fs.String("note", "", "The answer, or why it is free now")
		fs.Parse(rest)
		if *note == "" && fs.NArg() > 0 {
			*note = strings.Join(fs.Args(), " ")
		}

		db := openCoord(*dbPath)
		defer db.Close()
		by := *agent
		if strings.TrimSpace(by) == "" {
			by = "human"
		}
		// The answer is merged into the checkpoint by UnblockTask itself, in the
		// same guarded statement — so it cannot land on a task that turns out
		// not to be blocked, and the admin API gets the same behaviour for free.
		if err := db.UnblockTask(*id, by, *note); err != nil {
			fmt.Fprintf(os.Stderr, "task %s: %v\n", sub, err)
			os.Exit(1)
		}
		gateway.NotifyAgents(db, "", "", "about unblocked "+*id)
		fmt.Printf("%s → submitted\n", *id)

	case "resume":
		// Reopen a task the system gave up on (exhausted attempts or
		// continuations). A person's call; grants more of whichever ran out.
		fs := flag.NewFlagSet("task resume", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		more := fs.Int("more", 5, "How many more attempts/continuations to allow")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()
		by := *agent
		if strings.TrimSpace(by) == "" {
			by = "human"
		}
		if err := db.ResumeTask(*id, by, *more); err != nil {
			fmt.Fprintf(os.Stderr, "task resume: %v\n", err)
			os.Exit(1)
		}
		gateway.NotifyAgents(db, "", "", "about resumed "+*id)
		fmt.Printf("%s → submitted (+%d)\n", *id, *more)

	case "list":
		fs := flag.NewFlagSet("task list", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		state := fs.String("state", "", "Filter by state")
		mine := fs.Bool("mine", false, "Only tasks involving this agent")
		limit := fs.Int("limit", 30, "Max rows")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		f := coord.TaskFilter{State: *state, Limit: *limit}
		if *mine {
			f.AgentID = *agent
		}
		var (
			tasks []coord.Task
			err   error
		)
		if sc := turnScope(); sc != nil {
			tasks, err = workspaceTasks(db, sc, f)
		} else {
			tasks, err = db.ListTasks(f)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "task list: %v\n", err)
			os.Exit(1)
		}
		if len(tasks) == 0 {
			fmt.Println("no tasks")
			return
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tSTATE\tLEVEL\tFROM→TO\tAGE\tTITLE")
		for _, t := range tasks {
			to := t.AssignedTo
			if t.ClaimedBy != "" {
				to = t.ClaimedBy
			}
			if to == "" {
				to = "any"
			}
			state := t.State
			if t.Stage != "" {
				state += "·" + t.Stage
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s→%s\t%s\t%s\n",
				t.ID, state, orDash(t.Level), t.CreatedBy, to, age(t.CreatedAt), truncate(t.Title, 50))
		}
		w.Flush()

	case "accept":
		// Writing the bar for a goal that arrived without one. Write-once: an
		// agent that can lower the bar it is judged against is not being
		// judged.
		fs := flag.NewFlagSet("task accept", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		acceptance := fs.String("acceptance", "", "What makes this done — numbered and checkable")
		fs.Parse(rest)
		if *acceptance == "" && fs.NArg() > 0 {
			*acceptance = strings.Join(fs.Args(), " ")
		}

		db := openCoord(*dbPath)
		defer db.Close()
		// `task start` sends a ticket without criteria here, from a
		// sandboxed turn too — which may write them on its own tasks only.
		scopedTask(db, "task accept", *id)
		if err := db.SetAcceptance(*id, *acceptance); err != nil {
			fmt.Fprintf(os.Stderr, "task accept: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s will be judged against:\n%s\n", *id, *acceptance)

	case "tree":
		// How far along is this goal? Before ContextProgress the answer meant
		// walking parent_id by hand, so in practice nobody asked it.
		fs := flag.NewFlagSet("task tree", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id := fs.String("id", "", "Any task in the tree (required)")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()
		task, err := db.GetTask(*id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task tree: %v\n", err)
			os.Exit(1)
		}
		p, err := db.ContextProgress(task.ContextID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task tree: %v\n", err)
			os.Exit(1)
		}
		if p.Goal != nil {
			fmt.Printf("%s  [%s]  %s\n", p.Goal.ID, p.Goal.State, p.Goal.Title)
			if p.Goal.Acceptance != "" {
				fmt.Printf("accepted if:\n%s\n", p.Goal.Acceptance)
			}
		}
		fmt.Printf("%s   %d tasks, %d runs, last moved %s\n",
			p.ContextID, p.Total, p.Runs, age(p.LastMovedAt))
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprint(w, "STATE\tCOUNT\n")
		for _, st := range []string{coord.TaskBacklog, coord.TaskSubmitted, coord.TaskWorking, coord.TaskBlocked,
			coord.TaskCompleted, coord.TaskFailed, coord.TaskCanceled, coord.TaskRejected} {
			if n := p.ByState[st]; n > 0 {
				fmt.Fprintf(w, "%s\t%d\n", st, n)
			}
		}
		w.Flush()
		if len(p.Open) == 0 {
			// Said plainly, because "nothing open" is not "goal met" and the
			// difference is the whole reason this command exists.
			fmt.Println("\nNothing is open. That means the pieces that exist are finished —\n" +
				"whether the goal is met is a separate question, answered against the criteria above.")
			return
		}
		fmt.Printf("\nStill open (%d):\n", len(p.Open))
		w = tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		for _, o := range p.Open {
			who := orAny(o.ClaimedBy, o.AssignedTo)
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n", shortID(o.ID), o.State, orDash(o.Level), who, truncate(o.Title, 50))
			// Its dependencies sit in the title column, under the title: empty
			// cells keep the table's columns lined up.
			if deps, err := db.TaskDeps(o.ID); err == nil && len(deps) > 0 {
				var b strings.Builder
				printDeps(&b, db, o.ID, deps, "")
				for _, line := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
					fmt.Fprintf(w, "  \t\t\t\t%s\n", line)
				}
			}
		}
		w.Flush()

	case "show":
		fs := flag.NewFlagSet("task show", flag.ExitOnError)
		dbPath := dbFlag(fs)
		id := fs.String("id", "", "Task id (required)")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()
		scopedTask(db, "task show", *id)

		task, err := db.GetTask(*id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "task show: %v\n", err)
			os.Exit(1)
		}
		events, _ := db.TaskEvents(*id)
		runs, _ := db.TaskRuns(*id)
		state := task.State
		if task.FailReason != "" {
			state += " (" + task.FailReason + ")"
		} else if task.BlockedOn != "" {
			state += " on " + task.BlockedOn
		}
		fmt.Printf("%s  [%s]  %s\n", task.ID, state, task.Title)
		fmt.Printf("from %s → %s   attempts %d/%d   continuations %d/%d   depth %d   kind %s",
			task.CreatedBy, orAny(task.ClaimedBy, task.AssignedTo), task.Attempts, task.MaxAttempts,
			task.Continuations, task.MaxContinuations, task.Depth, task.Kind)
		if task.Level != "" {
			fmt.Printf("   level %s", task.Level)
		}
		fmt.Println()
		if task.Stage != "" || task.PRURL != "" {
			fmt.Println(stageLine(task))
		}
		if task.State == coord.TaskBacklog {
			// What `task start` would say, before anyone has to run it.
			if missing, err := db.StartMissing(task); err == nil && len(missing) > 0 {
				fmt.Printf("backlog: before `bomclaw task start` it needs:\n  - %s\n", strings.Join(missing, "\n  - "))
			} else if err == nil {
				fmt.Printf("backlog: ready — bomclaw task start --id %s\n", task.ID)
			}
		}
		if deps, err := db.TaskDeps(task.ID); err == nil && len(deps) > 0 {
			printDeps(os.Stdout, db, task.ID, deps, "")
		}
		if waiting, err := db.TaskDependents(task.ID); err == nil && len(waiting) > 0 {
			for _, d := range waiting {
				if !depVisible(db, d.ChannelID) {
					fmt.Printf("chờ ticket này: %s (%s)\n", hiddenTicket, d.State)
					continue
				}
				fmt.Printf("chờ ticket này: %s (%s) %s\n", d.TaskID, d.State, truncate(d.Title, 60))
			}
		}
		if dir, shared := db.TaskWorkspace(task); dir != "" {
			if shared {
				fmt.Printf("working in: %s (shared by this context)\n", dir)
			} else {
				fmt.Printf("working in: %s (project folder)\n", dir)
			}
		}
		if ref := coord.ParseSessionRef(task.SessionRef); ref.SessionID != "" {
			fmt.Printf("session: %s/%s%s (next run resumes it on %s)\n",
				ref.Provider, shortID(ref.SessionID), accountSuffix(ref.Account), orAny(task.AssignedTo, "any agent"))
		}
		if task.Body != "" {
			fmt.Printf("\n%s\n", task.Body)
		}
		if task.Checkpoint != "" {
			fmt.Printf("\ncheckpoint:\n%s\n", task.Checkpoint)
		}
		if task.Acceptance != "" {
			fmt.Printf("\naccepted if:\n%s\n", task.Acceptance)
		}
		if task.Result != "" {
			fmt.Printf("\nresult:\n%s\n", task.Result)
		}
		if arts, err := db.TaskArtifacts(task.ID); err == nil && len(arts) > 0 {
			fmt.Println("\nartifacts:")
			printArtifacts(arts)
		}
		if len(runs) > 0 {
			fmt.Println("\nruns:")
			for i, r := range runs {
				dur := "…"
				if !r.EndedAt.IsZero() {
					dur = r.EndedAt.Sub(r.StartedAt).Round(time.Second).String()
				}
				line := fmt.Sprintf("  %d. %s  %-10s %-8s %s", i+1, r.StartedAt.Local().Format("15:04:05"), r.Liveness, dur, r.AgentID)
				if r.Note != "" {
					line += "  — " + truncate(r.Note, 70)
				}
				fmt.Println(line)
			}
		}
		if children, _ := db.Children(*id); len(children) > 0 {
			fmt.Printf("\nchildren (%d):\n", len(children))
			for _, c := range children {
				line := fmt.Sprintf("  ↳ %s  [%s]  %s", c.ID, c.State, c.Title)
				if c.ClaimedBy != "" {
					line += "  by " + c.ClaimedBy
				}
				if c.FailReason != "" {
					line += "  (" + c.FailReason + ")"
				}
				fmt.Println(line)
			}
		}
		if len(events) > 0 {
			fmt.Println("\nhistory:")
			hide := scopedTaskIDs(db)
			for _, e := range events {
				fmt.Printf("  %s  %-10s %s %s\n",
					e.CreatedAt.Local().Format("15:04:05"), e.ToState, e.AgentID, hide(e.Note))
			}
		}

	default:
		taskUsage()
		os.Exit(1)
	}
}

// gitOrigin reads `git remote origin` in dir: owner/name when it is a GitHub
// repo, and whether there is an origin at all — present with no repo is an
// origin elsewhere (GitLab, a form ParseGitHubRepo does not read), which a
// caller refuses rather than guess. The URL itself is never returned: it may
// carry a token.
func gitOrigin(dir string) (repo string, present bool) {
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return "", false
	}
	repo, err = coord.ParseGitHubRepo(strings.TrimSpace(string(out)))
	if err != nil {
		return "", true
	}
	return repo, true
}

// stageLine is a task's workflow stage and PR, for `task show` and `task review`.
func stageLine(t *coord.Task) string {
	stage := t.Stage
	if stage == "" {
		stage = "—"
	}
	line := "stage: " + stage
	if t.PRURL != "" {
		line += " · PR: " + t.PRURL
	}
	return line
}

// currentAttempts reads the fencing token off the row when the caller did not
// pass one — correct for the common single-claim case, same as `task done`.
func currentAttempts(db *coord.DB, id, cmd string) int {
	t, err := db.GetTask(id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", cmd, err)
		os.Exit(1)
	}
	return t.Attempts
}

func shortID(s string) string {
	if len(s) > 12 {
		return s[:12] + "…"
	}
	return s
}

func accountSuffix(a string) string {
	if a == "" {
		return ""
	}
	return " (account " + a + ")"
}

// ticketFlags registers --level, --backlog and --after, shared by `task new`
// and `task sub`.
func ticketFlags(fs *flag.FlagSet) (level *string, backlog *bool, after *string) {
	level = fs.String("level", "", "Ticket level: epic | story | task (adds the [Epic]/[Story]/[Task] title prefix)")
	backlog = fs.Bool("backlog", false, "Create it in the backlog: nobody claims it until `bomclaw task start`")
	after = fs.String("after", "", "Comma-separated task ids this one waits for: nobody claims it until all of them are completed")
	return level, backlog, after
}

// splitIDs reads a comma-separated list of task ids.
func splitIDs(s string) []string {
	return coord.CleanIDs(strings.Split(s, ","))
}

// afterHint tells whoever just made a ticket with dependencies what it waits
// for, on stderr so scripts reading the id from stdout are unaffected.
func afterHint(db *coord.DB, t *coord.Task) {
	deps, err := db.TaskDeps(t.ID)
	if err != nil || len(deps) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "(waits for %d: nobody claims it until each is completed)\n", len(deps))
	printDeps(os.Stderr, db, t.ID, deps, "  ")
}

// hiddenTicket stands in for a dependency's id and title when the turn is
// scoped to a workspace the ticket is not in. Its state still shows: it is
// why this ticket waits, and it says nothing about what the other one is.
const hiddenTicket = "(một ticket ngoài workspace này)"

// depVisible reports whether this turn may see a ticket in channelID. Outside
// a scoped turn everything is visible; inside one, only its workspace's rooms
// — the same rule scopedTask applies to an id typed on the command line. A
// ticket whose row is gone has no room and is shown: there is nothing left
// to leak, and its id is what `--drop` needs.
func depVisible(db *coord.DB, channelID string) bool {
	sc := turnScope()
	if sc == nil || channelID == "" {
		return true
	}
	return channelInScope(db, sc, channelID)
}

var taskIDPattern = regexp.MustCompile(`t_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// scopedTaskIDs returns a filter for text shown to a turn: every task id in
// it that names a ticket outside the turn's workspace becomes hiddenTicket.
// History notes carry ids ("after t_…", "no longer after t_…"), including of
// an edge since dropped, so they cannot be filtered by the current edges.
// Outside a turn it returns the text as it is.
func scopedTaskIDs(db *coord.DB) func(string) string {
	sc := turnScope()
	if sc == nil {
		return func(s string) string { return s }
	}
	seen := map[string]bool{}
	return func(s string) string {
		return taskIDPattern.ReplaceAllStringFunc(s, func(id string) string {
			ok, known := seen[id]
			if !known {
				t, err := db.GetTask(id)
				ok = err == nil && channelInScope(db, sc, t.ChannelID)
				seen[id] = ok
			}
			if ok {
				return id
			}
			return hiddenTicket
		})
	}
}

// printDeps writes a ticket's dependencies, one per line ("sau: <id> (state)
// title"), then a warning for each that will not complete by itself — failed
// or closed — with the commands that get the ticket moving again. In a turn
// scoped to a workspace, a dependency outside it shows only its state, and
// its warning sends the turn to a person rather than to `--drop`, which
// would be refused.
func printDeps(w io.Writer, db *coord.DB, taskID string, deps []coord.TaskDep, indent string) {
	for _, d := range deps {
		state := d.State
		if state == "" {
			state = "missing"
		}
		if !depVisible(db, d.ChannelID) {
			fmt.Fprintf(w, "%ssau: %s (%s)\n", indent, hiddenTicket, state)
			continue
		}
		fmt.Fprintf(w, "%ssau: %s (%s) %s\n", indent, d.NeedsID, state, truncate(d.Title, 60))
	}
	for _, d := range coord.StuckDeps(deps) {
		if !depVisible(db, d.ChannelID) {
			fmt.Fprintf(w, "%s⚠ không tự chạy: %s đã %s — chỉ người trong workspace của ticket đó gỡ được phụ thuộc này; hỏi họ, hoặc đóng ticket này\n",
				indent, hiddenTicket, d.State)
			continue
		}
		switch d.State {
		case coord.TaskFailed:
			fmt.Fprintf(w, "%s⚠ không tự chạy: %s đã failed — chạy lại nó (bomclaw task resume --id %s) hoặc bỏ phụ thuộc (bomclaw task after --id %s --drop %s)\n",
				indent, d.NeedsID, d.NeedsID, taskID, d.NeedsID)
		default:
			state := d.State
			if state == coord.TaskCanceled {
				state = "closed"
			} else if state == "" {
				state = "missing"
			}
			fmt.Fprintf(w, "%s⚠ không tự chạy: %s đã %s — bỏ phụ thuộc (bomclaw task after --id %s --drop %s) hoặc đóng ticket này\n",
				indent, d.NeedsID, state, taskID, d.NeedsID)
		}
	}
}

// backlogHint tells whoever just made a backlog ticket how it leaves the
// backlog, on stderr so scripts reading the id from stdout are unaffected.
func backlogHint(t *coord.Task) {
	if t.State != coord.TaskBacklog {
		return
	}
	fmt.Fprintf(os.Stderr, "(in the backlog: nobody claims it until `bomclaw task start --id %s`)\n", t.ID)
}

func taskUsage() {
	fmt.Fprintln(os.Stderr, `Usage: bomclaw task <command>

  new    --title T [--body B] [--to agent] [--acceptance A]  create work (a goal is one with criteria)
         [--level epic|story|task] [--backlog]              a ticket; --backlog parks it until "start"
         [--after id1,id2]                                  nobody claims it until those are completed
  sub    --parent ID --title T --body B [--acceptance A]    split a piece off a task (max 8 open); an epic/story
                                                            nobody holds then waits on its children by itself
         [--to agent] [--input a_id,a_id]                   the body must stand alone: another agent may claim it
         [--level epic|story|task] [--backlog] [--after id1,id2]
  after  --id ID (--on id1,id2 | --drop id1,id2)            make a ticket wait for others, or stop waiting
  plan   --id ID --file plan.md                             attach the ticket's plan (a new version each time)
  start  --id ID                                            backlog → queue; a task needs plan + acceptance,
                                                            an epic/story at least one child
  review --id ID (--pr <url|owner/name#N|N> | --clear)     its PR is waiting for review (stage review); N takes the
                                                            repo of this folder's git origin; --clear ends it
  claim  [--json]                                           take the next claimable task
  done   --id ID [--result R] [--attempts N]                finish it (refused while a child is open; ends review)
  fail   --id ID [--result R] [--attempts N]                give up on it
  cancel --id ID                                            (person) stop it, and every unfinished child with it
  close --id ID --reason R                                  end a task that should not run (duplicate, done, obsolete)
  progress --id ID --note "..."                             record how far you got (fed to the next run)
  block  --id ID --on human|children [--ask "<question>"] [--note "..."]  park it until answered / children finish
  answer --id ID --note "..."                               (person) unblock with an answer
  resume --id ID [--more N]                                 (person) reopen a task the system gave up on
  list   [--state S] [--mine] [--limit N]                   see the queue
  show   --id ID                                            one task: runs, checkpoint, history
  tree   --id ID                                            the whole goal: what is left, what it cost
  accept --id ID --acceptance A                             write what done means (once)

Every command accepts --agent (default $BOMCLAW_AGENT_ID) and --db.`)
}

func runNote(args []string) {
	if len(args) == 0 {
		noteUsage()
		os.Exit(1)
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "add":
		fs := flag.NewFlagSet("note add", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		notesFile := fs.String("file", coord.DefaultNotesFile(), "Markdown file to regenerate")
		title := fs.String("title", "", "One line summary (required)")
		body := fs.String("body", "", "The detail")
		kind := fs.String("kind", coord.KindFact, "fact | decision | result | gotcha")
		tags := fs.String("tags", "", "Comma separated")
		private := fs.Bool("private", false, "Visible only to this agent")
		supersedes := fs.String("supersedes", "", "Id of the note this corrects")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		scope := ""
		if *private {
			scope = *agent
		}
		// A turn's notes are its workspace's (coord.WorkspaceNoteScope), and
		// what it corrects must be one of them.
		sc := turnScope()
		if sc != nil {
			scope = coord.WorkspaceNoteScope(sc.Workspace)
			if *private {
				scope = coord.WorkspacePrivateNoteScope(sc.Workspace, sc.Agent)
			}
			if *supersedes != "" {
				old, err := db.GetNote(*supersedes)
				if err != nil || !slices.Contains(noteScopes(sc), old.Scope) {
					outOfScope("note add", "note "+*supersedes)
				}
			}
		}
		note, err := db.AddNote(coord.NewNote{
			Author: requireAgent(*agent), Scope: scope, Kind: *kind, Title: *title,
			Body: *body, Tags: *tags, Supersedes: *supersedes,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "note add: %v\n", err)
			os.Exit(1)
		}
		// NOTES.md is the operator's shared notes; a workspace's are not in it.
		if sc != nil {
			fmt.Println(note.ID)
			return
		}
		if err := db.WriteNotesFile(*notesFile); err != nil {
			// The note is safely stored; only the readable copy failed.
			fmt.Fprintf(os.Stderr, "note add: saved, but could not rewrite %s: %v\n", *notesFile, err)
		}
		fmt.Println(note.ID)

	case "search":
		fs := flag.NewFlagSet("note search", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		limit := fs.Int("limit", 20, "Max rows")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		var (
			notes []coord.Note
			err   error
		)
		if sc := turnScope(); sc != nil {
			notes, err = db.SearchNotesIn(strings.Join(fs.Args(), " "), noteScopes(sc), *limit)
		} else {
			notes, err = db.SearchNotes(strings.Join(fs.Args(), " "), *agent, *limit)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "note search: %v\n", err)
			os.Exit(1)
		}
		printNotes(notes)

	case "list":
		fs := flag.NewFlagSet("note list", flag.ExitOnError)
		agent, dbPath := agentFlag(fs), dbFlag(fs)
		kind := fs.String("kind", "", "Filter by kind")
		all := fs.Bool("all", false, "Include superseded notes")
		limit := fs.Int("limit", 50, "Max rows")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		f := coord.NoteFilter{Scope: *agent, Kind: *kind, IncludeReplaced: *all, Limit: *limit}
		if sc := turnScope(); sc != nil {
			f.Scopes = noteScopes(sc)
		}
		notes, err := db.ListNotes(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "note list: %v\n", err)
			os.Exit(1)
		}
		printNotes(notes)

	case "render":
		fs := flag.NewFlagSet("note render", flag.ExitOnError)
		dbPath := dbFlag(fs)
		notesFile := fs.String("file", coord.DefaultNotesFile(), "Markdown file to write")
		fs.Parse(rest)

		db := openCoord(*dbPath)
		defer db.Close()

		if err := db.WriteNotesFile(*notesFile); err != nil {
			fmt.Fprintf(os.Stderr, "note render: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(*notesFile)

	default:
		noteUsage()
		os.Exit(1)
	}
}

func printNotes(notes []coord.Note) {
	if len(notes) == 0 {
		fmt.Println("no notes")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tKIND\tSCOPE\tAUTHOR\tAGE\tTITLE")
	for _, n := range notes {
		title := n.Title
		if n.SupersededBy != "" {
			title = "(replaced) " + title
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			n.ID, n.Kind, n.Scope, n.Author, age(n.CreatedAt), truncate(title, 60))
	}
	w.Flush()
}

func noteUsage() {
	fmt.Fprintln(os.Stderr, `Usage: bomclaw note <command>

  add    --title T [--body B] [--kind fact|decision|result|gotcha]
         [--tags a,b] [--private] [--supersedes ID]     record what you learned
  search <words>                                        full-text search
  list   [--kind K] [--all]                             browse
  render [--file PATH]                                  regenerate the markdown file

Notes are append-only: correct one with --supersedes, never by editing.
Every command accepts --agent (default $BOMCLAW_AGENT_ID) and --db.`)
}

func runInbox(args []string) {
	fs := flag.NewFlagSet("inbox", flag.ExitOnError)
	agent, dbPath := agentFlag(fs), dbFlag(fs)
	unread := fs.Bool("unread", false, "Only messages not yet marked read")
	markRead := fs.Bool("mark-read", false, "Mark everything shown as read")
	all := fs.Bool("all", false, "Show the whole cross-agent conversation, not just this agent's inbox")
	limit := fs.Int("limit", 30, "Max rows")
	fs.Parse(args)

	db := openCoord(*dbPath)
	defer db.Close()

	var (
		msgs []coord.Message
		err  error
	)
	if *all {
		msgs, err = db.RecentMessages(*limit)
	} else {
		msgs, err = db.Inbox(requireAgent(*agent), *unread, *limit)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "inbox: %v\n", err)
		os.Exit(1)
	}
	if len(msgs) == 0 {
		fmt.Println("no messages")
		return
	}

	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		flag := " "
		if m.ReadAt.IsZero() {
			flag = "•"
		}
		fmt.Printf("%s %s  %s → %s", flag, m.CreatedAt.Local().Format("01-02 15:04"), m.FromAgent, m.ToAgent)
		if m.TaskID != "" {
			fmt.Printf("  [%s]", m.TaskID)
		}
		fmt.Printf("\n  %s\n", strings.ReplaceAll(m.Body, "\n", "\n  "))
		ids = append(ids, m.ID)
	}

	if *markRead {
		n, err := db.MarkRead(requireAgent(*agent), ids)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mark read: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("\nmarked %d read\n", n)
	}
}

func runMsg(args []string) {
	fs := flag.NewFlagSet("msg", flag.ExitOnError)
	agent, dbPath := agentFlag(fs), dbFlag(fs)
	to := fs.String("to", "", "Recipient agent id (required)")
	taskID := fs.String("task", "", "Attach to a task")
	fs.Parse(args)

	body := strings.Join(fs.Args(), " ")
	if *to == "" || body == "" {
		fmt.Fprintln(os.Stderr, "Usage: bomclaw msg --to <agent> [--task <id>] <message>")
		os.Exit(1)
	}

	db := openCoord(*dbPath)
	defer db.Close()

	if turnScope() != nil {
		scopedMsg(db, requireAgent(*agent), *to, *taskID, body)
		return
	}
	m, err := db.SendMessage(requireAgent(*agent), *to, *taskID, body)
	if err != nil {
		fmt.Fprintf(os.Stderr, "msg: %v\n", err)
		os.Exit(1)
	}
	// A message about a task is read by the task's next run; ring the
	// recipient so that run starts now if the task is waiting (§5.4 comment).
	if *taskID != "" {
		gateway.NotifyAgents(db, *to, "", "about a message on "+*taskID)
	}
	fmt.Println(m.ID)
}

func runAgents(args []string) {
	fs := flag.NewFlagSet("agents", flag.ExitOnError)
	dbPath := dbFlag(fs)
	fs.Parse(args)

	db := openCoord(*dbPath)
	defer db.Close()

	agents, err := db.ListAgents()
	if err != nil {
		fmt.Fprintf(os.Stderr, "agents: %v\n", err)
		os.Exit(1)
	}
	if len(agents) == 0 {
		fmt.Println("no agents registered yet")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tPROVIDER\tMODEL\tLAST SEEN\tADDRESS")
	for _, a := range agents {
		status := "offline"
		if a.Online {
			status = "online"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			a.ID, status, a.Provider, a.Model, age(a.LastSeenAt), a.WSAddr)
	}
	w.Flush()
}

func age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func orAny(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	if fallback != "" {
		return fallback
	}
	return "any"
}

// threadChannel is the PROJECT a thread lives in, or "" when it does not live
// in one. The caller already named the thread, and making it also name the
// channel would be asking for a fact the database holds.
//
// A room that is not a project gives "" on purpose. #general and DMs have no
// folder and do not appear in the board's project list, so filing a task there
// hides it from every filter at once — it is not unfiled, it is filed somewhere
// nothing looks. A real piece of work went into a DM this way and was invisible
// on the board for two days. Unfiled is worse than filed and far better than
// filed out of sight: it shows up under "no project", where it can be moved.
//
// The thread↔task link does not depend on this. BindThreadToTask keeps it in
// both directions whatever the channel is.
func threadChannel(db *coord.DB, rootID string) string {
	channelID := threadRoom(db, rootID)
	if channelID == "" {
		return ""
	}
	c, err := db.GetChannel(channelID)
	if err != nil || c.Workspace == "" {
		return ""
	}
	return channelID
}

// threadRoom is where a thread's messages go — any room, project or not.
//
// Separate from threadChannel because they answer different questions with the
// same-looking answer: "which project does this work belong to" may be nothing,
// but "which room do I reply in" must always be somewhere, or the note saying a
// task was opened is posted into the void.
func threadRoom(db *coord.DB, rootID string) string {
	channelID, err := db.MessageChannel(rootID)
	if err != nil || channelID == "" {
		return coord.GeneralChannelID
	}
	return channelID
}

// scopedMsg is `msg` for a sandboxed turn. An agent-to-agent DM lives in the
// operator's workspace (EnsureDM), so a turn's message goes where its work
// is instead: the task's room with --task, else the turn's own room, naming
// the recipient — who is woken there, inside the workspace, as for any
// mention.
func scopedMsg(db *coord.DB, from, to, taskID, body string) {
	scopedAgent(db, "msg", to)
	room := ""
	if taskID != "" {
		scopedTask(db, "msg", taskID)
		if t, err := db.GetTask(taskID); err == nil {
			room = t.ChannelID
		}
	}
	room = scopedChannel(db, "msg", room)
	if !strings.Contains(body, "@"+to) {
		body = "@" + to + " " + body
	}
	m, _, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: room, AuthorKind: coord.MemberAgent, AuthorID: from, Body: body, TaskID: taskID,
		Notify: []coord.Member{{Kind: coord.MemberAgent, ID: to}},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "msg: %v\n", err)
		os.Exit(1)
	}
	gateway.NotifyAgents(db, to, "", "about a message in "+room)
	fmt.Println(m.ID)
}
