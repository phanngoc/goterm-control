package deploy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/connectors"
)

// A project's own variables, per environment. Connectors give a project the
// credentials of a service the owner connected once for the whole machine;
// these are the project's settings — an API base URL, a feature flag, a key
// that differs between DEV and PROD. Until now both environments read the
// same values, so DEV pointed wherever PROD did.
//
// Kept in a 0600 file beside the coordination database, like secrets.yaml and
// for the same reason: live values, never in the database every command opens.

// EnvFile is the store's name, beside the coordination database.
const EnvFile = "project-env.json"

// Variable scopes: which environment a value is for.
const (
	ScopeAll     = "all"
	ScopeDev     = "dev"
	ScopePreview = "preview"
	ScopeProd    = "prod"
)

// EnvVar is one variable of one project.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Scope is the environment it applies to. A value for one environment
	// wins over an "all" value of the same name.
	Scope string `json:"scope"`
	// Build makes it part of the build's environment (a VITE_… value that
	// is compiled into the bundle). It is then public by construction.
	Build bool `json:"build"`
	// Runtime hands it to the running app: the dev server in DEV, the
	// Worker's / app's secrets in PROD.
	Runtime bool `json:"runtime"`
	// Secret masks it on screen. It does not change where it goes.
	Secret    bool   `json:"secret"`
	UpdatedAt string `json:"updated_at,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// EnvStore is the file of every project's variables.
type EnvStore struct {
	path string
	mu   sync.Mutex
}

// EnvStoreBeside is the store next to a coordination database file.
func EnvStoreBeside(coordDB string) *EnvStore {
	return &EnvStore{path: filepath.Join(filepath.Dir(coordDB), EnvFile)}
}

func (s *EnvStore) load() (map[string][]EnvVar, error) {
	doc := map[string][]EnvVar{}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return doc, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	return doc, nil
}

func (s *EnvStore) save(doc map[string][]EnvVar) error {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".project-env-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// List returns a project's variables, by name then scope.
func (s *EnvStore) List(channelID string) ([]EnvVar, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return nil, err
	}
	out := append([]EnvVar{}, doc[channelID]...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Scope < out[j].Scope
	})
	return out, nil
}

// Set stores one variable; the same name and scope is replaced. An empty
// value with keep leaves the stored value as it is, so a screen that only
// ever sees a mask can change the flags.
func (s *EnvStore) Set(channelID string, v EnvVar, keep bool) error {
	if !envNameRe.MatchString(v.Name) {
		return fmt.Errorf("variable name %q must be letters, digits and _ and not start with a digit", v.Name)
	}
	switch v.Scope {
	case "":
		v.Scope = ScopeAll
	case ScopeAll, ScopeDev, ScopePreview, ScopeProd:
	default:
		return fmt.Errorf("scope %q must be all, dev, preview or prod", v.Scope)
	}
	if !v.Build && !v.Runtime {
		v.Runtime = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return err
	}
	v.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	list := doc[channelID]
	for i := range list {
		if list[i].Name == v.Name && list[i].Scope == v.Scope {
			if v.Value == "" && keep {
				v.Value = list[i].Value
			}
			list[i] = v
			doc[channelID] = list
			return s.save(doc)
		}
	}
	doc[channelID] = append(list, v)
	return s.save(doc)
}

// Unset removes one variable of one scope ("" removes the name everywhere).
func (s *EnvStore) Unset(channelID, name, scope string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return err
	}
	var kept []EnvVar
	for _, v := range doc[channelID] {
		if v.Name == name && (scope == "" || v.Scope == scope) {
			continue
		}
		kept = append(kept, v)
	}
	if len(kept) == 0 {
		delete(doc, channelID)
	} else {
		doc[channelID] = kept
	}
	return s.save(doc)
}

// For is the variables in force in one environment: every "all" value,
// overridden by that environment's own.
func (s *EnvStore) For(channelID, scope string) ([]EnvVar, error) {
	all, err := s.List(channelID)
	if err != nil {
		return nil, err
	}
	pick := map[string]EnvVar{}
	for _, v := range all {
		if v.Scope == ScopeAll {
			pick[v.Name] = v
		}
	}
	for _, v := range all {
		if v.Scope == scope {
			pick[v.Name] = v
		}
	}
	out := make([]EnvVar, 0, len(pick))
	for _, v := range pick {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Apply puts an environment's variables on a resolved spec: build-time ones
// into the build's environment, runtime ones beside the connectors' values.
func (s *EnvStore) Apply(r *Resolved, channelID, scope string) error {
	if s == nil {
		return nil
	}
	vars, err := s.For(channelID, scope)
	if err != nil {
		return err
	}
	for _, v := range vars {
		if v.Build {
			r.BuildVars = append(r.BuildVars, v.Name+"="+v.Value)
		}
		if v.Runtime {
			r.Vars = append(r.Vars, connectors.Var{Name: v.Name, Value: v.Value, Connector: "project"})
		}
	}
	return nil
}

// DevEnv is NAME=value for a project's dev server: DEV's variables, both
// kinds, since a dev server builds and runs at once.
func (s *EnvStore) DevEnv(channelID string) []string {
	if s == nil {
		return nil
	}
	vars, err := s.For(channelID, ScopeDev)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		out = append(out, v.Name+"="+v.Value)
	}
	return out
}

// Masked is v with a secret's value hidden, for a screen.
func (v EnvVar) Masked() EnvVar {
	if v.Secret && v.Value != "" {
		if n := len(v.Value); n > 8 {
			v.Value = "••••" + v.Value[n-4:]
		} else {
			v.Value = "••••"
		}
	}
	return v
}
