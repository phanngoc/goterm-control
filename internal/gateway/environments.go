package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
)

// A channel's two environments, side by side: DEV is the project on this
// machine (its Preview, its build, its local database), PROD is the same
// project published to Cloudflare (internal/deploy). Answered by the dashboard
// process, which also runs previews — it stays up while agents restart, and a
// deploy should not die with the agent that asked for it.

// EnvStatus is both environments of one channel.
type EnvStatus struct {
	ChannelID  string            `json:"channel_id"`
	ProjectDir string            `json:"project_dir,omitempty"`
	Declared   bool              `json:"declared"` // bomclaw.json has "deploy"
	Error      string            `json:"error,omitempty"`
	Spec       *deploy.Spec      `json:"spec,omitempty"`
	Dev        EnvDev            `json:"dev"`
	Prod       deploy.ProdStatus `json:"prod"`
	// Development is DEV as deployed (environments.development): Dev above is
	// the folder being worked in.
	Development *EnvDevelopment `json:"development,omitempty"`
	Deploy      *DeployJobView  `json:"deploy,omitempty"`
	// DevAhead is how many commits DEV has that PROD does not run: 0 when
	// PROD runs DEV's HEAD, -1 when it cannot be told (PROD's commit unknown).
	DevAhead int `json:"dev_ahead"`
	// Queued is how many deployments of this project are waiting or running.
	Queued int `json:"queued"`
	// Health is PROD as the monitor last saw it, when the project declares
	// a health check.
	Health *coord.DeployHealth `json:"health,omitempty"`
}

// EnvDev is the local environment.
type EnvDev struct {
	Preview *PreviewStatus    `json:"preview,omitempty"`
	Build   *deploy.DevStatus `json:"build,omitempty"`
	// Git is the project folder's checkout: the version DEV is at.
	Git *deploy.GitVersion `json:"git,omitempty"`
}

// DeployJobView is the last deploy of a channel, running or finished.
type DeployJobView struct {
	// ID is the deployment in the ledger (env.history, env.logs).
	ID       string         `json:"id,omitempty"`
	Status   string         `json:"status,omitempty"`
	Kind     string         `json:"kind,omitempty"`
	Commit   string         `json:"commit,omitempty"`
	Source   string         `json:"source,omitempty"`
	Running  bool           `json:"running"`
	Started  string         `json:"started"`
	Finished string         `json:"finished,omitempty"`
	WithDB   bool           `json:"with_db"`
	DryRun   bool           `json:"dry_run"`
	Result   *deploy.Result `json:"result,omitempty"`
	Error    string         `json:"error,omitempty"`
}

func (m *EnvManager) resolve(channelID string) (*coord.Channel, *deploy.Spec, error) {
	c, err := m.coord.GetChannel(channelID)
	if err != nil {
		return nil, nil, err
	}
	if c.Workspace == "" {
		return c, nil, fmt.Errorf("%s has no project folder — environments belong to project rooms", channelID)
	}
	s, err := deploy.Read(c.Workspace)
	if err == nil && s != nil && s.Target == deploy.HostTarget && !operatorRoom(c) {
		// This machine's processes are the operator's, whatever a
		// customer's project file says.
		return c, nil, fmt.Errorf("deploy.target %q is not available in this workspace", s.Target)
	}
	if s != nil && s.Development != nil && !operatorRoom(c) {
		// DEV runs a project's own code on this machine, outside any
		// sandbox: not a customer's.
		s.Development = nil
	}
	return c, s, err
}

// operatorRoom: the room is in the operator's own workspace, not a customer's.
func operatorRoom(c *coord.Channel) bool {
	return c.WorkspaceID == "" || c.WorkspaceID == coord.DefaultWorkspaceID
}

// looking resolves a project whose PROD is about to be read. A customer's
// Worker lives in the operator's account under a name their project file does
// not decide, so theirs is refused rather than guessed.
func (m *EnvManager) looking(channelID string) (deploy.Provider, deploy.Resolved, error) {
	c, spec, err := m.resolve(channelID)
	if err != nil {
		return nil, deploy.Resolved{}, err
	}
	if !operatorRoom(c) {
		return nil, deploy.Resolved{}, fmt.Errorf("log và metric của PROD chưa có cho workspace khách")
	}
	if spec == nil {
		return nil, deploy.Resolved{}, fmt.Errorf("%s chưa khai báo PROD (\"deploy\" trong %s)", channelID, deploy.Manifest)
	}
	prov, err := m.Provider(spec.Target)
	return prov, spec.Resolve(c.Workspace, channelID), err
}

// AppLogs is what a project's running PROD logged.
func (m *EnvManager) AppLogs(ctx context.Context, channelID string, q deploy.LogQuery) (*deploy.AppLogs, error) {
	prov, r, err := m.looking(channelID)
	if err != nil {
		return nil, err
	}
	lr, ok := prov.(deploy.LogReader)
	if !ok {
		return nil, fmt.Errorf("bomclaw chưa đọc được log của app trên %s", prov.Title())
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return lr.AppLogs(ctx, r, q)
}

// Metrics is what a project's running PROD is doing.
func (m *EnvManager) Metrics(ctx context.Context, channelID string, window time.Duration) (*deploy.ProjectMetrics, error) {
	prov, r, err := m.looking(channelID)
	if err != nil {
		return nil, err
	}
	mr, ok := prov.(deploy.ProjectMetricsReader)
	if !ok {
		return nil, fmt.Errorf("bomclaw chưa đọc được metric theo dự án trên %s", prov.Title())
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return mr.ProjectMetrics(ctx, r, window)
}

// Status reports both environments. It never changes anything.
func (m *EnvManager) Status(ctx context.Context, channelID string) EnvStatus {
	st := m.status(ctx, channelID)
	if v := st.Prod.Version; v != nil && v.Commit != "" {
		dir := st.ProjectDir
		if st.Spec != nil && st.Spec.Cwd != "" && deploy.Git(ctx, dir) == nil {
			dir = filepath.Join(dir, st.Spec.Cwd)
		}
		st.DevAhead = deploy.CommitsSince(ctx, dir, v.Commit)
		if dev := st.Development; dev != nil {
			dev.Ahead = deploy.CommitsBetween(ctx, st.ProjectDir, v.Commit, dev.Commit)
		}
	}
	return st
}

func (m *EnvManager) status(ctx context.Context, channelID string) EnvStatus {
	st := EnvStatus{ChannelID: channelID, DevAhead: -1}
	c, spec, err := m.resolve(channelID)
	if c != nil {
		st.ProjectDir = c.Workspace
		st.Dev.Git = deploy.Git(ctx, c.Workspace)
	}
	if m.preview != nil && c != nil && c.Workspace != "" {
		p := m.preview.Status(channelID)
		st.Dev.Preview = &p
	}
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Deploy = m.jobView(channelID)
	st.Queued = m.pending(channelID)
	if spec != nil && spec.Health != nil && m.coord != nil {
		h := m.coord.GetDeployHealth(channelID)
		st.Health = &h
	}
	if spec == nil {
		// Not declared yet — but whether the infrastructure is connected is
		// a fact about the account, not the project, and it is the first
		// thing the room header shows.
		st.Prod = m.accountOnly(ctx, deploy.DefaultTarget, c)
		return st
	}
	st.Declared, st.Spec = true, spec
	st.Development = m.development(ctx, c, spec)
	if st.Dev.Git == nil && spec.Cwd != "" {
		// The checkout is a folder inside the project's.
		st.Dev.Git = deploy.Git(ctx, filepath.Join(c.Workspace, spec.Cwd))
	}
	r := spec.Resolve(c.Workspace, channelID)
	dev := deploy.Dev(r)
	st.Dev.Build = &dev
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prov, err := m.Provider(spec.Target)
	if err != nil {
		st.Prod = deploy.ProdStatus{Declared: true, Provider: spec.Target, Error: err.Error()}
		return st
	}
	st.Prod = prov.Status(ctx, r)
	return st
}

// accountOnly is PROD before a project declares it: which provider it would
// go to, whether that provider is connected, and the account it reaches.
func (m *EnvManager) accountOnly(ctx context.Context, target string, c *coord.Channel) deploy.ProdStatus {
	prov, err := m.Provider(target)
	if err != nil {
		return deploy.ProdStatus{}
	}
	ok, hint := prov.Connected()
	st := deploy.ProdStatus{Provider: prov.Name(), Title: prov.Title(), Connected: ok}
	if !ok {
		st.Error = hint
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// A project published by hand (wrangler, from its own folder) is live
	// without a word in bomclaw.json; say so rather than "no PROD".
	if dv, ok := prov.(deploy.Discoverer); ok && c != nil {
		if found, from := dv.Discover(ctx, m.candidates(c)); found != nil {
			st = *found
			st.DiscoveredFrom = from
		}
	}
	if ar, isReader := prov.(deploy.AccountReader); isReader {
		st.Account = ar.Account(ctx)
	}
	return st
}

// candidates are the Worker names a project may be live under, most specific
// first: what its own wrangler configs say, the name `bomclaw env` would give
// it, its folder, then the repos the room keeps.
func (m *EnvManager) candidates(c *coord.Channel) []deploy.Candidate {
	out := deploy.WranglerNames(c.Workspace)
	out = append(out, deploy.Candidate{Name: deploy.DefaultName(c.ID), Source: "tên phòng"})
	if c.Workspace != "" {
		out = append(out, deploy.Candidate{Name: filepath.Base(c.Workspace), Source: "thư mục dự án"})
	}
	if repos, err := m.coord.ListRepos(c.ID); err == nil {
		for _, r := range repos {
			if i := strings.LastIndex(r.Repo, "/"); i >= 0 {
				out = append(out, deploy.Candidate{Name: r.Repo[i+1:], Source: "repo " + r.Repo})
			}
		}
	}
	return out
}
