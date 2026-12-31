package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/ngocp/goterm-control/internal/within"
)

// Project-scoped plugins (plans/plugin-theo-du-an.md §3): a project says in
// its bomclaw.json which plugins it uses, and a turn loads those, the core,
// what the project's repo brings and what the agent marked global — nothing
// else. The rest of the agent's toolkit is still listed, as Available, so a
// person (and the agent) can see it is there and turn it on.
//
// All of it sits behind plugins.project_scoped in the gateway's config, off
// by default: with the flag off a turn loads exactly what it did before
// (TestFlagOffMatchesBefore holds that to a golden file).

// ProjectFile is the project file plugins are declared in, beside "preview",
// "deploy" and "connectors" (connectors.Manifest is the same file).
const ProjectFile = "bomclaw.json"

// MaxProjectFileBytes bounds what is read of a bomclaw.json. One that
// declares a project's plugins, preview, deploy and connectors is a few KB.
const MaxProjectFileBytes = 256 << 10

// ScopedEnv carries the flag into a turn, so the agent's own `bomclaw
// plugins` — run from the project's folder, where the gateway's config is
// not — sees what its turn sees. Set only when the flag is on.
const ScopedEnv = "BOMCLAW_PLUGINS_PROJECT_SCOPED"

// core is what every turn loads, project or not: the plugins that teach how
// to work in this system — rooms, tasks, artifacts, the room's wiki, the
// owner's browser, writing a plugin — which any turn may need, a DM included.
var core = []string{"artifacts", "browser", "channels", "plugins", "projects", "wiki"}

// prodPlugin looks at a running PROD: a turn loads it in a project that
// declares one ("deploy" in bomclaw.json), without a word in "plugins", and
// nowhere else — its tools would have nothing to look at.
const prodPlugin = "environments"

// LoadsWithProd says name is loaded because dir's project declares a PROD.
func LoadsWithProd(name, dir string) bool {
	if name != prodPlugin {
		return false
	}
	d := findProjectFile(dir)
	return d != "" && declaresProd(d)
}

func declaresProd(projectDir string) bool {
	raw, err := ReadProjectFile(projectDir)
	if err != nil {
		return false
	}
	var mf struct {
		Deploy map[string]json.RawMessage `json:"deploy"`
	}
	return json.Unmarshal(raw, &mf) == nil && len(mf.Deploy) > 0
}

// Core lists the core plugins.
func Core() []string { return append([]string(nil), core...) }

// IsCore says name is a core plugin.
func IsCore(name string) bool { return contains(core, name) }

var projectScoped atomic.Bool

// SetProjectScoped sets this process's default for plugins.project_scoped.
// Set once at start from the config; a gateway serves one agent, so its
// turns, its hub and its CLI all answer the same way.
func SetProjectScoped(on bool) { projectScoped.Store(on) }

// ProjectScopedDefault is what SetProjectScoped last set.
func ProjectScopedDefault() bool { return projectScoped.Load() }

// ProjectScoped decides plugins.project_scoped for one load, whatever the
// process default is: for tests, and for `bomclaw plugins --scoped`, which
// shows what a turn would load with the flag on.
func ProjectScoped(on bool) LoadOption { return func(o *loadOptions) { o.scoped = &on } }

// ProjectPlugin is one entry of bomclaw.json "plugins": a name — the agent's
// copy, else the machine's — or an object naming where to get it.
type ProjectPlugin struct {
	Name   string `json:"name"`
	Source string `json:"source,omitempty"` // "github:owner/repo#path", a git URL
	Ref    string `json:"ref,omitempty"`    // tag, branch or commit
}

// UnmarshalJSON takes "preview" or {"name": "x", "source": "…", "ref": "…"}.
func (p *ProjectPlugin) UnmarshalJSON(b []byte) error {
	var name string
	if err := json.Unmarshal(b, &name); err == nil {
		*p = ProjectPlugin{Name: name}
	} else {
		type plain ProjectPlugin
		var v plain
		if err := json.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("a plugin is a name or {name, source, ref}, not %s", b)
		}
		*p = ProjectPlugin(v)
	}
	if !ValidName(p.Name) {
		return fmt.Errorf("%q is not a plugin name", p.Name)
	}
	return nil
}

// ProjectPlugins is what a project's bomclaw.json declares, in its order.
// No file, or no "plugins" key: none.
func ProjectPlugins(projectDir string) ([]ProjectPlugin, error) {
	raw, err := ReadProjectFile(projectDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ProjectPluginsFromBytes(raw)
}

// ProjectPluginsFromBytes is ProjectPlugins of a bomclaw.json already read.
func ProjectPluginsFromBytes(raw []byte) ([]ProjectPlugin, error) {
	var mf struct {
		Plugins []ProjectPlugin `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		return nil, fmt.Errorf("%s: %w", ProjectFile, err)
	}
	return mf.Plugins, nil
}

// ReadProjectFile reads the bomclaw.json in dir: only a regular file inside
// dir, opened without blocking, at most MaxProjectFileBytes of it. Whatever
// reads a project's bomclaw.json in the gateway reads it through here. The
// loader reads it on every turn with plugins.project_scoped on, outside any
// sandbox, and the repo decides what it is: a link to /dev/zero was read
// forever, growing memory, and a FIFO's open never returned, hanging every
// turn in the room before its CLI started (see package within). No file is
// an fs.ErrNotExist error, as from os.ReadFile.
func ReadProjectFile(dir string) ([]byte, error) {
	data, size, err := within.ReadFile(dir, ProjectFile, MaxProjectFileBytes+1)
	if err != nil {
		return nil, err
	}
	if size > MaxProjectFileBytes || int64(len(data)) > MaxProjectFileBytes {
		return nil, fmt.Errorf("%s is %d bytes (max %d)", ProjectFile, max(size, int64(len(data))), MaxProjectFileBytes)
	}
	return data, nil
}

// SetProjectPlugin turns a plugin on or off for a project by editing its
// bomclaw.json "plugins", and reports whether anything changed. Every other
// key stays as it was, in its place: the file is the project's, committed
// with its code, and a tool that reordered it would put noise in every diff.
// An entry carrying a source is kept as the object it is; turning it off
// removes it whole.
func SetProjectPlugin(projectDir, name string, on bool) (bool, error) {
	if !ValidName(name) {
		return false, fmt.Errorf("%q is not a plugin name", name)
	}
	if st, err := os.Stat(projectDir); err != nil || !st.IsDir() {
		return false, fmt.Errorf("%s is not a project folder", projectDir)
	}
	path := ProjectFileFor(projectDir)
	raw, err := ReadProjectFile(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		raw, err = nil, nil
	}
	if err != nil {
		return false, err
	}
	b, changed, err := editPlugins(raw, func(list []json.RawMessage) ([]json.RawMessage, bool, error) {
		has := false
		out := list[:0:0]
		for _, raw := range list {
			var p ProjectPlugin
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, false, fmt.Errorf("%s: %w", ProjectFile, err)
			}
			if p.Name == name {
				has = true
				if !on {
					continue
				}
			}
			out = append(out, raw)
		}
		if has == on {
			return nil, false, nil
		}
		if on {
			b, _ := json.Marshal(name)
			out = append(out, b)
		}
		return out, true, nil
	})
	if err != nil || !changed {
		return false, err
	}
	return true, writeAtomic(path, b)
}

// AddProjectPlugins is a bomclaw.json's bytes with names added to its
// "plugins" — those not listed yet, after the ones that are. raw nil is no
// file. Like SetProjectPlugin it keeps the rest as written; it does no I/O,
// so a caller that must write the file its own way (inside a workspace's
// tree, say) can. changed is false when every name was there already.
func AddProjectPlugins(raw []byte, names []string) (out []byte, changed bool, err error) {
	for _, n := range names {
		if !ValidName(n) {
			return nil, false, fmt.Errorf("%q is not a plugin name", n)
		}
	}
	return editPlugins(raw, func(list []json.RawMessage) ([]json.RawMessage, bool, error) {
		have := map[string]bool{}
		for _, raw := range list {
			var p ProjectPlugin
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, false, fmt.Errorf("%s: %w", ProjectFile, err)
			}
			have[p.Name] = true
		}
		out := append(list[:0:0], list...)
		for _, n := range names {
			if !have[n] {
				b, _ := json.Marshal(n)
				out = append(out, b)
				have[n] = true
			}
		}
		return out, len(out) > len(list), nil
	})
}

// editPlugins rewrites the "plugins" of a bomclaw.json's bytes (nil: no
// file) with edit. Every other key stays as it was, in its place: the file is
// the project's, committed with its code, and a tool that reordered it would
// put noise in every diff. A list left empty drops the key.
func editPlugins(raw []byte, edit func([]json.RawMessage) ([]json.RawMessage, bool, error)) ([]byte, bool, error) {
	var doc []member
	if raw != nil {
		var err error
		if doc, err = readObject(raw); err != nil {
			return nil, false, fmt.Errorf("%s is not a JSON object, not touching it: %w", ProjectFile, err)
		}
	}
	at := -1
	var list []json.RawMessage
	for i, m := range doc {
		if m.key == "plugins" {
			if at < 0 {
				at = i
			}
			if err := json.Unmarshal(m.val, &list); err != nil {
				return nil, false, fmt.Errorf("%s: \"plugins\" is not a list: %w", ProjectFile, err)
			}
		}
	}
	out, changed, err := edit(list)
	if err != nil || !changed {
		return nil, false, err
	}
	var next []member
	for i, m := range doc {
		if m.key != "plugins" {
			next = append(next, m)
		} else if i == at && len(out) > 0 {
			next = append(next, member{"plugins", rawList(out)})
		}
	}
	if at < 0 && len(out) > 0 {
		next = append(next, member{"plugins", rawList(out)})
	}
	b, err := writeObject(next)
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// rawList is a JSON array of entries as they were written. json.Marshal
// would compact them and escape <, > and & — a git URL's "&" would come back
// as \u0026 the next time any plugin is turned on.
func rawList(entries []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, e := range entries {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(e)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// member is one key of a JSON object, its value as written.
type member struct {
	key string
	val json.RawMessage
}

// readObject reads a JSON object keeping its keys in order.
func readObject(raw []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not an object")
	}
	var out []member
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, member{key, v})
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("something follows the object")
	}
	return out, nil
}

// writeObject is MarshalIndent with two spaces, in the members' order.
func writeObject(doc []member) ([]byte, error) {
	var b bytes.Buffer
	if len(doc) == 0 {
		return []byte("{}\n"), nil
	}
	b.WriteString("{\n")
	for i, m := range doc {
		k, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		b.WriteString("  ")
		b.Write(k)
		b.WriteString(": ")
		if err := json.Indent(&b, m.val, "  ", "  "); err != nil {
			return nil, fmt.Errorf("%s: %w", m.key, err)
		}
		if i < len(doc)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

// writeAtomic replaces a file whole: a gateway may be reading it for a turn.
func writeAtomic(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bomclaw-json-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// projectScope is what a scoped load knows about the turn's project.
type projectScope struct {
	turn string
	// dir holds the turn's bomclaw.json: the turn's folder or the nearest
	// one above it. "" when there is none.
	dir      string
	declared map[string]ProjectPlugin
	order    []string
	// ref names the project in a command: its room id when known, else dir.
	ref string
	// inProject: the turn is in a project — a room's folder, or a folder
	// with a bomclaw.json.
	inProject bool
	// library is the machine library this load reads; "" for none.
	library string
	// notOwners: the machine has a library, but this turn is not in a room
	// of the owner's and does not read it.
	notOwners bool
	// conflict says, by name, why the library's folder of a declared
	// name@ref is not used (fromLibrary).
	conflict map[string]string
	// prod: the project declares a PROD (prodPlugin).
	prod bool
}

// scopeFor reads the turn's project declaration. Problems go to errs and
// leave the project declaring nothing: a broken file must not turn every
// plugin on, nor take the turn down.
func scopeFor(turn string, pt *ProjectTrust, errs *[]string) *projectScope {
	sc := &projectScope{turn: turn, declared: map[string]ProjectPlugin{}, conflict: map[string]string{}}
	if pt != nil {
		sc.inProject, sc.ref = true, pt.Project
	}
	sc.dir = findProjectFile(turn)
	if sc.dir == "" {
		return sc
	}
	sc.inProject = true
	if sc.ref == "" {
		sc.ref = sc.dir
	}
	sc.prod = declaresProd(sc.dir)
	list, err := ProjectPlugins(sc.dir)
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("plugins: %s: %v — declaring none", filepath.Join(sc.dir, ProjectFile), err))
		return sc
	}
	for _, p := range list {
		if _, dup := sc.declared[p.Name]; !dup {
			sc.order = append(sc.order, p.Name)
		}
		sc.declared[p.Name] = p
	}
	return sc
}

// ProjectFileFor is the bomclaw.json that decides what loads in dir: the
// nearest one at or above it, as the loader reads it, or dir's own when there
// is none yet. Writing anywhere else would add a file that shadows it — so
// enabling a plugin for a subfolder enables it for the whole project the
// file belongs to, which is what the loader does with it anyway.
func ProjectFileFor(dir string) string {
	if d := findProjectFile(dir); d != "" {
		return filepath.Join(d, ProjectFile)
	}
	return filepath.Join(dir, ProjectFile)
}

// findProjectFile is the folder of the nearest bomclaw.json at or above
// turn, stopping below the home folder, which is nobody's project.
func findProjectFile(turn string) string {
	if turn == "" {
		return ""
	}
	home, _ := os.UserHomeDir()
	for dir := turn; ; {
		if home != "" && dir == home {
			return ""
		}
		if st, err := os.Stat(filepath.Join(dir, ProjectFile)); err == nil && !st.IsDir() {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}

// InProjectRepo says the plugin came with the repo of the folder it was
// loaded for — its plugins/ or .agents/plugins — rather than from an agent.
func (p *Plugin) InProjectRepo() bool { return p.Scope == ScopeProject && p.inTurnFolder && !p.notHere }

// leftOut says why a plugin does not load in this turn, or "" when it does
// — the rules of plan §3.3, in order.
func (sc *projectScope) leftOut(p *Plugin, st State) string {
	switch {
	case IsCore(p.Name):
		return ""
	case p.Name == prodPlugin && sc.prod:
		return ""
	case p.Scope == ScopeProject && p.inTurnFolder:
		return "" // the project's repo brought it: being there is opting in
	case sc.declared[p.Name].Name != "":
		return ""
	case len(st.Only[p.Name]) > 0:
		// `only:` is a list of projects that use it, and a pin wins over a
		// global mark left from before it (SetOnly clears the mark; a state
		// file edited by hand may still carry both), as it does flag off.
		if !st.pinnedAway(p.Name, sc.turn) {
			return ""
		}
	case st.global(p.Name):
		return ""
	}
	if dirs := st.Only[p.Name]; len(dirs) > 0 {
		names := make([]string, len(dirs))
		for i, d := range dirs {
			names[i] = filepath.Base(d)
		}
		return "chỉ bật ở " + strings.Join(names, ", ")
	}
	if !sc.inProject {
		return "ngoài dự án: lượt ở đây chỉ nạp plugin core và plugin global của agent"
	}
	return "dự án chưa bật: không có trong \"plugins\" của " + ProjectFile
}

// missing is a plugin the project declares and no root holds: pending, so
// the person hears of it. One declared with a source that the library lacks
// is also added to wanted, for the library listener to fetch.
func (sc *projectScope) missing(have map[string]*Plugin, wanted *[]LibraryRequest) []*Plugin {
	var out []*Plugin
	for _, name := range sc.order {
		if have[name] != nil {
			continue
		}
		d := sc.declared[name]
		why := "khai báo trong " + ProjectFile + " nhưng máy này không có plugin tên này"
		if d.Source != "" {
			why = sc.notInstalled(d, wanted)
		}
		out = append(out, &Plugin{Manifest: Manifest{Name: name}, Kind: KindPlugin, Scope: ScopeProject,
			Status: Pending, Reasons: []string{why}, notHere: true})
	}
	return out
}

// declaredSource is an entry's source as people write it: source@ref.
// Without the user and password a URL may carry: a panel shows it to every
// member.
func declaredSource(d ProjectPlugin) string {
	src := ShownURL(d.Source)
	if d.Ref != "" {
		return src + "@" + d.Ref
	}
	return src
}

// shadowed says, of a plugin the project declares with a source, that the
// copy this turn uses is not the one declared: the agent's own — fetched
// from another source or ref, or written by hand — beats the library on a
// name (plan §3.3). It still loads, since an agent that revised a plugin
// keeps its revision, but whoever reads the list hears that this agent runs
// something other than what the project asked for. "" when the copy is the
// declared one, or when the project's repo brought it (being there is the
// project's own choice).
func (sc *projectScope) shadowed(p *Plugin) string {
	d := sc.declared[p.Name]
	if d.Source == "" || p.Library || p.notHere || p.inTurnFolder || p.Status == Broken {
		return ""
	}
	want, err := ParseSource(d.Source, d.Ref)
	if err != nil {
		return "" // the pending line of a bad source is the declaration's problem, not this copy's
	}
	have, err := ReadSource(p.Dir)
	if err == nil && sameSource(have, want) {
		return ""
	}
	// A fetched copy can go: uninstall leaves the library's. One written by
	// hand is the agent's work, and uninstall would delete it.
	what := "bản của agent (không có " + SourceFile + ": tự viết hoặc chép tay)"
	fix := "đổi tên bản của agent để dùng bản khai báo"
	if err == nil && have.URL != "" {
		what = "bản của agent từ " + describe(have)
		fix = "`bomclaw plugins uninstall " + p.Name + "` để dùng bản khai báo"
	}
	return "không phải bản " + ProjectFile + " khai báo (" + declaredSource(d) + "): lượt này dùng " + what +
		" ở " + p.Dir + " — bản của agent thắng thư viện máy khi trùng tên; " + fix
}

// notInstalled says why a plugin declared with a source is not here, and
// asks for it when the library could have it.
func (sc *projectScope) notInstalled(d ProjectPlugin, wanted *[]LibraryRequest) string {
	where := ProjectFile + " (nguồn " + declaredSource(d) + ")"
	if _, err := ParseSource(d.Source, d.Ref); err != nil {
		return "khai báo trong " + where + " nhưng nguồn không dùng được: " + err.Error()
	}
	if c := sc.conflict[d.Name]; c != "" {
		return "khai báo trong " + where + ": " + c
	}
	if sc.notOwners {
		// Nothing about what the library holds: it is not this turn's to see.
		return "khai báo trong " + where + " nhưng thư viện plugin của máy chỉ phục vụ phòng của chủ máy (workspace mặc định), lượt ở đây không đọc nó — đưa plugin vào repo của dự án (" + ProjectDir + "/" + d.Name + ")"
	}
	ref := sc.ref
	if ref == "" {
		ref = "<phòng>"
	} else if !plainArg(ref) {
		ref = shellQuote(ref) // a folder with a space would break the command
	}
	why := "khai báo trong " + where + " nhưng chưa cài vào máy này — `bomclaw plugins install --project " + ref + "`"
	if sc.library != "" {
		// The turn's folder, as the sweep gives the room's: the room is what
		// the installer checks, and a bomclaw.json above it is in none.
		*wanted = append(*wanted, LibraryRequest{Library: sc.library, Project: sc.turn, Plugin: d})
	}
	return why
}

// libraryLine is the one line a scoped prompt spends on what it left out:
// enough for the agent to know a plugin exists and how it is turned on,
// instead of acting as if it did not (plan §3.6).
func (k *Kit) libraryLine() string {
	if !k.Scoped {
		return ""
	}
	var names []string
	for _, p := range k.Plugins {
		if p.Status == Available {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	const show = 12
	list := strings.Join(names, ", ")
	if len(names) > show {
		list = strings.Join(names[:show], ", ") + fmt.Sprintf(" (+%d)", len(names)-show)
	}
	ref := k.Project
	if ref == "" {
		ref = "<phòng>"
	} else if !plainArg(ref) {
		ref = shellQuote(ref) // a folder with a space would break the command
	}
	return "\nCó trong thư viện, không nạp ở đây: " + list +
		". Bật: `bomclaw plugins enable <tên> --project " + ref + "`\n"
}

// plainArg says a shell takes s as one word as it is: a room id, or a folder
// path without spaces or quotes (on Windows, its backslashes too).
func plainArg(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("_-./~@+:,", r):
		case r == filepath.Separator:
		default:
			return false
		}
	}
	return s != ""
}
