package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
)

// The remote CLI: `bomclaw ch / task / artifact` from inside a customer's
// sandboxed turn.
//
// Those commands open the shared database, and the sandbox denies it — it
// holds every workspace. So inside a sandbox the CLI does not open it: it
// sends the command line to the gateway at $BOMCLAW_OPS_URL with the turn's
// token, and the gateway runs this same binary on the host for it, as that
// turn (opsRoute). The agent types what it always typed and reads the same
// output; the skills that teach these commands need no second version.
//
// What keeps a turn inside its workspace is decided on the host, never by the
// caller:
//   - identity and workspace come from the token (scopeOf), handed to the
//     child as $BOMCLAW_SCOPE; --agent and --db are refused;
//   - only the commands in remoteCommands run, and none of the flags in
//     remoteForbidden (a host file, another identity, a wider view);
//   - inside the child, every room, thread, task and artifact a command names
//     is checked against the workspace (scopedChannel, scopedThread,
//     scopedTask), and lists are filtered to it.
//
// Files stay on the sandbox's side: `artifact put --file` is read by the
// client and sent as stdin, `artifact get --out` is written by the client.

const (
	opsURLEnv  = "BOMCLAW_OPS_URL"
	turnTokEnv = "BOMCLAW_TURN_TOKEN"
	scopeEnv   = "BOMCLAW_SCOPE"
	sandboxEnv = "BOMCLAW_SANDBOX"
	// opsMaxContent is the largest artifact sent or fetched remotely. The
	// request carries it base64-encoded in JSON (4/3 of the size), hence
	// the larger body limit.
	opsMaxContent = 64 << 20
	opsMaxBody    = opsMaxContent*4/3 + 1<<20
	opsMaxOut     = opsMaxContent
	opsDeadline   = 2 * time.Minute
)

// remoteCommands are the commands a sandboxed turn may run, by command and
// subcommand.
var remoteCommands = map[string]map[string]bool{
	"ch":       {"list": true, "read": true, "post": true, "mentions": true},
	"task":     {"new": true, "list": true, "show": true, "progress": true, "done": true, "fail": true},
	"artifact": {"put": true, "get": true, "list": true},
}

// remoteForbidden are flags a remote call may not carry: a database or file
// on the gateway's host, another agent's identity, a view wider than the
// workspace, or a task tree named without a task to check it by.
var remoteForbidden = map[string]bool{"db": true, "agent": true, "file": true, "out": true, "all": true, "context": true}

type opsRequest struct {
	Args  []string `json:"args"`
	Stdin []byte   `json:"stdin,omitempty"`
	// MentionID is the turn's $BOMCLAW_MENTION_ID: `artifact put` without a
	// task files against the mention's task. Checked like any other id.
	MentionID string `json:"mention_id,omitempty"`
}

type opsResponse struct {
	Stdout []byte `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
	Code   int    `json:"code"`
}

func remoteName(cmd string) string {
	if cmd == "channel" {
		return "ch"
	}
	return cmd
}

// remoteList is what a sandboxed turn can run, for an error message.
func remoteList() string {
	var out []string
	for _, cmd := range []string{"ch", "task", "artifact"} {
		var subs []string
		for s := range remoteCommands[cmd] {
			subs = append(subs, s)
		}
		sort.Strings(subs)
		out = append(out, "bomclaw "+cmd+" "+strings.Join(subs, "|"))
	}
	return strings.Join(out, "; ")
}

// inSandbox is a turn the gateway started inside a customer's sandbox.
func inSandbox() bool { return os.Getenv(sandboxEnv) == "1" }

// forbiddenFlag returns the first flag in args a remote call may not carry.
// Go's flag package reads -x, --x, -x=v and --x=v alike, and stops at "--".
func forbiddenFlag(args []string) string {
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if remoteForbidden[name] {
			return name
		}
	}
	return ""
}

// takeFlag removes one string flag from args and returns its value.
func takeFlag(args []string, name string) (value string, rest []string) {
	rest = []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return value, append(rest, args[i:]...)
		}
		bare := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		switch {
		case strings.HasPrefix(a, "-") && bare == name && i+1 < len(args):
			value = args[i+1]
			i++
		case strings.HasPrefix(a, "-") && strings.HasPrefix(bare, name+"="):
			value = strings.TrimPrefix(bare, name+"=")
		default:
			rest = append(rest, a)
		}
	}
	return value, rest
}

// hasFlag reports whether args sets a flag, and its value.
func hasFlag(args []string, name string) (string, bool) {
	v, rest := takeFlag(args, name)
	return v, len(rest) != len(args)
}

// runRemote handles args through the gateway when this is a sandboxed turn
// and the command is one of the coordination commands. It returns false for
// anything it does not handle, and never returns when it does.
func runRemote(args []string) bool {
	if len(args) == 0 {
		return false
	}
	cmd := remoteName(args[0])
	subs, known := remoteCommands[cmd]
	if !known {
		return false
	}
	base, tok := strings.TrimRight(os.Getenv(opsURLEnv), "/"), os.Getenv(turnTokEnv)
	if base == "" || tok == "" {
		if inSandbox() {
			fmt.Fprintln(os.Stderr, "bomclaw: this sandbox has no way to reach the gateway ($"+opsURLEnv+" is not set); "+
				"say so to the person — this is a setup problem, not something to work around")
			os.Exit(1)
		}
		return false
	}
	if len(args) < 2 || !subs[args[1]] {
		sub := ""
		if len(args) > 1 {
			sub = " " + args[1]
		}
		fmt.Fprintf(os.Stderr, "bomclaw %s%s is not available inside this workspace's sandbox.\nAvailable here: %s\n",
			cmd, sub, remoteList())
		os.Exit(1)
	}
	sub, rest := args[1], append([]string(nil), args[2:]...)
	req := opsRequest{MentionID: os.Getenv("BOMCLAW_MENTION_ID")}

	var out string
	switch cmd + " " + sub {
	case "artifact put":
		file, r := takeFlag(rest, "file")
		rest = r
		kind, _ := hasFlag(rest, "kind")
		switch {
		case file != "":
			b, err := os.ReadFile(file)
			if err != nil {
				fmt.Fprintf(os.Stderr, "artifact put: %v\n", err)
				os.Exit(1)
			}
			req.Stdin = b
			if _, named := hasFlag(rest, "name"); !named {
				rest = append(rest, "--name", filepath.Base(file))
			}
		case kind != coord.ArtifactLink:
			b, err := readContent("")
			if err != nil {
				fmt.Fprintf(os.Stderr, "artifact put: %v\n", err)
				os.Exit(1)
			}
			req.Stdin = b
		}
	case "artifact get":
		out, rest = takeFlag(rest, "out")
	}
	if len(req.Stdin) > opsMaxContent {
		fmt.Fprintf(os.Stderr, "bomclaw %s %s: %s is more than a sandboxed turn can send (%s)\n",
			cmd, sub, coord.HumanBytes(int64(len(req.Stdin))), coord.HumanBytes(opsMaxContent))
		os.Exit(1)
	}
	req.Args = append([]string{cmd, sub}, rest...)

	resp, err := callOps(base, tok, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bomclaw: the gateway did not answer: %v\n", err)
		os.Exit(1)
	}
	os.Stderr.WriteString(resp.Stderr)
	if out != "" && resp.Code == 0 {
		if err := os.WriteFile(out, resp.Stdout, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "artifact get: %v\n", err)
			os.Exit(1)
		}
		id, _ := firstPositional(rest)
		fmt.Printf("%s → %s (%d bytes)\n", id, out, len(resp.Stdout))
	} else {
		os.Stdout.Write(resp.Stdout)
	}
	os.Exit(resp.Code)
	return true
}

func firstPositional(args []string) (string, bool) {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a, true
		}
	}
	return "", false
}

func callOps(base, tok string, req opsRequest) (*opsResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequest(http.MethodPost, base+"/run", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Authorization", "Bearer "+tok)
	hr.Header.Set("Content-Type", "application/json")
	// The gateway is reached at the proxy's own address, never through it.
	c := &http.Client{Timeout: opsDeadline + 10*time.Second, Transport: &http.Transport{Proxy: nil}}
	res, err := c.Do(hr)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(b)))
	}
	var out opsResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 2*opsMaxOut)).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- the gateway's side --------------------------------------------------------

// opsExecutable is the binary the gateway runs a command with: itself.
var opsExecutable = os.Executable

// opsPassEnv are the gateway's variables a remote command's child keeps.
var opsPassEnv = []string{
	"BOMCLAW_ARTIFACTS_DIR", "BOMCLAW_RUNS_DIR", "BOMCLAW_BOP_DB", "BOMCLAW_PROJECTS_DIR",
	"BOMCLAW_GATEWAY_ADDR", "BOMCLAW_DASHBOARD_URL",
	"USERPROFILE", "SYSTEMROOT", "SystemRoot", "TEMP", "TMP", "APPDATA", "LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH",
	"LANG", "LC_ALL", "TZ",
}

// opsRoute serves /ops/run for sandboxed turns.
func opsRoute(dbPath string) egress.Route {
	return func(pol *egress.Policy, w http.ResponseWriter, r *http.Request, rest string) {
		if strings.Trim(rest, "/") != "run" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req opsRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, opsMaxBody)).Decode(&req); err != nil {
			http.Error(w, "unreadable request: "+err.Error(), http.StatusBadRequest)
			return
		}
		resp := runOps(r.Context(), dbPath, scopeOf(pol), req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}
}

// runOps runs one remote command as the turn sc. Everything the caller sent
// is checked again inside the child; what is checked here is what must hold
// before anything runs at all.
func runOps(ctx context.Context, dbPath string, sc coord.Scope, req opsRequest) opsResponse {
	fail := func(format string, a ...any) opsResponse {
		return opsResponse{Stderr: fmt.Sprintf(format, a...) + "\n", Code: 1}
	}
	if sc.Workspace == "" || sc.Agent == "" {
		return fail("bomclaw: this turn has no workspace or agent; nothing can run for it")
	}
	if len(req.Args) < 2 {
		return fail("bomclaw: no command")
	}
	cmd, sub := remoteName(req.Args[0]), req.Args[1]
	if !remoteCommands[cmd][sub] {
		return fail("bomclaw %s %s is not available inside this workspace's sandbox.\nAvailable here: %s", cmd, sub, remoteList())
	}
	if f := forbiddenFlag(req.Args[2:]); f != "" {
		return fail("bomclaw %s %s: --%s is not available inside a sandboxed turn", cmd, sub, f)
	}
	exe, err := opsExecutable()
	if err != nil {
		return fail("bomclaw: %v", err)
	}
	scope, _ := json.Marshal(sc)

	ctx, cancel := context.WithTimeout(ctx, opsDeadline)
	defer cancel()
	c := exec.CommandContext(ctx, exe, append([]string{cmd, sub}, req.Args[2:]...)...)
	// A clean environment: the gateway's own holds tokens the child has no
	// use for, and the child prints what it is told to.
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir(),
		"BOMCLAW_COORD_DB=" + dbPath, "BOMCLAW_AGENT_ID=" + sc.Agent, scopeEnv + "=" + string(scope),
		"BOMCLAW_TASK_CHANNEL=" + sc.Channel,
	}
	// What the gateway configured and exported for every subprocess (where
	// artifact bytes and run logs live, how to reach it), and what the OS
	// needs to run a program at all — not its tokens.
	for _, k := range opsPassEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if req.MentionID != "" {
		env = append(env, "BOMCLAW_MENTION_ID="+req.MentionID)
	}
	c.Env = env
	c.Stdin = bytes.NewReader(req.Stdin)
	var stdout, stderr limitedBuffer
	stdout.max, stderr.max = opsMaxOut, 1<<20
	c.Stdout, c.Stderr = &stdout, &stderr

	resp := opsResponse{}
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() > 0 {
			resp.Code = ee.ExitCode()
		} else {
			resp.Code = 1
			fmt.Fprintf(&stderr, "bomclaw: %v\n", err)
		}
	}
	if stdout.over || stderr.over {
		stderr.max = 0
		resp.Code = 1
		resp.Stderr = stderr.String() + "bomclaw: output too large to return\n"
		return resp
	}
	resp.Stdout, resp.Stderr = stdout.Bytes(), stderr.String()
	return resp
}

// limitedBuffer keeps at most max bytes and remembers that it was cut.
type limitedBuffer struct {
	bytes.Buffer
	max  int
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); len(p) > room {
		b.over = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// --- inside the child: the turn's scope ---------------------------------------

var (
	scopeOnce sync.Once
	scopeVal  *coord.Scope
)

// turnScope is the sandboxed turn a command runs for when the gateway runs
// it through /ops/, or nil for every other caller (the operator, its agents,
// a person at a shell).
func turnScope() *coord.Scope {
	scopeOnce.Do(func() {
		v := os.Getenv(scopeEnv)
		if v == "" {
			return
		}
		var s coord.Scope
		if err := json.Unmarshal([]byte(v), &s); err != nil || s.Workspace == "" || s.Agent == "" {
			fmt.Fprintf(os.Stderr, "bomclaw: unreadable $%s\n", scopeEnv)
			os.Exit(1)
		}
		scopeVal = &s
	})
	return scopeVal
}

func outOfScope(cmd, what string) {
	fmt.Fprintf(os.Stderr, "%s: %s is not reachable from this turn\n", cmd, what)
	os.Exit(1)
}

// channelInScope is the rule a person reading a room is held to
// (coord.CanReadChannel), for the turn's agent: the room is in the turn's
// workspace, and it is public there or the agent is in it. A DM between two
// people of the workspace is not the agent's to read.
func channelInScope(db *coord.DB, sc *coord.Scope, id string) bool {
	if id == "" {
		return false
	}
	c, err := db.GetChannel(id)
	if err != nil || c.WorkspaceID != sc.Workspace {
		return false
	}
	if c.Kind == coord.ChannelPublic {
		return true
	}
	in, err := db.IsChannelMember(c.ID, coord.MemberAgent, sc.Agent)
	return err == nil && in
}

// scopedChannel resolves a room the way ScopeChannel does — id, name, or the
// turn's own room when ref is empty — and exits when it is not the
// workspace's. Outside a turn scope it returns ref as given.
func scopedChannel(db *coord.DB, cmd, ref string) string {
	sc := turnScope()
	if sc == nil {
		return ref
	}
	c, err := db.ScopeChannel(*sc, ref)
	if err != nil {
		if ref == "" {
			fmt.Fprintf(os.Stderr, "%s: which room? name one (ch_<name>)\n", cmd)
			os.Exit(1)
		}
		outOfScope(cmd, "room "+ref)
	}
	if !channelInScope(db, sc, c.ID) {
		outOfScope(cmd, "room "+ref)
	}
	return c.ID
}

// scopedThread checks the room a message lives in and returns it. Outside a
// turn scope it returns "".
func scopedThread(db *coord.DB, cmd, messageID string) string {
	sc := turnScope()
	if sc == nil {
		return ""
	}
	ch, err := db.MessageChannel(messageID)
	if err != nil || !channelInScope(db, sc, ch) {
		outOfScope(cmd, "message "+messageID)
	}
	return ch
}

// scopedTask checks that a task belongs to a room of the workspace. Work
// that belongs to no room belongs to no workspace, and is out of reach.
func scopedTask(db *coord.DB, cmd, id string) {
	sc := turnScope()
	if sc == nil {
		return
	}
	t, err := db.GetTask(id)
	if err != nil || !channelInScope(db, sc, t.ChannelID) {
		outOfScope(cmd, "task "+id)
	}
}

// workspaceTasks is `task list` for a turn: the same filter, over the rooms
// of its workspace only, newest first.
func workspaceTasks(db *coord.DB, sc *coord.Scope, f coord.TaskFilter) ([]coord.Task, error) {
	chs, err := db.ListWorkspaceChannels(sc.Workspace, "")
	if err != nil {
		return nil, err
	}
	var out []coord.Task
	for _, c := range chs {
		f.ChannelID = c.ID
		ts, err := db.ListTasks(f)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// agentInScope reports whether an agent is a member of the workspace.
func agentInScope(db *coord.DB, sc *coord.Scope, agent string) bool {
	ws, err := db.WorkspacesFor(coord.MemberAgent, agent)
	if err != nil {
		return false
	}
	for _, w := range ws {
		if w.ID == sc.Workspace {
			return true
		}
	}
	return false
}
