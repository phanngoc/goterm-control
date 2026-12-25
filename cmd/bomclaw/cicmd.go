package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/gateway"
)

const ciUsage = `Usage:
  bomclaw ci wait <pr> [--repo owner/name] [--merge] [--deploy all|dashboard]
  bomclaw ci list [--all]
  bomclaw ci cancel <id>

ci wait is for a turn that has pushed a pull request: it writes the wait down
and returns at once. End the turn. The gateway watches the checks and opens
this same session again with the outcome:

  red                    the failing checks and the end of their log
  green                  nothing else done; go on
  green, with --merge    merged, at the commit that was checked and no other
  green, with --deploy   merged, then ~/.bomclaw/deploy.sh; the session opens
                         again when the new build is up

After a new push, run it again: it replaces the wait for that pull request.`

// `bomclaw ci` is a turn's side of gateway/ciwait.go. It is not in
// remoteCommands: the watcher acts with the operator's GitHub login, which a
// customer's sandboxed turn must not reach.
func runCI(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, ciUsage)
		os.Exit(2)
	}
	if inSandbox() {
		fmt.Fprintln(os.Stderr, "bomclaw ci: not available inside this workspace's sandbox")
		os.Exit(1)
	}
	// The operand may come before or after the flags.
	sub, rest, operand := args[0], args[1:], ""
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		operand, rest = rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("ci "+sub, flag.ExitOnError)
	agent, dbPath := agentFlag(fs), dbFlag(fs)
	var err error
	switch sub {
	case "wait":
		pr := fs.String("pr", "", "The pull request: a number or its URL")
		repo := fs.String("repo", "", "owner/name (default: origin of the current folder)")
		merge := fs.Bool("merge", false, "Merge when every check is green")
		ship := fs.String("deploy", "", "After the merge, run deploy.sh with this mode: all | dashboard")
		_ = fs.Parse(rest)
		if *pr == "" {
			*pr = firstNonEmpty(operand, fs.Arg(0))
		}
		err = ciWait(*dbPath, requireAgent(*agent), *pr, *repo, *merge, *ship)
	case "list":
		all := fs.Bool("all", false, "Also the latest ones that are over")
		_ = fs.Parse(rest)
		err = ciList(*dbPath, *all)
	case "cancel":
		_ = fs.Parse(rest)
		id := firstNonEmpty(operand, fs.Arg(0))
		if id == "" {
			err = fmt.Errorf("which one? `bomclaw ci list` shows the ids")
			break
		}
		db := openCoord(*dbPath)
		defer db.Close()
		by := *agent
		if by == "" {
			by = "a person"
		}
		if err = db.CancelCIWait(id, by); err == nil {
			fmt.Println(id + " canceled: nothing will be merged, deployed or reopened for it")
		}
	default:
		fmt.Fprintln(os.Stderr, ciUsage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ci %s: %v\n", sub, err)
		os.Exit(1)
	}
}

func ciWait(dbPath, agent, pr, repo string, merge bool, ship string) error {
	w := coord.CIWait{
		AgentID: agent, Merge: merge, Deploy: ship, Project: os.Getenv("BOMCLAW_PROJECT"),
		TaskID: os.Getenv("BOMCLAW_TASK_ID"), MentionID: os.Getenv("BOMCLAW_MENTION_ID"),
	}
	if w.TaskID == "" && w.MentionID == "" {
		return fmt.Errorf("no session to open again: this is not a turn of a room or a task. Use `gh pr checks --watch`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var err error
	if w.Repo, w.PR, err = parsePR(pr, repo, deploy.RemoteRepo(ctx, ".")); err != nil {
		return err
	}
	if ship != "" {
		if live := gateway.DeployRepo(ctx); !strings.EqualFold(live, w.Repo) {
			return fmt.Errorf("--deploy is only for the repository deploy.sh ships (%s), not %s", orDash(live), w.Repo)
		}
	}
	p, err := pushedHead(ctx, w.Repo, w.PR)
	if err != nil {
		return err
	}
	switch {
	case p.Merged || p.State != "open":
		return fmt.Errorf("%s#%d is not open", w.Repo, w.PR)
	case merge && p.Draft:
		return fmt.Errorf("%s#%d is a draft: mark it ready first (`gh pr ready %d`)", w.Repo, w.PR, w.PR)
	case ship != "" && p.Base.Ref != "main":
		return fmt.Errorf("--deploy ships main, and %s#%d goes into %s", w.Repo, w.PR, p.Base.Ref)
	}
	w.SHA, w.Title = p.Head.SHA, p.Title

	db := openCoord(dbPath)
	defer db.Close()
	saved, err := db.AddCIWait(w)
	if err != nil {
		return err
	}
	fmt.Printf("%s: waiting for CI of %s#%d at %.7s; when green: %s.\n", saved.ID, w.Repo, w.PR, w.SHA, gateway.CIThen(w))
	fmt.Println("Finish this turn now — do not poll and do not open a task for it. This same session is opened again with the outcome.")
	return nil
}

// pushedHead reads the pull request and makes sure it is at the commit this
// checkout is at: a wait pinned to the commit before the push would report a
// change nobody made. GitHub may take a few seconds to see a push.
func pushedHead(ctx context.Context, repo string, pr int) (*gateway.PullRequest, error) {
	local, branch := "", ""
	if strings.EqualFold(deploy.RemoteRepo(ctx, "."), repo) {
		local, branch = gitLine(ctx, "rev-parse", "HEAD"), gitLine(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	}
	for try := 0; ; try++ {
		p, err := gateway.GetPullRequest(ctx, repo, pr)
		if err != nil {
			return nil, err
		}
		if local == "" || branch != p.Head.Ref || local == p.Head.SHA {
			return p, nil
		}
		if try == 4 {
			return nil, fmt.Errorf("%s#%d is at %.7s but this checkout is at %.7s: push first", repo, pr, p.Head.SHA, local)
		}
		time.Sleep(2 * time.Second)
	}
}

func gitLine(ctx context.Context, args ...string) string {
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// parsePR reads a pull request named by number (#420, 420) or URL. origin is
// the repository of the current folder, for a number without --repo.
func parsePR(pr, repo, origin string) (string, int, error) {
	pr = strings.TrimSpace(pr)
	if pr == "" {
		return "", 0, fmt.Errorf("which pull request? `bomclaw ci wait <number or URL>`")
	}
	num := strings.TrimPrefix(pr, "#")
	if before, after, ok := strings.Cut(pr, "/pull/"); ok {
		r, err := coord.ParseGitHubRepo(before)
		if err != nil {
			return "", 0, err
		}
		if repo == "" {
			repo = r
		} else if !strings.EqualFold(repo, r) {
			return "", 0, fmt.Errorf("--repo %s and %s disagree", repo, pr)
		}
		num, _, _ = strings.Cut(after, "/")
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return "", 0, fmt.Errorf("%q is not a pull request number or URL", pr)
	}
	if repo == "" {
		repo = origin
	}
	if repo == "" {
		return "", 0, fmt.Errorf("this folder has no GitHub origin; pass --repo owner/name")
	}
	repo, err = coord.ParseGitHubRepo(repo)
	return repo, n, err
}

func ciList(dbPath string, all bool) error {
	db := openCoord(dbPath)
	defer db.Close()
	waits, err := db.LiveCIWaits("")
	if all {
		waits, err = db.RecentCIWaits(20)
	}
	if err != nil {
		return err
	}
	if len(waits) == 0 {
		fmt.Println("nothing is waiting for CI")
		return nil
	}
	for _, w := range waits {
		fmt.Printf("%s  %-9s  %s  %s#%d at %.7s  %s  green → %s", w.ID, w.State, w.AgentID, w.Repo, w.PR, w.SHA,
			w.CreatedAt.Local().Format("02/01 15:04"), gateway.CIThen(w))
		if w.Note != "" {
			fmt.Printf("  — %s", w.Note)
		}
		fmt.Println()
	}
	return nil
}
