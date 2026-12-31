package deploy

import (
	"context"
	"time"
)

// Looking at a running PROD: what its code logged, and what it is doing. Each
// is an optional interface, as MetricsReader is — a provider that cannot
// answer says so by not having it, and nothing pretends a zero.

// LogQuery is which log lines are wanted.
type LogQuery struct {
	Since    time.Duration // how far back; DefaultLogSince when 0
	Errors   bool          // only errors
	Contains string        // only lines holding this text, case aside
	Service  string        // host: one of its processes; "" for all
	Limit    int           // newest lines kept; DefaultLogLimit when 0
}

const (
	DefaultLogSince = time.Hour
	MaxLogSince     = 7 * 24 * time.Hour
	DefaultLogLimit = 100
	MaxLogLimit     = 500
)

// Bounded is q with its defaults filled in and its limits kept.
func (q LogQuery) Bounded() LogQuery {
	if q.Since <= 0 {
		q.Since = DefaultLogSince
	}
	if q.Since > MaxLogSince {
		q.Since = MaxLogSince
	}
	if q.Limit <= 0 {
		q.Limit = DefaultLogLimit
	}
	if q.Limit > MaxLogLimit {
		q.Limit = MaxLogLimit
	}
	return q
}

// LogLine is one line PROD wrote. Text has credentials masked and no visitor
// headers; it is still whatever the app printed, a stranger's input included.
type LogLine struct {
	At      time.Time `json:"at,omitempty"`
	Level   string    `json:"level,omitempty"`
	Service string    `json:"service,omitempty"`
	Text    string    `json:"text"`
}

// AppLogs is the answer, oldest line first.
type AppLogs struct {
	Since time.Time `json:"since"`
	Lines []LogLine `json:"lines"`
	// Matched is how many lines matched, when more than Lines holds.
	Matched int `json:"matched"`
	// Note says why there may be nothing here to read, so that silence is
	// not taken for health.
	Note string `json:"note,omitempty"`
}

// LogReader is a provider that can read a project's running logs.
type LogReader interface {
	AppLogs(ctx context.Context, r Resolved, q LogQuery) (*AppLogs, error)
}

// ProjectMetrics is one project's PROD over a window.
type ProjectMetrics struct {
	Window string `json:"window"`
	// Worker is nil when the provider counted nothing for it; Note says why.
	Worker    *WorkerMetric `json:"worker,omitempty"`
	Database  *DBMetric     `json:"database,omitempty"`
	Host      *HostMetrics  `json:"host,omitempty"`
	Processes []HostProcess `json:"processes,omitempty"`
	Note      string        `json:"note,omitempty"`
}

// HostMetrics is the machine PROD runs on.
type HostMetrics struct {
	Load      [3]float64 `json:"load"`
	CPUs      int        `json:"cpus"`
	MemTotal  int64      `json:"mem_total"`
	MemUsed   int64      `json:"mem_used"`
	DiskTotal int64      `json:"disk_total"`
	DiskFree  int64      `json:"disk_free"`
	BootedAt  time.Time  `json:"booted_at,omitempty"`
}

// HostProcess is one process of a PROD that runs on this machine.
type HostProcess struct {
	Name       string    `json:"name"`
	Port       int       `json:"port,omitempty"`
	Up         bool      `json:"up"`
	Error      string    `json:"error,omitempty"`
	Commit     string    `json:"commit,omitempty"`
	PID        int       `json:"pid,omitempty"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	MemBytes   int64     `json:"mem_bytes,omitempty"`
	CPUSeconds float64   `json:"cpu_seconds,omitempty"`
}

// ProjectMetricsReader is a provider that can report one project's usage.
type ProjectMetricsReader interface {
	ProjectMetrics(ctx context.Context, r Resolved, window time.Duration) (*ProjectMetrics, error)
}

// Manual is a provider bomclaw watches and does not publish to: HowTo says
// how a deploy is done there instead.
type Manual interface {
	HowTo(r Resolved) string
}
