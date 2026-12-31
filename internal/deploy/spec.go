// Package deploy is a project's PROD environment: the same project a channel
// previews locally (DEV, bomclaw.json "preview"), published to Cloudflare.
//
// The shape is Lovable's: you build and look at it in one place, and Publish
// pushes a snapshot to a public URL — manually, so a half-finished edit never
// reaches anyone. Here DEV is the dashboard's Preview (local, behind the
// login) and PROD is a Cloudflare Worker serving the built static files, on a
// workers.dev address and optionally a domain on one of your Cloudflare zones,
// with an optional D1 database uploaded from the project's local SQLite file.
//
// Declared in the project's bomclaw.json, next to "preview":
//
//	{
//	  "preview": {"command": "npm run dev -- --port $PORT --host $HOST"},
//	  "deploy": {
//	    "target": "cloudflare",
//	    "build": "npm run build",
//	    "static": "dist",
//	    "domain": "phim.bomclaw.org",
//	    "database": {"engine": "sqlite", "file": "data/app.db"}
//	  }
//	}
//
// Supabase is the next database engine; "engine" exists so that adding it
// does not change the shape.
package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ngocp/goterm-control/internal/connectors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ngocp/goterm-control/internal/plugins"
)

// Manifest is the project file both environments are declared in.
const Manifest = "bomclaw.json"

// Spec is bomclaw.json's "deploy" object.
type Spec struct {
	// Target is the provider PROD lives on (see Provider): "cloudflare"
	// (the default), "fly", "aws" or "vercel" — or "host", for a PROD that
	// is processes on this machine.
	Target string `json:"target"`
	// Recipe names what runs on the host ("bomclaw"). Host only.
	Recipe string `json:"recipe,omitempty"`
	// Name is the Worker's name, which is also its workers.dev subdomain.
	// Default: the channel's id without "ch_", made DNS-safe.
	Name string `json:"name,omitempty"`
	// Build runs in the project before anything is uploaded.
	Build string `json:"build,omitempty"`
	// Cwd is where Build runs and Static is found, relative to the project.
	Cwd string `json:"cwd,omitempty"`
	// Static is the folder of built files to serve.
	Static string `json:"static,omitempty"`
	// SPA serves index.html for unknown paths, for client-side routers.
	SPA bool `json:"spa,omitempty"`
	// Main is an optional Worker script (an API in front of the files).
	// Without it the Worker serves files only.
	Main string `json:"main,omitempty"`
	// Dockerfile is the project's own image, for an app that runs a server
	// process (Fly.io). Relative to Cwd.
	Dockerfile string `json:"dockerfile,omitempty"`
	// Framework has Vercel build the project's source itself ("nextjs",
	// "vite", "astro"…) instead of uploading a folder built here. Vercel only.
	Framework string `json:"framework,omitempty"`
	// Port is the port that image listens on (Fly.io, AWS ECS).
	// Default 8080.
	Port int `json:"port,omitempty"`
	// Region is where it runs: a Fly.io region ("sin", default $FLY_REGION)
	// or an AWS region ("ap-southeast-1", default $AWS_REGION).
	Region string `json:"region,omitempty"`
	// Domain is a hostname on one of your Cloudflare zones. Optional: every
	// Worker also answers on <name>.<account>.workers.dev.
	Domain string `json:"domain,omitempty"`
	// Database is uploaded only when asked (deploy --with-db): it REPLACES
	// the production tables.
	Database *Database `json:"database,omitempty"`

	// Install prepares a clean checkout before Build ("npm ci"). Guessed
	// from the lockfile when empty; "none" to skip.
	Install string `json:"install,omitempty"`
	// Source is what a publish carries: "commit" (the default — a clean
	// checkout of HEAD, so a half-finished edit never reaches PROD) or
	// "workdir" (the project folder as it is).
	Source string `json:"source,omitempty"`
	// Health is how PROD is checked after a publish, and watched afterwards.
	Health *Health `json:"health,omitempty"`
	// Auto publishes when the branch is pushed to GitHub. Off unless declared.
	Auto *Auto `json:"auto,omitempty"`
	// Previews gives every pull request its own copy, removed when it closes.
	Previews bool `json:"previews,omitempty"`
	// Notify is which events are said in the project's room: start, success,
	// failure, rollback, down, up. Default: all but start.
	Notify []string `json:"notify,omitempty"`

	// Development is environments.development, beside "deploy" in the file
	// (dev.go). Nil: the project has no DEV and publishes as it always did.
	Development *DevSpec `json:"-"`
}

// Health is the check a live version has to pass.
type Health struct {
	// Path is requested on the live URL. Default "/".
	Path string `json:"path,omitempty"`
	// Status is the answer that counts as healthy. Default: any 2xx or 3xx.
	Status int `json:"status,omitempty"`
	// Contains is text the answer's body must include. Optional.
	Contains string `json:"contains,omitempty"`
	// Timeout is how long, in seconds, a new version gets to become
	// healthy. Default 60.
	Timeout int `json:"timeout,omitempty"`
	// Rollback returns PROD to the last good version when the check fails.
	// Default true; say false to keep the broken version up for a look.
	Rollback *bool `json:"rollback,omitempty"`
	// Monitor keeps checking after the publish and says in the room when
	// PROD stops answering. Default true.
	Monitor *bool `json:"monitor,omitempty"`
}

// AutoRollback reports whether a failed check undoes the publish.
func (h *Health) AutoRollback() bool { return h != nil && (h.Rollback == nil || *h.Rollback) }

// Monitored reports whether PROD is watched after the publish.
func (h *Health) Monitored() bool { return h != nil && (h.Monitor == nil || *h.Monitor) }

// Auto is publish-on-push.
type Auto struct {
	// Branch is the branch whose pushes publish. Default: the repository's
	// default branch.
	Branch string `json:"branch,omitempty"`
}

// Notifies reports whether an event is said in the room.
func (s *Spec) Notifies(event string) bool {
	if s == nil || len(s.Notify) == 0 {
		return event != "start"
	}
	for _, e := range s.Notify {
		if e == event || e == "all" {
			return true
		}
	}
	return false
}

// Database is the project's data, local in DEV and hosted in PROD.
type Database struct {
	// Engine: "sqlite" — a local SQLite file, hosted as Cloudflare D1.
	// "supabase" is reserved for the Postgres path.
	Engine string `json:"engine"`
	// File is the DEV database, relative to the project.
	File string `json:"file"`
	// Name is the D1 database. Default: <worker name>-db.
	Name string `json:"name,omitempty"`
	// Binding is what a Main script calls it (env.DB). Default "DB".
	Binding string `json:"binding,omitempty"`
	// Backup keeps copies of the PROD database on this machine: "daily" or
	// "weekly". A copy is also taken before an upload replaces it, and the
	// upload is refused when that copy cannot be made — unless this is
	// "off", for a database the provider cannot export (D1 refuses ones
	// with virtual tables).
	Backup string `json:"backup,omitempty"`
}

var dnsUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// DefaultName is a channel id as a Worker name: lowercase, DNS-safe, ≤ 63.
func DefaultName(channelID string) string {
	n := strings.ToLower(strings.TrimPrefix(channelID, "ch_"))
	n = strings.Trim(dnsUnsafe.ReplaceAllString(n, "-"), "-")
	if len(n) > 63 {
		n = strings.Trim(n[:63], "-")
	}
	if n == "" {
		n = "project"
	}
	return n
}

// Read returns the project's deploy spec, or nil when it declares none.
func Read(projectDir string) (*Spec, error) {
	raw, err := plugins.ReadProjectFile(projectDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse reads bomclaw.json's bytes. nil, nil: no deploy declared.
func Parse(raw []byte) (*Spec, error) {
	var mf struct {
		Deploy *Spec `json:"deploy"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		return nil, fmt.Errorf("%s: %w", Manifest, err)
	}
	s := mf.Deploy
	dev, err := parseDev(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Manifest, err)
	}
	if s == nil {
		if dev != nil {
			return nil, fmt.Errorf("%s: %w", Manifest, dev.validate(nil))
		}
		return nil, nil
	}
	s.Development = dev
	if s.Target == "" {
		s.Target = DefaultTarget
	}
	prov, err := For(s.Target)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Manifest, err)
	}
	if s.Static == "" && s.Main == "" && s.Dockerfile == "" && s.Framework == "" && s.Target != HostTarget {
		return nil, fmt.Errorf("%s: deploy needs \"static\" (the built folder), \"main\" (a Cloudflare Worker script), \"dockerfile\" (an app with a server, on Fly.io or AWS) or \"framework\" (source Vercel builds)", Manifest)
	}
	if s.Name != "" && DefaultName(s.Name) != s.Name {
		return nil, fmt.Errorf("%s: deploy.name %q must be lowercase letters, digits and dashes", Manifest, s.Name)
	}
	if s.Recipe != "" && s.Target != HostTarget {
		return nil, fmt.Errorf("%s: deploy.recipe is for \"target\": \"host\"", Manifest)
	}
	if err := prov.Validate(s); err != nil {
		return nil, fmt.Errorf("%s: %w", Manifest, err)
	}
	switch s.Source {
	case "", "commit", "workdir":
	default:
		return nil, fmt.Errorf("%s: deploy.source %q must be \"commit\" or \"workdir\"", Manifest, s.Source)
	}
	if h := s.Health; h != nil && h.Path != "" && !strings.HasPrefix(h.Path, "/") {
		return nil, fmt.Errorf("%s: deploy.health.path %q must start with /", Manifest, h.Path)
	}
	if d := s.Database; d != nil {
		switch d.Backup {
		case "", "daily", "weekly", "off":
		default:
			return nil, fmt.Errorf("%s: deploy.database.backup %q must be \"daily\", \"weekly\" or \"off\"", Manifest, d.Backup)
		}
	}
	if dev != nil {
		if err := dev.validate(s); err != nil {
			return nil, fmt.Errorf("%s: %w", Manifest, err)
		}
	}
	return s, nil
}

// Write sets bomclaw.json's "deploy" and keeps every other key.
func Write(projectDir string, s *Spec) error {
	path := filepath.Join(projectDir, Manifest)
	doc := map[string]json.RawMessage{}
	if raw, err := plugins.ReadProjectFile(projectDir); err == nil {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%s is not a JSON object, not touching it: %w", Manifest, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	doc["deploy"] = b
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}

// Resolved is a spec with its defaults filled in and paths made absolute.
type Resolved struct {
	Spec
	ProjectDir string
	WorkDir    string // ProjectDir/Cwd
	StaticDir  string // absolute; "" without Static
	MainPath   string // absolute; "" without Main
	DockerPath string // absolute; "" without Dockerfile
	DBFile     string // absolute; "" without a database
	DBName     string
	DBBinding  string
	// BuildVars are extra NAME=value pairs for the build's environment, and
	// Vars extra values for the running app: the project's own variables for
	// the environment being published (see envvars.go).
	BuildVars []string
	Vars      []connectors.Var
	// Preview marks a copy that is not PROD: it keeps no domain and touches
	// no production database.
	Preview bool
}

// ForSlot is r as the copy a slot names: PROD for "", else a preview under
// its own name, without PROD's domain or database.
func (r Resolved) ForSlot(slot string) Resolved {
	if slot == "" {
		return r
	}
	r.Name = DefaultName(r.Name + "-" + slot)
	r.Domain, r.Spec.Domain = "", ""
	r.Database, r.Spec.Database = nil, nil
	r.DBFile, r.DBName, r.DBBinding = "", "", ""
	r.Preview = true
	return r
}

// Resolve fills defaults for the channel whose project this is.
func (s *Spec) Resolve(projectDir, channelID string) Resolved {
	r := Resolved{Spec: *s, ProjectDir: projectDir}
	if r.Name == "" {
		r.Name = DefaultName(channelID)
	}
	r.WorkDir = filepath.Join(projectDir, s.Cwd)
	if s.Static != "" {
		r.StaticDir = filepath.Join(r.WorkDir, s.Static)
	}
	if s.Main != "" {
		r.MainPath = filepath.Join(r.WorkDir, s.Main)
	}
	if s.Dockerfile != "" {
		r.DockerPath = filepath.Join(r.WorkDir, s.Dockerfile)
	}
	if d := s.Database; d != nil {
		r.DBFile = filepath.Join(projectDir, d.File)
		r.DBName = d.Name
		if r.DBName == "" {
			r.DBName = r.Name + "-db"
		}
		r.DBBinding = d.Binding
		if r.DBBinding == "" {
			r.DBBinding = "DB"
		}
	}
	return r
}
