// Package selfinfo is what a bomclaw process says about itself to others on
// this machine: which commit it runs, since when, and what it uses.
//
// It answers over loopback because nothing else works from inside an agent's
// sandbox, where `ps` may not run and `launchctl list` comes back empty — and
// because after a dashboard-only deploy the gateways still run the older
// build, which no file on disk can tell.
package selfinfo

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"time"
)

// Commit is the commit this binary was built from, set by scripts/deploy.sh
// (-ldflags -X). Empty in a build made any other way.
var Commit string

// Path is where every bomclaw server answers it, to loopback callers only.
const Path = "/api/self"

// Info is one process.
type Info struct {
	Commit     string    `json:"commit,omitempty"`
	PID        int       `json:"pid"`
	StartedAt  time.Time `json:"started_at"`
	MemBytes   int64     `json:"mem_bytes"`   // memory the Go runtime holds from the OS
	CPUSeconds float64   `json:"cpu_seconds"` // user + system since the start; 0 where unread (Windows)
	Goroutines int       `json:"goroutines"`
}

var started = time.Now()

// Now reads this process.
func Now() Info {
	i := Info{Commit: Commit, PID: os.Getpid(), StartedAt: started.UTC(), Goroutines: runtime.NumGoroutine()}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	i.MemBytes = int64(ms.Sys - ms.HeapReleased)
	i.CPUSeconds = cpuSeconds()
	return i
}

// Handler answers callers for which local is true, and is not there for
// anyone else: the commit PROD runs is not the public's business.
func Handler(local func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !local(r) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Now())
	}
}
