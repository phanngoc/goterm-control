package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
)

// Where a workspace's files live (docs/workspace-folders.md).
//
// A customer workspace is one folder, and everything its agents touch is
// inside it:
//
//	<root>/<workspace-id>/
//	    projects/<slug>/   a channel that is a project (channels.workspace)
//	    rooms/<room-id>/   a room that belongs to no project: #general, a DM
//	    runs/<context>/    a task tree's shared scratch
//	    artifacts/<ctx>/   artifact bytes
//	    uploads/<day>/     files people dropped into a message
//	    home/              HOME of the CLI a turn runs (its logins never)
//	    tmp/               TMPDIR of a turn
//
// The root is the sandbox's (sandbox.root): the sandbox mounts — on macOS,
// allows — <root>/<workspace-id> and nothing else of the disk that is writable,
// so a path chosen outside this tree is a path the turn cannot reach. Before
// this file every one of those folders was chosen by whoever needed it:
// ~/goterm-shared/runs, ~/goterm-shared/artifacts, the agent's own
// ~/goterm-workspace-N. A task of one customer then landed beside every other
// customer's and the operator's, on the host, and an agent that was not
// sandboxed wrote there freely.
//
// The operator's own workspace (w_default) keeps the folders it always had —
// nothing about it is shared with a customer, and moving years of projects
// would be risk for no isolation. Its Layout is the legacy one, Root "".

// WorkspacesRootEnv carries the root to every bomclaw process a gateway
// starts — the CLI an agent runs, the remote CLI a sandboxed turn reaches —
// so they resolve the same folders the gateway does.
const WorkspacesRootEnv = "BOMCLAW_WORKSPACES_ROOT"

var workspacesRoot atomic.Pointer[string]

// SetWorkspacesRoot sets the root customer workspaces live under ("" = none:
// the sandbox is off and customer workspaces use the legacy folders, which is
// why their turns are refused then).
func SetWorkspacesRoot(dir string) {
	d := strings.TrimSpace(dir)
	if d != "" {
		d = filepath.Clean(d)
	}
	workspacesRoot.Store(&d)
}

// WorkspacesRoot is the root set for this process, else $BOMCLAW_WORKSPACES_ROOT.
func WorkspacesRoot() string {
	if p := workspacesRoot.Load(); p != nil {
		return *p
	}
	if d := strings.TrimSpace(os.Getenv(WorkspacesRootEnv)); d != "" {
		return filepath.Clean(d)
	}
	return ""
}

// workspacesRootKey is the meta row a gateway records its root in, so a
// process it did not start — the operator's own `bomclaw artifact get` in a
// terminal — resolves the same tree. The environment says nothing there.
const workspacesRootKey = "workspaces_root"

// RecordWorkspacesRoot writes this machine's root ("" with the sandbox off)
// where every process that opens the database finds it.
func (db *DB) RecordWorkspacesRoot(dir string) error {
	d := strings.TrimSpace(dir)
	if d != "" {
		d = filepath.Clean(d)
	}
	if err := db.SetMeta(workspacesRootKey, d); err != nil {
		return err
	}
	storedRoot.Store(&d)
	return nil
}

// workspacesRoot is the root this process uses: its own setting or
// environment, else what a gateway recorded in the database.
func (db *DB) workspacesRoot() string {
	if workspacesRoot.Load() != nil {
		return WorkspacesRoot() // set in this process, even to "" (tests)
	}
	if r := WorkspacesRoot(); r != "" {
		return r
	}
	return db.Meta(workspacesRootKey)
}

// DefaultUploadsDir is where the operator's workspace keeps dropped files.
func DefaultUploadsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "goterm-shared", "uploads")
}

// Layout is one workspace's folders.
type Layout struct {
	Workspace string
	// Root is <root>/<workspace>; "" for the legacy layout (the operator's
	// workspace, or any workspace while no root is configured).
	Root      string
	Projects  string
	Rooms     string // "" in the legacy layout: a room there has no folder
	Runs      string
	Artifacts string
	Uploads   string
	Home      string
	Tmp       string
	// Agents holds one folder per hosted agent (AgentDirs): its home,
	// state, transcripts and logs. "" in the legacy layout.
	Agents string
}

// AgentFolders are one hosted agent's folders in its workspace's tree.
type AgentFolders struct {
	Root        string // agents/<id>
	Home        string // $HOME of its CLI: ~/.claude with the CLI's own memory
	State       string // a core's state dir (CODEX_HOME, HERMES_HOME, …)
	Transcripts string // <session>.jsonl of its turns
	Logs        string
}

// AgentDirNames are the folders under agents/<id>, in the order made.
var AgentDirNames = []string{"home", "state", "transcripts", "logs"}

var agentIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)

// AgentDirs is where hosted agent id keeps everything of its own in this
// layout: memory and data follow the workspace (owner, 2026-12-10).
func (l Layout) AgentDirs(id string) (AgentFolders, error) {
	if !l.Isolated() || l.Agents == "" {
		return AgentFolders{}, fmt.Errorf("coord: workspace %s has no tree for agents", l.Workspace)
	}
	if !agentIDRE.MatchString(id) {
		return AgentFolders{}, fmt.Errorf("coord: agent id %q cannot name a folder", id)
	}
	root := filepath.Join(l.Agents, id)
	return AgentFolders{Root: root, Home: filepath.Join(root, "home"), State: filepath.Join(root, "state"),
		Transcripts: filepath.Join(root, "transcripts"), Logs: filepath.Join(root, "logs")}, nil
}

// Ensure makes an agent's folders, private.
func (f AgentFolders) Ensure() error {
	for _, d := range []string{f.Root, f.Home, f.State, f.Transcripts, f.Logs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("agent folder %s: %w", d, err)
		}
	}
	return nil
}

// Isolated reports a workspace that has its own tree.
func (l Layout) Isolated() bool { return l.Root != "" }

// Contains reports whether p is inside the workspace's tree, after symlinks.
// The legacy layout contains nothing: there is no tree to be inside.
func (l Layout) Contains(p string) bool {
	if !l.Isolated() || p == "" {
		return false
	}
	root := resolveExisting(filepath.Clean(l.Root))
	full := resolveExisting(filepath.Clean(p))
	return full == root || strings.HasPrefix(full, root+string(filepath.Separator))
}

// Ensure creates the tree, private to its owner.
func (l Layout) Ensure() error {
	if !l.Isolated() {
		return nil
	}
	for _, d := range []string{l.Root, l.Projects, l.Rooms, l.Runs, l.Artifacts, l.Uploads, l.Home, l.Tmp, l.Agents} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("workspace folder %s: %w", d, err)
		}
	}
	return nil
}

var workspaceIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ErrBadWorkspaceID is a workspace id that cannot name a folder.
var ErrBadWorkspaceID = errors.New("coord: workspace id cannot name a folder")

// WorkspaceLayout is the folders of workspace ws.
func (db *DB) WorkspaceLayout(ws string) (Layout, error) {
	root := db.workspacesRoot()
	if ws == "" || ws == DefaultWorkspaceID || root == "" {
		return Layout{
			Workspace: ws, Projects: DefaultProjectsDir(), Runs: db.RunsDir(),
			Artifacts: db.ArtifactsDir(), Uploads: DefaultUploadsDir(),
		}, nil
	}
	if !workspaceIDRE.MatchString(ws) {
		return Layout{}, fmt.Errorf("%w: %q", ErrBadWorkspaceID, ws)
	}
	base := filepath.Join(root, ws)
	return Layout{
		Workspace: ws, Root: base,
		Projects:  filepath.Join(base, "projects"),
		Rooms:     filepath.Join(base, "rooms"),
		Runs:      filepath.Join(base, "runs"),
		Artifacts: filepath.Join(base, "artifacts"),
		Uploads:   filepath.Join(base, "uploads"),
		Home:      filepath.Join(base, "home"),
		Tmp:       filepath.Join(base, "tmp"),
		Agents:    filepath.Join(base, "agents"),
	}, nil
}

// roomIDRE is what a room id must look like to name a folder.
var roomIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// RoomDir is where a turn in room c works: the project's folder when the room
// is a project, the room's own folder under rooms/ when it is a room of an
// isolated workspace, and "" otherwise (a room of the operator's workspace
// with no project: the agent works where it always has).
func (db *DB) RoomDir(c *Channel) (string, error) {
	if c == nil {
		return "", nil
	}
	if c.Workspace != "" {
		return c.Workspace, nil
	}
	l, err := db.WorkspaceLayout(c.WorkspaceID)
	if err != nil {
		return "", err
	}
	if !l.Isolated() {
		return "", nil
	}
	if !roomIDRE.MatchString(c.ID) || strings.Contains(c.ID, "..") {
		return "", fmt.Errorf("coord: room id %q cannot name a folder", c.ID)
	}
	return filepath.Join(l.Rooms, c.ID), nil
}

// EnsureRoomDir is RoomDir with a room's own folder created. A project's
// folder is not conjured here: one that has gone is a problem to see.
func (db *DB) EnsureRoomDir(c *Channel) (string, error) {
	dir, err := db.RoomDir(c)
	if err != nil || dir == "" || c.Workspace != "" {
		return dir, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("room folder %s: %w", dir, err)
	}
	return dir, nil
}

// TaskWorkspaceID is the workspace a task belongs to: its room's, or — for a
// task filed under no room — the room of any task in its tree, or the
// operator's.
func (db *DB) TaskWorkspaceID(t *Task) (string, error) {
	if t == nil {
		return DefaultWorkspaceID, nil
	}
	if t.ChannelID != "" {
		return db.ChannelWorkspace(t.ChannelID)
	}
	return db.contextWorkspaceID(t.ContextID)
}

func (db *DB) contextWorkspaceID(contextID string) (string, error) {
	if contextID == "" {
		return DefaultWorkspaceID, nil
	}
	var ws string
	err := db.conn.QueryRow(`SELECT c.workspace_id FROM tasks t JOIN channels c ON c.id = t.channel_id
		WHERE t.context_id = ? AND t.channel_id != '' ORDER BY t.depth, t.created_at LIMIT 1`, contextID).Scan(&ws)
	if err == sql.ErrNoRows {
		return DefaultWorkspaceID, nil
	}
	return ws, err
}
