package gateway

import (
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// The machine library's installer (plugins/library.go): a plugin a project
// declares in its bomclaw.json by source is fetched into
// ~/.bomclaw/plugins/<name>@<ref> in the background — when the gateway starts,
// for every project, and when a turn meets one the library lacks. The turn
// itself never waits on a clone: it lists the plugin pending and goes on, and
// a later turn has it.
//
// Fetches nobody asked for in person are anonymous (LibraryOptions.Anonymous):
// a repository's file is not the owner, and must not get the owner's
// credentials used on its behalf. A private source is installed by a person:
// `bomclaw plugins install --project <room>`.

// libraryRetryAfter is how long a fetch that failed is not tried again for:
// every turn in the project asks, and a broken source must not be cloned on
// each of them.
const libraryRetryAfter = 15 * time.Minute

// libraryFetches is how many fetches one gateway runs at once.
const libraryFetches = 2

// LibraryInstaller fetches declared plugins into the library, once each.
type LibraryInstaller struct {
	install func(root string, pp plugins.ProjectPlugin) plugins.LibraryResult
	// owners says a folder is in a project of the owner's workspace. Only those fill the library unattended: it is the whole
	// machine's, read by the owner's turns, and a guest workspace's
	// declaration must not choose what they read, nor have this process
	// fetch for it outside the workspace's sandbox and its internet policy
	// (review #396 I2). nil lets every folder in.
	owners func(dir string) bool
	now    func() time.Time
	slots  chan struct{}

	mu     sync.Mutex
	busy   map[string]bool      // library folder → being fetched by this process
	failed map[string]time.Time // library folder → when its fetch last failed
	// refused is by project and folder: a folder owners turned down for one
	// project is still fetched for another (review #396 M5).
	refused map[string]time.Time
	wg      sync.WaitGroup
}

// NewLibraryInstaller is an installer that fetches anonymously.
func NewLibraryInstaller() *LibraryInstaller {
	return &LibraryInstaller{
		install: func(root string, pp plugins.ProjectPlugin) plugins.LibraryResult {
			return plugins.InstallToLibrary(root, pp, plugins.LibraryOptions{Anonymous: true})
		},
		now:     time.Now,
		slots:   make(chan struct{}, libraryFetches),
		busy:    map[string]bool{},
		failed:  map[string]time.Time{},
		refused: map[string]time.Time{},
	}
}

// Request fetches r's plugin in the background, unless this process is
// already fetching it or failed to within libraryRetryAfter, or r's project
// is not the owner's. Never blocks: it is the library listener, called from
// inside a turn's plugins.Load.
func (li *LibraryInstaller) Request(r plugins.LibraryRequest) {
	if r.Library == "" || r.Plugin.Source == "" {
		return
	}
	key := r.Library + "\x00" + plugins.LibraryFolder(r.Plugin.Name, r.Plugin.Ref)
	li.mu.Lock()
	ok := li.wanted(r, key)
	li.mu.Unlock()
	if !ok {
		return
	}
	li.wg.Add(1)
	go func() {
		defer li.wg.Done()
		// Whose project it is is a database read: off the turn's path, and
		// before the folder is marked busy, so that a refused request holds
		// up no one else's fetch of it.
		if li.owners != nil && !li.owners(r.Project) {
			li.refuse(r, key)
			return
		}
		if li.claim(r, key) {
			li.run(key, r)
		}
	}()
}

// wanted says r's folder is to be fetched now. li.mu is held.
func (li *LibraryInstaller) wanted(r plugins.LibraryRequest, key string) bool {
	if li.busy[key] {
		return false
	}
	if at, ok := li.failed[key]; ok && li.now().Sub(at) < libraryRetryAfter {
		return false
	}
	at, ok := li.refused[r.Project+"\x00"+key]
	return !ok || li.now().Sub(at) >= libraryRetryAfter
}

// claim marks r's folder busy, unless it is not to be fetched now.
func (li *LibraryInstaller) claim(r plugins.LibraryRequest, key string) bool {
	li.mu.Lock()
	defer li.mu.Unlock()
	if !li.wanted(r, key) {
		return false
	}
	li.busy[key] = true
	return true
}

// refuse remembers that r's project may not fill the library — asked again
// after libraryRetryAfter, like a failure — and says so once.
func (li *LibraryInstaller) refuse(r plugins.LibraryRequest, key string) {
	li.mu.Lock()
	pk := r.Project + "\x00" + key
	_, told := li.refused[pk]
	li.refused[pk] = li.now()
	li.mu.Unlock()
	if !told {
		log.Printf("plugins: not fetching %s for %s: only the owner's projects fill the library unattended — `bomclaw plugins install --project` in a terminal",
			plugins.LibraryFolder(r.Plugin.Name, r.Plugin.Ref), r.Project)
	}
}

func (li *LibraryInstaller) run(key string, r plugins.LibraryRequest) {
	li.slots <- struct{}{}
	res := li.install(r.Library, r.Plugin)
	<-li.slots

	li.mu.Lock()
	delete(li.busy, key)
	if res.Outcome == plugins.LibraryFailed || res.Outcome == plugins.LibraryConflict {
		li.failed[key] = li.now()
	} else {
		delete(li.failed, key)
	}
	li.mu.Unlock()
	logLibraryResult(r.Project, res)
}

// Wait blocks until every fetch started so far is over: for tests.
func (li *LibraryInstaller) Wait() { li.wg.Wait() }

// Sweep asks for every plugin a project room of the owner's workspace
// declares by source and the library lacks, after clearing what a process
// that died mid-install left there. Run once at gateway start, in the
// background: a project declared while the gateway was down is fetched
// before its first turn.
func (li *LibraryInstaller) Sweep(db *coord.DB, library string) {
	if db == nil || library == "" {
		return
	}
	for _, n := range plugins.CleanLibrary(library) {
		log.Printf("plugins: removed %s from the library, left by an install that did not finish", n)
	}
	rooms, err := db.ProjectRooms()
	if err != nil {
		log.Printf("plugins: library sweep: %v", err)
		return
	}
	for _, c := range rooms {
		if c.WorkspaceID != coord.DefaultWorkspaceID {
			continue // see owners
		}
		// What a turn in the room reads: its bomclaw.json or the nearest
		// above, each name once.
		list, err := plugins.DeclaredPlugins(c.Workspace)
		if err != nil {
			log.Printf("plugins: library sweep: %s: %v", c.ID, err)
			continue
		}
		for _, pp := range list {
			if pp.Source == "" || libraryHasFolder(library, pp) {
				continue
			}
			li.Request(plugins.LibraryRequest{Library: library, Project: c.Workspace, Plugin: pp})
		}
	}
}

// ownersProjects is LibraryInstaller.owners read from db: dir is inside a
// project room of the default workspace.
func ownersProjects(db *coord.DB) func(string) bool {
	return func(dir string) bool {
		c, err := db.ProjectForDir(dir)
		return err == nil && c != nil && c.WorkspaceID == coord.DefaultWorkspaceID
	}
}

// libraryHasFolder: the library has pp's folder, whatever its source —
// a conflict is reported by the turn that meets it, not fetched again.
func libraryHasFolder(library string, pp plugins.ProjectPlugin) bool {
	_, err := os.Stat(filepath.Join(library, plugins.LibraryFolder(pp.Name, pp.Ref), plugins.File))
	return err == nil
}

func logLibraryResult(project string, res plugins.LibraryResult) {
	name := plugins.LibraryFolder(res.Plugin.Name, res.Plugin.Ref)
	switch res.Outcome {
	case plugins.LibraryInstalled:
		trust := ""
		if res.NeedsTrust {
			trust = " — its code waits for the project's trust"
		}
		log.Printf("plugins: installed %s from %s into the library (commit %.12s) for %s%s",
			name, res.Plugin.Source, res.Commit, project, trust)
	case plugins.LibraryFailed, plugins.LibraryConflict:
		log.Printf("plugins: could not install %s from %s into the library for %s: %s (not retried for %s)",
			name, res.Plugin.Source, project, res.Error, libraryRetryAfter)
	}
}

// StartPluginLibrary makes this gateway the library's installer: turns that
// meet a declared plugin the library lacks have it fetched, and every
// project's declarations are swept once, now, in the background. Only with
// plugins.project_scoped on — with it off the library is never read, and
// fetching for it would be work nobody sees.
func StartPluginLibrary(db *coord.DB, library string) *LibraryInstaller {
	if library == "" {
		return nil
	}
	li := NewLibraryInstaller()
	if db != nil {
		li.owners = ownersProjects(db)
	} else {
		li.owners = func(string) bool { return false }
	}
	plugins.SetLibraryListener(li.Request)
	go li.Sweep(db, library)
	return li
}
