// Package skills is an agent's own toolkit: folders of instructions it can
// read when a job calls for them.
//
// The shape is AgentSkills/openclaw's — one directory per skill, a SKILL.md
// with YAML frontmatter naming it and saying when to use it, and the body left
// for the instructions themselves.
//
// Two decisions are worth stating up front, because both are constraints from
// this codebase rather than taste.
//
// It is NOT the CLI's own skill mechanism. internal/claude passes
// --disable-slash-commands on purpose: the CLI otherwise loads whatever is in
// ~/.claude/skills, which is the operator's interactive toolkit, and some of it
// competes for the agent's work — a headless-browser skill advertising "open in
// browser" wins those requests over `bomclaw browser`, so the agent quietly
// drives a logged-out browser and reports the site as unreachable. That flag
// stays. It is also claude's alone, and this machine runs claude, codex and
// opencode; a mechanism that works on one backend is a mechanism two thirds of
// the agents do not have.
//
// So skills reach the model as a short INDEX in the system prompt — name,
// description, path — and the agent opens the SKILL.md itself when a job looks
// relevant. That is openclaw's actual mechanism too: the description is the
// routing signal, the body is read on demand. It costs a few hundred tokens for
// a toolkit of any size, and it works identically on all three backends.
//
// Each agent keeps its OWN copy under its own workspace. Divergence is the
// point, not the price: the plan is for an agent to revise its own skills from
// experience, and a shared library would mean one agent's lesson silently
// rewriting how its peers behave in situations they have never been in.
package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ngocp/goterm-control/internal/within"
)

// Dir is the folder inside a workspace that holds its skills.
const Dir = "skills"

// ProjectDir is where a source repository keeps the skills that belong to IT
// rather than to whoever is working on it — how this codebase is deployed, what
// its migrations trip over, what a review of it must check.
//
// A second location because the two are different kinds of knowledge and they
// travel differently. An agent's skills follow the agent between projects; a
// repo's skills are checked into the repo, reviewed with the code they
// describe, and stop applying the moment the agent works on something else.
//
// Dotted and nested rather than a bare `skills/` at the repo root: a source
// tree usually already has a directory by that name meaning something else.
const ProjectDir = ".agents/skills"

// File is the one file that makes a directory a skill.
const File = "SKILL.md"

// MaxDescriptionRunes bounds what one skill contributes to every prompt. The
// description is a routing signal — "use this when…" — not the instructions,
// and a paragraph here is paid on every single turn.
const MaxDescriptionRunes = 400

// MaxIndexRunes bounds the whole block. Past this the agent is told to list the
// folder itself, which is better than silently dropping the tail: a skill that
// is invisible for reasons nobody can see is worse than one that takes a
// second step to find.
const MaxIndexRunes = 4000

// Skill is one folder's worth of instructions.
type Skill struct {
	// Name is how the agent refers to it. It comes from the frontmatter, and
	// falls back to the directory name — a skill with a malformed header is
	// still better offered than hidden.
	Name string `json:"name"`
	// Description says WHEN to use it. This is the whole routing decision: it
	// is what the model sees, and the body is what it reads afterwards.
	Description string `json:"description"`
	// Path is the SKILL.md the agent opens. Absolute, because the working
	// directory of a turn is not always the workspace — a task filed under a
	// project runs in the project's folder.
	Path string `json:"path"`
	// Dir is the skill's folder, for anything it ships alongside SKILL.md.
	Dir string `json:"dir"`
	// Category is the folder a nested skill sits under, or "" for one at the
	// top. hermes-agent groups its skills that way (skills/<cat>/<name>/), and
	// an agent running on that backend writes into this same folder — so the
	// shape has to be read here or its work would be invisible to the hub, the
	// roster and its own index.
	Category string `json:"category,omitempty"`
}

// frontmatter is the header of a SKILL.md. Only two fields are read: a skill
// index exists to answer "what is this and when do I want it", and everything
// else a skill wants to say belongs in the body, where it costs nothing until
// the agent decides to look.
type frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// Load reads every skill in an agent's workspace, sorted by name.
//
// A missing folder is not an error: most agents will have no skills, and a
// gateway that refused to start over it would be broken by the normal case.
func Load(workspace string) ([]Skill, error) {
	list, _, err := LoadReport(workspace)
	return list, err
}

// Refusal is a skill file, or a skills folder, that was not read because it
// is not what it says: a link that leads out of the folder it has to stay
// in, or something other than a regular file. The gateway reads skills
// outside any sandbox, so following such a link would put whatever it points
// at into the prompt (see package within).
type Refusal struct {
	Path   string `json:"path"`   // as found
	Rel    string `json:"rel"`    // the same, relative to the folder it had to stay in
	Reason string `json:"reason"` // "leads outside its folder", "is not a regular file"
	// Err is within.ErrOutside or within.ErrNotFile, for errors.Is.
	Err error `json:"-"`
}

// LoadReport is Load, also returning what it refused to read. Everything is
// confined to the workspace, pinned once: its skills folders may be links,
// but only to somewhere inside it, and so may each SKILL.md. Unlike an
// agent's plugins/, nothing here is linked from elsewhere on purpose — the
// agent's own skills/ is where skills were before they became plugins, and
// what is left of it is folders and the links the move left behind, which no
// loader reads.
func LoadReport(workspace string) ([]Skill, []Refusal, error) {
	if strings.TrimSpace(workspace) == "" {
		return nil, nil, nil
	}
	root, err := os.OpenRoot(workspace)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("skills: read %s: %w", workspace, err)
	}
	defer root.Close()
	var refused []Refusal
	own, _, err := loadRoot(root, workspace, Dir, &refused)
	if err != nil {
		return nil, refused, err
	}
	// A repo's own skills, when this directory is a source tree rather than an
	// agent's workspace. They win a name collision: the project's way of doing
	// a thing beats the general one, which is the whole reason to have both.
	project, _, err := loadRoot(root, workspace, ProjectDir, &refused)
	if err != nil {
		return nil, refused, err
	}
	return Merge(own, project), refused, nil
}

// finder is the richer loader the plugins package installs at init: skills
// now live inside plugins as well as in bare folders, and this package cannot
// import the one that knows about plugins (plugins builds on it). Everything
// here that looks a skill up BY NAME — the hub, the roster, Read/Install/
// Remove — goes through All, so it finds a skill wherever it was moved to.
// That is Cordis's service injection in miniature: the leaf asks for "the
// skill finder" and whoever provides it wins.
var finder func(workspace string) ([]Skill, error)

// SetFinder installs the loader All uses. Called once, from an init.
func SetFinder(f func(workspace string) ([]Skill, error)) { finder = f }

// All is every skill an agent holds, wherever it lives: bare folders under
// skills/ and .agents/skills, and inside its plugins. Without a finder
// installed it is Load.
func All(workspace string) ([]Skill, error) {
	if finder != nil {
		return finder(workspace)
	}
	return Load(workspace)
}

// Merge combines sets by name, later winning, and re-sorts. Exported because
// the caller assembling a turn's toolkit does the same join across roots.
func Merge(sets ...[]Skill) []Skill {
	byName := map[string]Skill{}
	for _, set := range sets {
		for _, s := range set {
			byName[s.Name] = s
		}
	}
	out := make([]Skill, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// loadRoot reads the skills in the folder rel of root, every file confined
// to root; base is root's path as named, for the paths a skill reports.
// there says whether the folder was there to read: missing, or refused
// because a link takes it out of root (added to refused), it is not.
func loadRoot(root *os.Root, base, rel string, refused *[]Refusal) (out []Skill, there bool, err error) {
	entries, err := within.List(root, rel)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case errors.Is(err, within.ErrOutside):
		*refused = append(*refused, Refusal{Path: filepath.Join(base, rel), Rel: rel,
			Reason: within.ErrOutside.Error(), Err: within.ErrOutside})
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("skills: read %s: %w", filepath.Join(base, rel), err)
	}

	for _, e := range entries {
		// A file sitting in skills/ is not a skill, and neither is a dotfile.
		// Nor is a link to a folder: List does not follow it.
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		sub := filepath.Join(rel, e.Name())
		if s, ok := read(root, base, sub, e.Name(), "", refused); ok {
			out = append(out, s)
			continue
		}
		// No SKILL.md here: this may be a category holding skills, the layout
		// hermes-agent writes. One level only, and only when the level above
		// held no skill of its own — deeper than that is somebody's notes
		// folder, and walking it would turn every stray SKILL.md on disk into
		// something the agent believes it can do.
		for _, name := range subdirs(root, sub) {
			if s, ok := read(root, base, filepath.Join(sub, name), name, e.Name(), refused); ok {
				out = append(out, s)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, true, nil
}

// read loads the skill folder rel of root, reporting whether it held a skill
// at all. Its SKILL.md is read only when it is a regular file inside root;
// one that is not is added to refused, and is no skill.
func read(root *os.Root, base, rel, fallbackName, category string, refused *[]Refusal) (Skill, bool) {
	dir := filepath.Join(base, rel)
	path := filepath.Join(dir, File)
	// The header is at the top; a SKILL.md past MaxSkillBytes is read that far.
	data, _, err := within.ReadFileIn(root, filepath.Join(rel, File), MaxSkillBytes)
	if err != nil {
		for _, why := range []error{within.ErrOutside, within.ErrNotFile} {
			if errors.Is(err, why) {
				*refused = append(*refused, Refusal{Path: path, Rel: filepath.Join(rel, File), Reason: why.Error(), Err: why})
			}
		}
		return Skill{}, false // a folder with no SKILL.md is just a folder
	}
	s := parse(string(data))
	if s.Name == "" {
		s.Name = fallbackName
	}
	s.Path, s.Dir, s.Category = path, dir, category
	return s, true
}

// subdirs lists the child directories of the folder rel of root, dotfiles
// and links excluded.
func subdirs(root *os.Root, rel string) []string {
	entries, err := within.List(root, rel)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out
}

// parse pulls the frontmatter out of a SKILL.md.
//
// A file whose header is missing or malformed still yields a skill — with no
// description, which reads as "nobody said when to use this" rather than
// vanishing. A skill that is invisible for reasons nobody can see is the worst
// outcome here: the agent cannot use it and cannot be told why.
func parse(body string) Skill {
	body = strings.TrimPrefix(body, "\ufeff") // a BOM from an editor, not part of the header
	if !strings.HasPrefix(body, "---") {
		return Skill{}
	}
	rest := strings.TrimPrefix(body, "---")
	rest = strings.TrimLeft(rest, "\r\n")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return Skill{}
	}
	var fm frontmatter
	if err := yaml.Unmarshal([]byte(rest[:end]), &fm); err != nil {
		return Skill{}
	}
	return Skill{
		Name:        strings.TrimSpace(fm.Name),
		Description: cut(strings.TrimSpace(fm.Description), MaxDescriptionRunes),
	}
}

// Index is the block that goes into a system prompt: what this agent can do,
// and where to read how. Empty when the agent has no skills, so a prompt never
// carries an empty heading.
func Index(list []Skill) string {
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Your skills\n\n")
	b.WriteString("Folders of instructions you have. The line below each name says when it applies — " +
		"when one does, READ its file before starting, because it holds the details this summary does not.\n\n")
	for _, s := range list {
		fmt.Fprintf(&b, "- **%s** — %s\n  `%s`\n", s.Name, orNone(s.Description), s.Path)
	}
	out := b.String()
	if r := []rune(out); len(r) > MaxIndexRunes {
		out = string(r[:MaxIndexRunes]) + fmt.Sprintf(
			"\n\n[skill list truncated — the rest are folders under %s]\n",
			filepath.Dir(list[0].Dir))
	}
	return out
}

func orNone(d string) string {
	if d == "" {
		return "(no description — open it to find out what it does)"
	}
	return d
}

func cut(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max])) + "…"
}

// LoadDir reads the skills in one folder laid out the way a workspace's
// skills/ is — one directory per skill, categories one level deep — plus a
// SKILL.md sitting directly in it, confined to that folder.
func LoadDir(root string) ([]Skill, error) {
	list, _, err := LoadIn(root, ".")
	return list, err
}

// LoadIn is LoadDir for the folder rel of bound, with every file — and the
// folder itself — confined to bound, and what was refused returned.
func LoadIn(bound, rel string) ([]Skill, []Refusal, error) {
	root, err := os.OpenRoot(bound)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("skills: read %s: %w", bound, err)
	}
	defer root.Close()
	return LoadFrom(root, bound, rel)
}

// LoadFrom is LoadIn through a folder already pinned: root, whose path as
// named is base. Exported for plugins, which carry skills of their own and
// must read them exactly the way a workspace's are read, or a skill moved
// into a plugin would quietly change shape; root is then the plugin's folder,
// pinned once for everything read from it, so a skills folder or a SKILL.md
// linked out of the plugin is not read.
func LoadFrom(root *os.Root, base, rel string) ([]Skill, []Refusal, error) {
	var refused []Refusal
	list, there, err := loadRoot(root, base, rel, &refused)
	if err != nil || !there {
		return nil, refused, err
	}
	if s, ok := read(root, base, rel, filepath.Base(filepath.Join(base, rel)), "", &refused); ok {
		list = Merge(list, []Skill{s})
	}
	return list, refused, nil
}

// ReadFrom reads the one skill whose SKILL.md sits directly in the folder rel
// of root — not the skills below it — confined to root like LoadFrom.
func ReadFrom(root *os.Root, base, rel string) (Skill, bool, []Refusal) {
	var refused []Refusal
	s, ok := read(root, base, rel, filepath.Base(filepath.Join(base, rel)), "", &refused)
	return s, ok, refused
}
