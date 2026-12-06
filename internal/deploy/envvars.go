package deploy

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/projectvars"
)

// A project's own variables, per environment, from internal/projectvars:
// config values readable by everyone on the project, secrets write-only and
// sealed. Connectors give a project the credentials of a service connected
// once; these are the project's settings.

// Variable scopes: which environment a value is for.
const (
	ScopeAll     = projectvars.ScopeAll
	ScopeDev     = projectvars.ScopeDev
	ScopePreview = projectvars.ScopePreview
	ScopeProd    = projectvars.ScopeProd
)

// EnvStore is the machine's project variables.
type EnvStore struct {
	*projectvars.Store
}

// EnvStoreBeside is the store in the coordination database at coordDB.
func EnvStoreBeside(coordDB string) *EnvStore {
	s := projectvars.Open(coordDB)
	// A credential-store key copied into a build variable is refused, by
	// fingerprint — the value itself is never compared or read here.
	s.Fingerprints = func() map[string]string {
		fp, err := credentials.OpenTokenStore(coordDB).Fingerprints()
		if err != nil {
			return nil
		}
		return fp
	}
	return &EnvStore{Store: s}
}

// MissingError is a publish refused because a required secret has no value.
type MissingError struct {
	Scope string
	Vars  []projectvars.Var
}

func (e *MissingError) Error() string {
	var parts []string
	for _, v := range e.Vars {
		parts = append(parts, fmt.Sprintf("%s (%s)", v.Name, v.Why))
	}
	return fmt.Sprintf("thiếu secret bắt buộc cho %s: %s — điền ở tab Ship → Biến môi trường, hoặc `bomclaw env generate` nếu là giá trị ngẫu nhiên",
		e.Scope, strings.Join(parts, ", "))
}

// Apply puts an environment's variables on a resolved spec: build-time ones
// into the build's environment, runtime ones beside the connectors' values.
// A required secret with no value stops the publish here, before anything
// is built (the preflight Lovable does by leaving the feature broken, and
// Laravel by failing the boot).
func (s *EnvStore) Apply(r *Resolved, channelID, scope string) error {
	if s == nil {
		return nil
	}
	missing, err := s.Missing(channelID, scope)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return &MissingError{Scope: scope, Vars: missing}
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

// ManifestJSON is the variables in force in scope as a deployment records
// them: names, kinds and digests, no values.
func (s *EnvStore) ManifestJSON(channelID, scope string) string {
	if s == nil {
		return ""
	}
	m, err := s.Manifest(channelID, scope)
	if err != nil {
		return ""
	}
	b, _ := json.Marshal(m)
	return string(b)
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
