package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/secrets"
)

// GitHub talks to the ship engine here. A push to a project's branch
// publishes it — when the project asked for that ("deploy": {"auto": {}}),
// never by default. A pull request gets its own copy of the project
// ("previews": true), whose address is written on the pull request, and
// which is removed when the pull request closes.
//
// The endpoint is public by necessity — GitHub has no login here — so every
// request must be signed with the machine's webhook secret (HMAC-SHA256, the
// X-Hub-Signature-256 header). A pull request from a fork is never built:
// building runs the fork's code on this machine, beside the project's secrets.

// GitHubHookPath is where GitHub posts.
const GitHubHookPath = "/api/hooks/github"

const hookSecretKey = "github_hook_secret"

// HookSecret is the machine's webhook secret, made on first use.
func (m *EnvManager) HookSecret() string {
	if s := m.coord.Meta(hookSecretKey); s != "" {
		return s
	}
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	s := hex.EncodeToString(b)
	if err := m.coord.SetMeta(hookSecretKey, s); err != nil {
		log.Printf("ship: store webhook secret: %v", err)
	}
	// Two processes may have raced; whichever value is stored is the one.
	return firstNonEmptyStr(m.coord.Meta(hookSecretKey), s)
}

// GitHubInfo is how a project is, or could be, wired to GitHub.
type GitHubInfo struct {
	Repo       string `json:"repo,omitempty"`
	WebhookURL string `json:"webhook_url,omitempty"`
	Secret     string `json:"secret,omitempty"`
	// Auto and Previews are what bomclaw.json asks for.
	Auto     bool   `json:"auto"`
	Branch   string `json:"branch,omitempty"`
	Previews bool   `json:"previews"`
	// PreviewsSupported is whether the project's provider can host them.
	PreviewsSupported bool   `json:"previews_supported"`
	Note              string `json:"note,omitempty"`
}

// GitHub reports a project's GitHub wiring.
func (m *EnvManager) GitHub(ctx context.Context, channelID string) GitHubInfo {
	info := GitHubInfo{Secret: m.HookSecret()}
	if origin := connectors.Origin(secrets.PathBeside(m.coord.Path())); origin != "" {
		info.WebhookURL = origin + GitHubHookPath
	} else {
		info.Note = "The dashboard's public address is not known yet (gateway.auth.public_host), so GitHub has nowhere to post."
	}
	c, spec, err := m.resolve(channelID)
	if c == nil {
		return info
	}
	info.Repo = m.repoOf(ctx, c)
	if err != nil || spec == nil {
		return info
	}
	if spec.Auto != nil {
		info.Auto, info.Branch = true, spec.Auto.Branch
	}
	info.Previews = spec.Previews
	if prov, err := m.Provider(spec.Target); err == nil {
		_, info.PreviewsSupported = prov.(deploy.Destroyer)
	}
	return info
}

// repoOf is the GitHub repository behind a project: the room's primary
// linked repo, else its folder's origin.
func (m *EnvManager) repoOf(ctx context.Context, c *coord.Channel) string {
	if repos, err := m.coord.ListRepos(c.ID); err == nil {
		for _, r := range repos {
			if r.Role == coord.RepoPrimary {
				return r.Repo
			}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return deploy.RemoteRepo(cctx, c.Workspace)
}

// roomsFor are the project rooms a repository's events are for: those whose
// folder is a checkout of it. A room that merely links the repo elsewhere is
// not built from its pushes.
func (m *EnvManager) roomsFor(ctx context.Context, repo string) []coord.Channel {
	chans, err := m.coord.ListChannels("", "")
	if err != nil {
		return nil
	}
	var out []coord.Channel
	for _, c := range chans {
		if c.Workspace == "" || !c.ArchivedAt.IsZero() {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		got := deploy.RemoteRepo(cctx, c.Workspace)
		cancel()
		if strings.EqualFold(got, repo) {
			out = append(out, c)
		}
	}
	return out
}

type ghEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Action     string `json:"action"`
	Number     int    `json:"number"`
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	PullRequest struct {
		Head struct {
			SHA  string `json:"sha"`
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	} `json:"pull_request"`
}

// GitHubHook is the HTTP handler behind GitHubHookPath.
func (m *EnvManager) GitHubHook() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
		if err != nil {
			http.Error(w, "unreadable body", http.StatusBadRequest)
			return
		}
		if !validSignature(m.HookSecret(), body, r.Header.Get("X-Hub-Signature-256")) {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		did, err := m.HandleGitHub(r.Context(), r.Header.Get("X-GitHub-Event"), body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "did": did})
	}
}

func validSignature(secret string, body []byte, header string) bool {
	if secret == "" || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// HandleGitHub acts on one verified event and says what it did.
func (m *EnvManager) HandleGitHub(ctx context.Context, event string, body []byte) ([]string, error) {
	did := []string{}
	if event == "ping" {
		return append(did, "pong"), nil
	}
	if event != "push" && event != "pull_request" {
		return append(did, "ignored: "+event), nil
	}
	var ev ghEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	repo := ev.Repository.FullName
	if repo == "" {
		return nil, fmt.Errorf("event names no repository")
	}
	by := coord.Member{Kind: coord.MemberAgent, ID: "github"}
	for _, c := range m.roomsFor(ctx, repo) {
		spec, err := deploy.Read(c.Workspace)
		if err != nil || spec == nil {
			continue
		}
		switch event {
		case "push":
			// The wiki hears of every push to the default branch, whether or
			// not the project publishes on push.
			if !ev.Deleted && ev.Ref == "refs/heads/"+ev.Repository.DefaultBranch {
				if msg, err := WikiOnCommit(m.coord, c.ID); err != nil {
					did = append(did, c.ID+": wiki: "+err.Error())
				} else if msg != "" {
					did = append(did, c.ID+": wiki: "+msg)
				}
			}
			if spec.Development != nil && operatorRoom(&c) {
				did = append(did, c.ID+": "+m.pushToDev(&c, spec, ev.Ref, ev.After, ev.Repository.DefaultBranch, repo, ev.Deleted, by))
				continue
			}
			if spec.Auto == nil {
				did = append(did, c.ID+": auto-deploy is off")
				continue
			}
			branch := firstNonEmptyStr(spec.Auto.Branch, ev.Repository.DefaultBranch)
			if ev.Deleted || ev.Ref != "refs/heads/"+branch || ev.After == "" {
				did = append(did, c.ID+": not a push to "+branch)
				continue
			}
			d, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Trigger: "webhook", By: by,
				Commit: ev.After, Branch: branch, Repo: repo})
			if err != nil {
				did = append(did, c.ID+": "+err.Error())
				continue
			}
			did = append(did, fmt.Sprintf("%s: queued %s for %s", c.ID, d.ID, shortSHA(ev.After)))

		case "pull_request":
			if !spec.Previews || ev.Number <= 0 {
				did = append(did, c.ID+": previews are off")
				continue
			}
			slot := fmt.Sprintf("pr-%d", ev.Number)
			switch ev.Action {
			case "opened", "reopened", "synchronize":
				if !strings.EqualFold(ev.PullRequest.Head.Repo.FullName, repo) {
					did = append(did, c.ID+": pull request from a fork is not built")
					continue
				}
				d, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Slot: slot, Trigger: "webhook", By: by,
					Commit: ev.PullRequest.Head.SHA, Branch: ev.PullRequest.Head.Ref, PR: ev.Number, Repo: repo})
				if err != nil {
					did = append(did, c.ID+": "+err.Error())
					continue
				}
				did = append(did, fmt.Sprintf("%s: queued preview %s (%s)", c.ID, slot, d.ID))
			case "closed":
				if last, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Slot: &slot, Limit: 1}); len(last) == 0 ||
					last[0].Kind == coord.DeployKindDestroy {
					did = append(did, c.ID+": no preview to remove")
					continue
				}
				d, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Slot: slot, Kind: coord.DeployKindDestroy,
					Trigger: "webhook", By: by, PR: ev.Number, Repo: repo})
				if err != nil {
					did = append(did, c.ID+": "+err.Error())
					continue
				}
				did = append(did, fmt.Sprintf("%s: removing preview %s (%s)", c.ID, slot, d.ID))
			default:
				did = append(did, c.ID+": ignored pull_request."+ev.Action)
			}
		}
	}
	if len(did) == 0 {
		did = append(did, "no project room is a checkout of "+repo)
	}
	return did, nil
}

// --- telling the pull request ---------------------------------------------------

const previewMarker = "<!-- bomclaw-preview -->"

// CommentPreview is an OnFinish hook: it writes a preview's address (or its
// failure) on the pull request, in one comment it keeps up to date.
func (m *EnvManager) CommentPreview(d *coord.Deployment, logTail string) {
	if d.PR <= 0 || d.Repo == "" || d.Status == coord.DeployCancelled {
		return
	}
	var body string
	switch {
	case d.Kind == coord.DeployKindDestroy && d.Status == coord.DeploySucceeded:
		body = "Preview removed — the pull request was closed."
	case d.Kind == coord.DeployKindDestroy:
		body = "The preview could not be removed: " + d.Error
	case d.Status == coord.DeploySucceeded:
		body = fmt.Sprintf("**Preview** of `%s`: %s", shortSHA(d.Commit), d.URL)
		if d.Health != "" {
			body += "\n\nHealth check: " + d.Health
		}
	default:
		body = fmt.Sprintf("**Preview failed** for `%s`: %s\n\n```\n%s\n```", shortSHA(d.Commit), d.Error, logTail)
	}
	body = previewMarker + "\n" + body + "\n\n<sub>bomclaw · " + d.ID + "</sub>"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := upsertPRComment(ctx, d.Repo, d.PR, body); err != nil {
		log.Printf("ship: comment on %s#%d: %v", d.Repo, d.PR, err)
	}
}

func upsertPRComment(ctx context.Context, repo string, pr int, body string) error {
	var comments []struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
	}
	if err := GitHubAPI(ctx, http.MethodGet, fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", repo, pr), nil, &comments); err != nil {
		return err
	}
	for _, c := range comments {
		if strings.Contains(c.Body, previewMarker) {
			return GitHubAPI(ctx, http.MethodPatch, fmt.Sprintf("repos/%s/issues/comments/%d", repo, c.ID), map[string]string{"body": body}, nil)
		}
	}
	return GitHubAPI(ctx, http.MethodPost, fmt.Sprintf("repos/%s/issues/%d/comments", repo, pr), map[string]string{"body": body}, nil)
}

// InstallHook creates the webhook on the project's repository.
func (m *EnvManager) InstallHook(ctx context.Context, channelID string) (string, error) {
	info := m.GitHub(ctx, channelID)
	if info.Repo == "" {
		return "", fmt.Errorf("%s's folder is not a checkout of a GitHub repository", channelID)
	}
	if info.WebhookURL == "" {
		return "", fmt.Errorf("%s", info.Note)
	}
	var hooks []struct {
		ID     int64 `json:"id"`
		Config struct {
			URL string `json:"url"`
		} `json:"config"`
	}
	if err := GitHubAPI(ctx, http.MethodGet, "repos/"+info.Repo+"/hooks", nil, &hooks); err != nil {
		return "", err
	}
	cfg := map[string]any{"name": "web", "active": true, "events": []string{"push", "pull_request"},
		"config": map[string]string{"url": info.WebhookURL, "content_type": "json", "secret": info.Secret}}
	for _, h := range hooks {
		if h.Config.URL == info.WebhookURL {
			if err := GitHubAPI(ctx, http.MethodPatch, fmt.Sprintf("repos/%s/hooks/%d", info.Repo, h.ID), cfg, nil); err != nil {
				return "", err
			}
			return "updated the webhook on " + info.Repo, nil
		}
	}
	if err := GitHubAPI(ctx, http.MethodPost, "repos/"+info.Repo+"/hooks", cfg, nil); err != nil {
		return "", err
	}
	return "created the webhook on " + info.Repo, nil
}

// GitHubAPI calls GitHub's REST API: with GITHUB_TOKEN when one is stored or
// set, else through the `gh` CLI the person is already signed in to. A var
// for tests.
var GitHubAPI = func(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		payload, _ = json.Marshal(in)
	}
	if tok := firstNonEmptyStr(deploy.Lookup("GITHUB_TOKEN"), deploy.Lookup("GH_TOKEN")); tok != "" {
		req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com/"+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode >= 300 {
			return fmt.Errorf("github %s %s: %s %s", method, path, resp.Status, truncateLine(string(b), 200))
		}
		if out != nil {
			return json.Unmarshal(b, out)
		}
		return nil
	}
	gh := ghBinary()
	if gh == "" {
		return fmt.Errorf("no GitHub access: store GITHUB_TOKEN (bomclaw secrets) or install and sign in to the gh CLI")
	}
	args := []string{"api", "--method", method, path}
	if in != nil {
		args = append(args, "--input", "-")
	}
	cmd := exec.CommandContext(ctx, gh, args...)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh api %s %s: %v %s", method, path, err, truncateLine(stderr.String(), 200))
	}
	if out != nil {
		return json.Unmarshal(stdout.Bytes(), out)
	}
	return nil
}

func ghBinary() string {
	if p, err := exec.LookPath("gh"); err == nil {
		return p
	}
	// launchd gives the dashboard almost no PATH.
	for _, p := range []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}
