// Package supervisor runs a machine's long-lived project servers: the job pm2
// did, in the bomclaw binary itself.
//
// Why not pm2: it is a node daemon (~15 MB idle, plus a node runtime to keep
// installed on every VPS), it merges the environment of whoever ran `pm2
// start` into the app, it restarted okx-bot 565,883 times with nobody told,
// and everything bomclaw knew about an app it learned by parsing `pm2 jlist`.
//
// The design, in the order a reader needs it:
//
//   - Desired state is one JSON file per app in <dir>/apps/<name>.json (a
//     Spec). Writing it is the whole API; the socket only asks the running
//     supervisor to look now instead of on its next tick.
//   - Every app starts in its own session (setsid), with stdout and stderr
//     going straight to files opened O_APPEND. Nothing ties the app to the
//     supervisor's lifetime, so a deploy that restarts the supervisor does not
//     restart the apps: the new one reads <dir>/state.json and adopts every
//     pid whose start time still matches.
//   - One tick a second reaps exits, restarts with backoff, and every
//     sampleEvery reads RSS/CPU of each app's whole process group in a single
//     `ps`, restarts an app over its memory cap, probes its port, and rotates
//     its logs. An app that fails maxFastFails times in a row is parked as
//     "errored" until someone starts it again — no 565,000 restarts.
package supervisor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Spec is what should run. Argv and Env are final: whoever writes a Spec has
// already resolved the binary and wrapped it in its sandbox; the supervisor
// adds nothing to the environment, not even its own.
type Spec struct {
	Name    string            `json:"name"`
	Project string            `json:"project"`
	Cwd     string            `json:"cwd"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env,omitempty"`
	// Port, when set, is probed every sample: three refused connects in a
	// row while the process lives restart it (a hung server).
	Port int `json:"port,omitempty"`
	// MaxMemory restarts the app when its process group's RSS goes above
	// it, in bytes. 0 = no cap.
	MaxMemory int64 `json:"max_memory,omitempty"`
	// Stopped keeps the app's definition but not its process: what `stop`
	// writes, so a reboot comes back to what the owner chose.
	Stopped bool `json:"stopped,omitempty"`
	// Sandboxed is informational: the Argv runs under a sandbox wrapper.
	Sandboxed bool `json:"sandboxed,omitempty"`
	// Meta is the request the Spec was built from (infra.App), kept so a
	// re-run can rewrite it without parsing Argv back. Opaque here.
	Meta json.RawMessage `json:"meta,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidName says whether s can name an app or a project.
func ValidName(s string) bool { return nameRE.MatchString(s) }

func (s Spec) validate() error {
	switch {
	case !ValidName(s.Name):
		return fmt.Errorf("app name %q: lowercase letters, digits, . _ - (max 63)", s.Name)
	case s.Project != "" && !ValidName(s.Project):
		return fmt.Errorf("project %q: lowercase letters, digits, . _ - (max 63)", s.Project)
	case len(s.Argv) == 0 || !filepath.IsAbs(s.Argv[0]):
		return fmt.Errorf("%s: argv[0] must be an absolute path", s.Name)
	case !filepath.IsAbs(s.Cwd):
		return fmt.Errorf("%s: cwd %q must be absolute", s.Name, s.Cwd)
	case s.MaxMemory < 0 || s.Port < 0 || s.Port > 65535:
		return fmt.Errorf("%s: bad port or memory cap", s.Name)
	}
	return nil
}

// Dirs of a supervisor rooted at dir.
func appsDir(dir string) string   { return filepath.Join(dir, "apps") }
func logsDir(dir string) string   { return filepath.Join(dir, "logs") }
func statePath(dir string) string { return filepath.Join(dir, "state.json") }

// SocketPath is where a supervisor rooted at dir listens.
func SocketPath(dir string) string { return filepath.Join(dir, "supervisor.sock") }

// LogPaths are an app's stdout and stderr files.
func LogPaths(dir, name string) (out, errLog string) {
	return filepath.Join(logsDir(dir), name+".out.log"), filepath.Join(logsDir(dir), name+".err.log")
}

// DefaultDir is the machine's supervisor folder: $BOMCLAW_RUNTIME_DIR, else
// ~/.goterm-shared/runtime (beside the pm2 folder it replaces).
func DefaultDir() string {
	if d := os.Getenv("BOMCLAW_RUNTIME_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".goterm-shared", "runtime")
}

// WriteSpec stores s as desired state. It does not start anything by
// itself; a running supervisor picks it up on its next tick (or at once,
// told through the socket).
func WriteSpec(dir string, s Spec) error {
	if err := s.validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(appsDir(dir), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	p := filepath.Join(appsDir(dir), s.Name+".json")
	tmp := p + ".tmp"
	// 0600: Env may hold what the app was given (a PORT, a token it needs).
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ReadSpec reads one app's desired state.
func ReadSpec(dir, name string) (Spec, error) {
	var s Spec
	if !ValidName(name) {
		return s, fmt.Errorf("bad app name %q", name)
	}
	b, err := os.ReadFile(filepath.Join(appsDir(dir), name+".json"))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%s: %w", name, err)
	}
	if s.Name != name {
		return s, fmt.Errorf("%s.json names %q", name, s.Name)
	}
	return s, s.validate()
}

// DeleteSpec forgets an app. A running supervisor stops it on its next tick.
func DeleteSpec(dir, name string) error {
	if !ValidName(name) {
		return fmt.Errorf("bad app name %q", name)
	}
	err := os.Remove(filepath.Join(appsDir(dir), name+".json"))
	if os.IsNotExist(err) {
		return fmt.Errorf("no app %q", name)
	}
	return err
}

// ListSpecs reads every desired app, sorted by project then name. A file
// that does not parse is reported, not skipped silently.
func ListSpecs(dir string) ([]Spec, []error) {
	files, _ := filepath.Glob(filepath.Join(appsDir(dir), "*.json"))
	var out []Spec
	var errs []error
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		s, err := ReadSpec(dir, name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Project != out[j].Project {
			return out[i].Project < out[j].Project
		}
		return out[i].Name < out[j].Name
	})
	return out, errs
}
