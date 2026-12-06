package coord

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A page that describes code is possibly out of date once a commit after the
// one it was written at touches a file it covers. That is worked out from the
// project's own git checkout, on read, and remembered per (folder, HEAD) — a
// wiki of fifty pages costs one `git diff` per page per commit, not per view.

const gitTimeout = 5 * time.Second

func git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// GitHead is the commit a project folder's checkout is at, or "" when it is
// not a git checkout (or has no commit yet).
func GitHead(dir string) string {
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return ""
	}
	sha, err := git(dir, "rev-parse", "--verify", "-q", "HEAD")
	if err != nil {
		return ""
	}
	return sha
}

// WikiStale says why a page may no longer match the code it describes.
type WikiStale struct {
	Since   string   `json:"since"`   // the commit the page was written at
	Head    string   `json:"head"`    // the commit the project is at now
	Changed []string `json:"changed"` // covered files changed in between
	Commits int      `json:"commits"` // commits in between
}

type staleKey struct{ dir, head, since, covers string }

var staleCache = struct {
	sync.Mutex
	m map[staleKey]*WikiStale
}{m: map[staleKey]*WikiStale{}}

// StaleOf works out whether a page that covers files is out of date in the
// checkout at dir, whose HEAD is head. Nil: up to date, or not knowable (no
// commit recorded, or the commit is no longer in the repository — a rewritten
// history is not evidence that the page is wrong).
func StaleOf(dir, head string, c WikiCoverage) *WikiStale {
	if dir == "" || head == "" || c.SourceSHA == "" || len(c.Covers) == 0 || c.SourceSHA == head {
		return nil
	}
	key := staleKey{dir, head, c.SourceSHA, strings.Join(c.Covers, "\n")}
	staleCache.Lock()
	if v, ok := staleCache.m[key]; ok {
		staleCache.Unlock()
		return v
	}
	staleCache.Unlock()

	var res *WikiStale
	if _, err := git(dir, "cat-file", "-e", c.SourceSHA+"^{commit}"); err == nil {
		args := append([]string{"diff", "--name-only", c.SourceSHA, head, "--"}, c.Covers...)
		if out, err := git(dir, args...); err == nil && out != "" {
			res = &WikiStale{Since: c.SourceSHA, Head: head, Changed: strings.Split(out, "\n")}
			if n, err := git(dir, "rev-list", "--count", c.SourceSHA+".."+head); err == nil {
				res.Commits, _ = strconv.Atoi(n)
			}
		}
	}
	staleCache.Lock()
	if len(staleCache.m) > 4096 {
		staleCache.m = map[staleKey]*WikiStale{}
	}
	staleCache.m[key] = res
	staleCache.Unlock()
	return res
}

// WikiStaleness is every out-of-date page of a room's wiki, by path. Empty
// when the room has no git checkout.
func (db *DB) WikiStaleness(channelID string) (map[string]*WikiStale, error) {
	out := map[string]*WikiStale{}
	c, err := db.GetChannel(channelID)
	if err != nil || c.Workspace == "" {
		return out, err
	}
	head := GitHead(c.Workspace)
	if head == "" {
		return out, nil
	}
	covs, err := db.WikiCoverages(channelID)
	if err != nil {
		return out, err
	}
	for p, cov := range covs {
		if s := StaleOf(c.Workspace, head, cov); s != nil {
			out[p] = s
		}
	}
	return out, nil
}

// WikiPageStale is StaleOf for one page of a room.
func (db *DB) WikiPageStale(channelID, rel string) *WikiStale {
	c, err := db.GetChannel(channelID)
	if err != nil || c.Workspace == "" {
		return nil
	}
	cov, err := db.WikiCoverageOf(channelID, rel)
	if err != nil {
		return nil
	}
	return StaleOf(c.Workspace, GitHead(c.Workspace), cov)
}
