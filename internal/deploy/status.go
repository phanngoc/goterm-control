package deploy

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// ProdStatus is PROD as Cloudflare reports it.
type ProdStatus struct {
	Provider  string `json:"provider,omitempty"` // deploy.target
	Title     string `json:"title,omitempty"`    // "Cloudflare"
	Declared  bool   `json:"declared"`
	Connected bool   `json:"connected"` // credentials present
	Error     string `json:"error,omitempty"`
	Name      string `json:"name,omitempty"`
	Deployed  bool   `json:"deployed"`
	// Version is which version is live (see version.go).
	Version *ProdVersion `json:"version,omitempty"`
	// DeployedAt is when the live version went out.
	DeployedAt string `json:"deployed_at,omitempty"`
	// URL is where it answers: the custom domain when one is attached, else
	// workers.dev.
	URL        string   `json:"url,omitempty"`
	WorkersDev string   `json:"workers_dev,omitempty"`
	Domains    []string `json:"domains,omitempty"`
	// WantDomain is the domain bomclaw.json asks for; it shows as pending
	// until a deploy attaches it.
	WantDomain string    `json:"want_domain,omitempty"`
	Database   *DBStatus `json:"database,omitempty"`
	// Account is whose account it runs in and on which plan; Services are the
	// provider's products the project is built on (see account.go).
	Account  *Account `json:"account,omitempty"`
	Services []string `json:"services,omitempty"`
	// DiscoveredFrom is set when PROD is not declared in bomclaw.json but a
	// live Worker was matched to the project (see discover.go): what matched.
	DiscoveredFrom string `json:"discovered_from,omitempty"`
	// Manual is how this PROD is deployed when bomclaw does not publish it
	// (Manual); a screen shows it in place of a Publish button.
	Manual string `json:"manual,omitempty"`
	// Processes are what a PROD on this machine runs (host.go).
	Processes []HostProcess `json:"processes,omitempty"`
}

// DBStatus is one environment's database.
type DBStatus struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`   // file (DEV) or D1 name (PROD)
	Exists bool   `json:"exists"` // created / present
	Bytes  int64  `json:"bytes"`
	Tables int    `json:"tables"`
	Error  string `json:"error,omitempty"`
}

// DevStatus is the local half: what a deploy would upload.
type DevStatus struct {
	Declared  bool      `json:"declared"`
	StaticDir string    `json:"static_dir,omitempty"`
	Built     bool      `json:"built"` // the static folder exists and is not empty
	BuiltAt   string    `json:"built_at,omitempty"`
	Files     int       `json:"files"`
	Database  *DBStatus `json:"database,omitempty"`
}

// Dev inspects the local build and database.
func Dev(r Resolved) DevStatus {
	st := DevStatus{Declared: true, StaticDir: r.StaticDir}
	if r.StaticDir != "" {
		var newest time.Time
		n := 0
		_ = walkFiles(r.StaticDir, func(info os.FileInfo) {
			n++
			if info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		})
		st.Files = n
		st.Built = n > 0
		if n > 0 {
			st.BuiltAt = newest.Format(time.RFC3339)
		}
	}
	if r.Database != nil {
		st.Database = LocalDB(r.DBFile)
	}
	return st
}

// LocalDB describes a SQLite file without changing it.
func LocalDB(path string) *DBStatus {
	st := &DBStatus{Engine: "sqlite", Name: path}
	info, err := os.Stat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			st.Error = err.Error()
		}
		return st
	}
	st.Exists, st.Bytes = true, info.Size()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		st.Error = err.Error()
		return st
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&st.Tables); err != nil {
		st.Error = err.Error()
	}
	return st
}

// Prod asks Cloudflare what is live.
func Prod(ctx context.Context, c *Client, r Resolved) ProdStatus {
	st := ProdStatus{Declared: true, Name: r.Name, WantDomain: r.Domain, Connected: c != nil && c.Creds.OK()}
	if !st.Connected {
		st.Error = ErrNoCreds.Error()
		return st
	}
	// The questions are independent, so they are asked at once: one after
	// another they took over four seconds, and the room header waits on this.
	var (
		wg      sync.WaitGroup
		dep     *Deployment
		depErr  error
		sub     string
		hosts   []string
		hostErr error
		db      *DBStatus
	)
	wg.Add(3)
	go func() { defer wg.Done(); dep, depErr = c.LatestDeployment(ctx, r.Name) }()
	go func() { defer wg.Done(); sub, _ = c.Subdomain(ctx) }()
	go func() { defer wg.Done(); hosts, hostErr = c.Domains(ctx, r.Name) }()
	if r.Database != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db = &DBStatus{Engine: "d1", Name: r.DBName}
			if d, err := c.FindD1(ctx, r.DBName); err != nil {
				db.Error = err.Error()
			} else if d != nil {
				db.Exists, db.Bytes, db.Tables = true, d.FileSize, d.NumTables
			}
		}()
	}
	wg.Wait()

	if depErr != nil {
		st.Error = depErr.Error()
		return st
	}
	if dep != nil {
		st.Deployed = true
		st.DeployedAt = dep.CreatedOn.Format(time.RFC3339)
		st.Version = dep.Version()
		if sub != "" {
			st.WorkersDev = fmt.Sprintf("https://%s.%s.workers.dev", r.Name, sub)
			st.URL = st.WorkersDev
		}
		if hostErr == nil {
			st.Domains = hosts
			if len(hosts) > 0 {
				st.URL = "https://" + hosts[0]
			}
		}
	}
	st.Database = db
	return st
}

func walkFiles(dir string, fn func(os.FileInfo)) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := dir + string(os.PathSeparator) + e.Name()
		if e.IsDir() {
			_ = walkFiles(p, fn)
			continue
		}
		if info, err := e.Info(); err == nil {
			fn(info)
		}
	}
	return nil
}
