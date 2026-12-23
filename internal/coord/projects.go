package coord

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/within"
)

// A channel is a project.
//
// The room, the work and the files are the same thing seen from three sides:
// people talk about a project in its room, the tasks that come out of that
// talk belong to it, and what the agents produce lands in its folder. Modelling
// them apart would mean keeping three names in step and explaining to every
// agent which of the three it is currently in.
//
// #general and DMs stay rooms with no folder. Not every conversation is a
// project, and giving the catch-all room a repository would invite work into
// the one place that exists for things too small to organise.

// DefaultProjectsDir is where project folders live unless config says
// otherwise. Outside any agent's own workspace: a project belongs to the
// people and agents working on it, not to whichever agent happened to start it.
func DefaultProjectsDir() string {
	if d := strings.TrimSpace(os.Getenv("BOMCLAW_PROJECTS_DIR")); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "goterm-projects")
}

// agentsFile is the brief every agent reads before working on a project: what
// it is, what it is for, who does what. A file rather than a database column
// because the agents edit it the way they edit anything else, and because it
// belongs in the repository it describes.
const AgentsFile = "AGENTS.md"

// CreateProject makes a channel with a folder behind it, seeds the brief, and
// returns the channel. Idempotent like CreateChannel: calling it twice gives
// the existing project rather than a second one.
func (db *DB) CreateProject(name, purpose, createdBy, projectsDir string, members []Member) (*Channel, error) {
	return db.CreateProjectIn(DefaultWorkspaceID, name, purpose, createdBy, projectsDir, members)
}

// CreateProjectIn is CreateProject inside a workspace. The default workspace's
// folders stay where they always were; another workspace's live under a folder
// named for it, so two companies' "website" projects are two folders.
func (db *DB) CreateProjectIn(workspaceID, name, purpose, createdBy, projectsDir string, members []Member) (*Channel, error) {
	return db.CreateProjectWith(workspaceID, name, purpose, createdBy, projectsDir, members, ProjectOptions{})
}

// CreateProjectWith is CreateProjectIn with options: a template writes the
// plugins its kind of project uses into the new folder's bomclaw.json
// (projecttemplates.go).
//
// What can be refused is refused before the room exists — an unknown
// template, a folder that is a link in a customer's tree (projectfs.go), a
// bomclaw.json that cannot take the template's plugins — so a refusal leaves
// nothing half-made. A project that already exists is given back as it is;
// asked for with a template, it is refused instead, since what it declares
// by now is its own.
func (db *DB) CreateProjectWith(workspaceID, name, purpose, createdBy, projectsDir string, members []Member, opt ProjectOptions) (*Channel, error) {
	tpl, err := opt.projectTemplate()
	if err != nil {
		return nil, err
	}
	var (
		place    *projectPlace
		manifest *pendingFile
	)
	prepare := func() error {
		if place, err = db.placeProject(workspaceID, name, projectsDir); err != nil {
			return err
		}
		if err := place.check(); err != nil {
			return err
		}
		if tpl != nil {
			if manifest, err = db.templateManifest(place, tpl); err != nil {
				return err
			}
		}
		return nil
	}
	defer func() {
		if place != nil {
			place.Close()
		}
	}()
	if id := db.projectID(workspaceID, name); id == "" {
		if err := prepare(); err != nil {
			return nil, err
		}
	} else if tpl != nil {
		return nil, fmt.Errorf("%s already exists, and a template only sets up a new project; "+
			"turn a plugin on for it with `bomclaw plugins enable <name> --project %s`", id, id)
	}

	c, err := db.CreateChannelIn(workspaceID, name, ChannelPublic, purpose, createdBy, members)
	if err != nil {
		return nil, err
	}
	if c.Workspace != "" {
		return c, nil // already a project; leave its folder alone
	}
	if place == nil {
		if err := prepare(); err != nil {
			return nil, err
		}
	}
	if err := place.fs.MkdirAll(place.rel, 0o755); err != nil {
		return nil, fmt.Errorf("project folder %s: %w", place.show(), place.clean(err))
	}
	if err := seedAgentsFile(place, c, purpose); err != nil {
		return nil, err
	}
	if manifest != nil {
		// Read again now the room exists: the file is the project's, and a
		// change made since the check above is kept, not written over.
		if manifest, err = db.templateManifest(place, tpl); err != nil {
			return nil, err
		}
	}
	if manifest != nil {
		if err := place.replace(manifest); err != nil {
			return nil, fmt.Errorf("template %s: write %s: %w", tpl.ID, ProjectManifest, err)
		}
	}
	if _, err := db.conn.Exec(`UPDATE channels SET workspace = ? WHERE id = ?`, StorePath(place.ws), c.ID); err != nil {
		return nil, fmt.Errorf("record workspace for %s: %w", c.ID, err)
	}
	c.Workspace = place.ws
	return c, nil
}

// projectID is the id of workspaceID's project name when it is one already
// (a room with a folder), else "".
func (db *DB) projectID(workspaceID, name string) string {
	id, err := db.ChannelIDIn(workspaceID, name)
	if err != nil {
		return ""
	}
	if c, err := db.GetChannel(id); err == nil && c.Workspace != "" {
		return id
	}
	return ""
}

// seedAgentsFile writes the starting brief, and never overwrites one that is
// already there — a project folder that outlived its row still holds the only
// copy of what people wrote about it. A link there counts as there, dangling
// or not: writing would follow it.
func seedAgentsFile(p *projectPlace, c *Channel, purpose string) error {
	if purpose == "" {
		purpose = "_(chưa mô tả — sửa file này)_"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", c.Name)
	fmt.Fprintf(&b, "%s\n\n", purpose)
	b.WriteString("## Mục tiêu\n\n_Dự án này cố gắng đạt được gì. Viết cụ thể: một agent đọc xong phải biết thế nào là xong._\n\n")
	b.WriteString("## Thành phần\n\n_Các phần của dự án, và chúng nằm ở đâu trong thư mục này._\n\n")
	b.WriteString("## Vai trò\n\n_Agent nào lo mảng nào. Ghi cả điểm yếu, không chỉ điểm mạnh —\n" +
		"định tuyến theo điểm mạnh mà bỏ qua điểm yếu thì được câu trả lời nhanh và sai._\n\n")
	b.WriteString("## Quy ước\n\n_Những thứ một người mới vào phải biết mà không đọc được từ code:\n" +
		"nhánh git, cách chạy, chỗ không được đụng vào._\n\n")
	b.WriteString("## Preview\n\n_Nút Preview chạy theo `bomclaw.json` (skill `preview`). Ghi ở đây nó chạy gì, ví dụ\n" +
		"\"Vite app trong `web/`\". Thiết lập: `bomclaw preview init " + c.ID + "`; kiểm tra: `bomclaw preview check " + c.ID + "`._\n")
	if _, err := p.writeNew(filepath.Join(p.rel, AgentsFile), []byte(b.String())); err != nil {
		return fmt.Errorf("%s: %w", AgentsFile, err)
	}
	return nil
}

// WriteProjectBrief replaces a project's AGENTS.md.
//
// The file is the source of truth, not a database column, so this writes the
// file — and it is the same file the agents read and edit with their own
// tools. Whoever wrote last wins, which is how a shared document in a
// repository has always worked.
func (db *DB) WriteProjectBrief(channelID, body string) error {
	c, err := db.GetChannel(channelID)
	if err != nil {
		return err
	}
	if c.Workspace == "" {
		return fmt.Errorf("coord: %s is a room, not a project — it has no folder to write into", c.Name)
	}
	if err := os.MkdirAll(c.Workspace, 0o755); err != nil {
		return fmt.Errorf("project folder %s: %w", c.Workspace, err)
	}
	path := filepath.Join(c.Workspace, AgentsFile)
	tmp, err := os.CreateTemp(c.Workspace, ".AGENTS-*.md")
	if err != nil {
		return fmt.Errorf("write brief: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(body); err != nil {
		tmp.Close()
		return fmt.Errorf("write brief: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write brief: %w", err)
	}
	// Replaced whole, never truncated-then-written: an agent reading the file
	// mid-save would otherwise get half a brief and act on it.
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// maxBriefBytes bounds the AGENTS.md handed to a turn. A brief is a page or
// two; one past this is not one.
const maxBriefBytes = 256 << 10

// ProjectBrief reads a project's AGENTS.md, or "" when there is none. Missing
// is normal — a project whose brief nobody has written yet — and not an error
// worth failing a turn over. The repo decides what the file is and the gateway
// reads it on every turn, so only a regular file inside the project counts,
// up to a bound (package within).
func (db *DB) ProjectBrief(channelID string) string {
	c, err := db.GetChannel(channelID)
	if err != nil || c.Workspace == "" {
		return ""
	}
	body, size, err := within.ReadFile(c.Workspace, AgentsFile, maxBriefBytes+1)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err == nil && (size > maxBriefBytes || len(body) > maxBriefBytes) {
		err = fmt.Errorf("larger than %d bytes", maxBriefBytes)
	}
	if err != nil {
		log.Printf("coord: %s of %s not read: %v", AgentsFile, channelID, err)
		return ""
	}
	return string(body)
}
