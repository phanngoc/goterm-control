package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/agent"
	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/models"
)

// What the wiki knows beyond its pages: search, answers from it with their
// sources, links between pages, and the code it describes — the pages that
// may be out of date, and the generated "code/" section that describes a
// project's repository. The storage side is coord/wikiknow.go.

// wikiAuthor is who a save is recorded under: the person signed in, else
// the operator (a local client).
func wikiAuthor(ctx context.Context) string {
	if id := auth.IdentityFrom(ctx); id != nil && id.AccountID != "" {
		return id.AccountID
	}
	return "owner"
}

// markStale flags the listed pages whose covered files changed since they
// were written. Silent on failure: a listing is never refused for it.
func markStale(deps Deps, channelID string, pages []coord.WikiPage) {
	st, err := deps.Coord.WikiStaleness(channelID)
	if err != nil || len(st) == 0 {
		return
	}
	for i := range pages {
		if s := st[pages[i].Path]; s != nil {
			pages[i].Stale = s
		}
	}
}

func handleWikiKnowledge(ctx context.Context, deps Deps, p wikiParams) (json.RawMessage, error) {
	switch p.Op {
	case "search":
		hits, err := deps.Coord.SearchWiki(p.ChannelID, p.Q, 20)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"results": hits})
	case "links":
		out, back, err := deps.Coord.WikiLinks(p.ChannelID, p.Path)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"out": out, "back": back})
	case "ask":
		res, err := AskWiki(ctx, deps, p.ChannelID, p.Q, wikiAuthor(ctx))
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	case "code_gen":
		t, msg, err := WikiCodeTask(deps.Coord, p.ChannelID, p.Refresh, wikiAuthor(ctx))
		if err != nil {
			return nil, err
		}
		if deps.PokeTasks != nil && t != nil {
			deps.PokeTasks()
		}
		out := map[string]any{"message": msg}
		if t != nil {
			out["task_id"], out["title"] = t.ID, t.Title
		}
		return json.Marshal(out)
	}
	return nil, fmt.Errorf("unknown op %q", p.Op)
}

// --- ask ---------------------------------------------------------------------------

// WikiAnswer is an answer drawn from a wiki, with what it was drawn from.
type WikiAnswer struct {
	Answer  string       `json:"answer"`
	Sources []WikiSource `json:"sources"`
	// Credits is what the answer was charged to the room's workspace; 0 when
	// no model was asked.
	Credits float64 `json:"credits,omitempty"`
}

// WikiSource is one numbered passage an answer may cite as [n].
type WikiSource struct {
	N       int    `json:"n"`
	Path    string `json:"path"`
	Title   string `json:"title"`
	Heading string `json:"heading,omitempty"`
	URL     string `json:"url"`
	text    string
}

const (
	askPages        = 6
	askPerPageChars = 2500
	askTotalChars   = 12000
	askTimeout      = 90 * time.Second
)

var askInflight = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

// ErrNoAskModel is an Ask on a gateway with no model to answer it.
var ErrNoAskModel = errors.New("no model is set up to answer from the wiki on this BomClaw")

const askSystem = `You answer questions using ONLY the numbered wiki passages the user gives you.
Rules:
- Answer in the language of the question.
- After every statement taken from a passage, cite it as [n]; several as [1][3].
- If the passages do not contain the answer, say plainly that the wiki does not cover it, and name the closest passage if any. Never use outside knowledge to fill gaps.
- Be brief: a direct answer first, then only what the reader needs. Markdown is fine.`

// AskWiki answers a question from one room's wiki: the pages a search finds,
// the sections of each that match best, numbered, handed to a one-shot model
// told to cite them.
func AskWiki(ctx context.Context, deps Deps, channelID, q, who string) (*WikiAnswer, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, fmt.Errorf("a question is required")
	}
	if len([]rune(q)) > 1000 {
		return nil, fmt.Errorf("the question is too long (1000 characters at most)")
	}
	sources, err := askSources(deps.Coord, channelID, q)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return &WikiAnswer{Answer: "Wiki của phòng này chưa có trang nào nói về điều này.", Sources: []WikiSource{}}, nil
	}
	if deps.OneShot == nil {
		return nil, ErrNoAskModel
	}
	// The workspace pays for the answer like for a turn: it must hold enough
	// before the model is asked (Internal and the operator's own are never
	// refused).
	ws := ""
	c, err := deps.Coord.GetChannel(channelID)
	if err != nil {
		return nil, fmt.Errorf("ask: room %s: %w", channelID, err)
	}
	ws = c.WorkspaceID
	if ws == "" {
		ws = coord.DefaultWorkspaceID
	}
	// The answer is computed on the host, out of any sandbox, from a prompt
	// that holds a customer's question. Only a one-shot that has no tools to
	// act on it may run it (docs/design/byo-agents.md, M4).
	if !coord.Trusted(ws) {
		if tf, ok := deps.OneShot.(interface{ ToolFree() bool }); !ok || !tf.ToolFree() {
			return nil, fmt.Errorf("ask: this agent's one-shot model can use tools on the host, so it does not answer customer workspaces")
		}
	}
	if err := deps.Coord.CheckCredits(ws, askNeed); err != nil {
		return nil, err
	}
	key := channelID + "\x00" + who
	askInflight.Lock()
	if askInflight.m[key] {
		askInflight.Unlock()
		return nil, fmt.Errorf("a question to this wiki is still being answered — wait for it")
	}
	askInflight.m[key] = true
	askInflight.Unlock()
	defer func() {
		askInflight.Lock()
		delete(askInflight.m, key)
		askInflight.Unlock()
	}()

	var b strings.Builder
	b.WriteString("Wiki passages:\n\n")
	for _, s := range sources {
		fmt.Fprintf(&b, "[%d] %s — %s\n%s\n\n", s.N, s.Title, s.Heading, s.text)
	}
	b.WriteString("Question: " + q)

	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	ch, err := deps.OneShot.Stream(ctx, agent.StreamParams{
		Model:        deps.OneShotModel,
		SystemPrompt: askSystem,
		Messages:     []agent.Message{{Role: "user", Content: b.String()}},
		MaxTokens:    1200,
	})
	if err != nil {
		return nil, fmt.Errorf("ask: %w", err)
	}
	var ans strings.Builder
	var usage *agent.Usage
	var failed error
	for ev := range ch {
		switch ev.Type {
		case "text":
			ans.WriteString(ev.Text)
		case "end":
			usage = ev.Usage
		case "error":
			failed = ev.Error
		}
	}
	answer := strings.TrimSpace(ans.String())
	// What the model read and wrote is paid for, an answer or not.
	usd, credits := askCost(deps.OneShotModel, usage, b.Len()+len(askSystem), ans.Len())
	if usage != nil || answer != "" {
		if err := deps.Coord.ChargeAsk(ws, deps.OneShotModel, credits, usd, channelID, who, "hỏi wiki"); err != nil {
			log.Printf("wiki ask: charge %s: %v", channelID, err)
		}
	}
	if failed != nil {
		return nil, fmt.Errorf("ask: %w", failed)
	}
	if answer == "" {
		return nil, fmt.Errorf("ask: the model gave no answer")
	}
	return &WikiAnswer{Answer: answer, Sources: citedFirst(sources, answer), Credits: math.Round(credits*100) / 100}, nil
}

// askNeed is the credit a workspace must hold to ask: a little over what an
// answer from passages within askBudget costs on the CLI's small model.
const askNeed = 1.0

// askCost is what one answer cost, in USD at API list price and in credit.
// Without usage from the backend, tokens are estimated from the characters
// sent and received (about four to a token); without a price for the model,
// askNeed is charged.
func askCost(model string, u *agent.Usage, sentChars, gotChars int) (usd, credits float64) {
	if u == nil {
		u = &agent.Usage{InputTokens: sentChars / 4, OutputTokens: gotChars / 4}
	}
	usd, ok := models.CostUSD(model, u.InputTokens, u.OutputTokens, u.CacheRead, u.CacheWrite,
		u.InputTokens+u.CacheRead+u.CacheWrite)
	if !ok {
		return 0, askNeed
	}
	return usd, usd * coord.CreditsPerUSD
}


var citeRe = regexp.MustCompile(`\[(\d{1,2})\]`)

// citedFirst keeps every source (the numbers in the answer refer to them)
// but lists the ones the answer cites before the rest.
func citedFirst(src []WikiSource, answer string) []WikiSource {
	cited := map[int]bool{}
	for _, m := range citeRe.FindAllStringSubmatch(answer, -1) {
		var n int
		fmt.Sscan(m[1], &n)
		cited[n] = true
	}
	out := append([]WikiSource{}, src...)
	sort.SliceStable(out, func(i, j int) bool { return cited[out[i].N] && !cited[out[j].N] })
	return out
}

// askSources picks the passages a question is answered from: up to two
// sections of each page search finds, the ones with the most of the
// question's words, within a budget.
func askSources(db *coord.DB, channelID, q string) ([]WikiSource, error) {
	hits, err := db.SearchWiki(channelID, q, askPages)
	if err != nil {
		return nil, err
	}
	words := coord.QueryWords(q)
	var out []WikiSource
	total := 0
	for _, h := range hits {
		body, _, err := db.ReadWikiBytes(channelID, h.Path)
		if err != nil {
			continue
		}
		secs := coord.WikiSections(coord.WikiPlainText(body, h.Format), h.Title)
		type scored struct {
			s     coord.WikiSection
			score int
			i     int
		}
		var ranked []scored
		for i, s := range secs {
			f := coord.FoldText(s.Heading + "\n" + s.Text)
			n := 0
			for _, w := range words {
				n += strings.Count(f, w)
			}
			ranked = append(ranked, scored{s, n, i})
		}
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
		take := 0
		pageChars := 0
		for _, r := range ranked {
			if take == 2 || (take > 0 && r.score == 0) {
				break
			}
			text := r.s.Text
			room := askPerPageChars - pageChars
			if room > askTotalChars-total {
				room = askTotalChars - total
			}
			if room <= 200 {
				break
			}
			if len(text) > room {
				text = cutBytes(text, room) + "…"
			}
			heading := r.s.Heading
			if heading == h.Title {
				heading = ""
			}
			out = append(out, WikiSource{N: len(out) + 1, Path: h.Path, Title: h.Title, Heading: heading,
				URL: db.WikiPageURL(channelID, h.Path), text: text})
			pageChars += len(text)
			total += len(text)
			take++
		}
		if total >= askTotalChars {
			break
		}
	}
	return out, nil
}

// cutBytes cuts s to at most n bytes without splitting a character.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

// --- the generated code section ----------------------------------------------------

// WikiConfig is the "wiki" key of a project's bomclaw.json: how its code
// section is generated. Like DeepWiki's .devin/wiki.json, it steers what
// the generator writes without anyone editing generated pages.
type WikiConfig struct {
	// Code is "manual" (the default: generated when someone asks) or "auto"
	// (refreshed after each PROD publish or push that leaves pages stale).
	Code string `json:"code,omitempty"`
	// Notes are told to the generator: what matters, what to skip.
	Notes string `json:"notes,omitempty"`
	// Pages, when set, are the pages to write (titles or paths).
	Pages []string `json:"pages,omitempty"`
}

// ReadWikiConfig reads a project's wiki configuration. Missing is zero.
func ReadWikiConfig(dir string) WikiConfig {
	var cfg struct {
		Wiki WikiConfig `json:"wiki"`
	}
	if dir == "" {
		return WikiConfig{}
	}
	raw, err := os.ReadFile(filepath.Join(dir, deploy.Manifest))
	if err != nil {
		return WikiConfig{}
	}
	_ = json.Unmarshal(raw, &cfg)
	return cfg.Wiki
}

// WikiCodeFolder is where the generated section lives in a wiki.
const WikiCodeFolder = "code"

const wikiCodeTitle = "Wiki: viết khu Code"
const wikiRefreshTitle = "Wiki: cập nhật khu Code"

// wikiCodeMu makes WikiCodeTask's look for an open task and its add one step.
var wikiCodeMu sync.Mutex

// WikiCodeTask queues the work that writes (or, with refresh, updates) a
// room's generated code section. It returns no task — and says why — when
// there is nothing to do or the same work is already queued.
func WikiCodeTask(db *coord.DB, channelID string, refresh bool, by string) (*coord.Task, string, error) {
	c, err := db.GetChannel(channelID)
	if err != nil {
		return nil, "", err
	}
	if c.Workspace == "" {
		return nil, "", fmt.Errorf("%s has no project folder — there is no code to describe", channelID)
	}
	head := coord.GitHead(c.Workspace)
	if head == "" {
		return nil, "", fmt.Errorf("%s is not a git checkout with a commit — the code section cites commits", c.Workspace)
	}
	title := wikiCodeTitle
	var stale map[string]*coord.WikiStale
	if refresh {
		title = wikiRefreshTitle
		all, err := db.WikiStaleness(channelID)
		if err != nil {
			return nil, "", err
		}
		covs, _ := db.WikiCoverages(channelID)
		stale = map[string]*coord.WikiStale{}
		for p, s := range all {
			if covs[p].Generated == "code" {
				stale[p] = s
			}
		}
		if len(stale) == 0 {
			return nil, "Không có trang nào trong khu Code bị lỗi thời.", nil
		}
	}
	// One at a time: a second click, or a push while the last refresh runs,
	// adds nothing. The lock makes the look and the add one step, so a PROD
	// publish and the push of the same commit arriving together queue one.
	wikiCodeMu.Lock()
	defer wikiCodeMu.Unlock()
	if open, err := db.ListTasks(coord.TaskFilter{ChannelID: channelID, Limit: 200}); err == nil {
		for _, t := range open {
			if (t.Title == wikiCodeTitle || t.Title == wikiRefreshTitle) && !isTerminal(t.State) {
				return nil, fmt.Sprintf("Đã có việc %q (%s) đang chờ hoặc đang chạy.", t.Title, t.ID), nil
			}
		}
	}
	body := wikiCodePrompt(c, head, ReadWikiConfig(c.Workspace), stale)
	t, err := db.CreateTask(coord.NewTask{
		CreatedBy:  firstNonEmptyStr(by, "wiki"),
		Title:      title,
		Body:       body,
		ChannelID:  channelID,
		Acceptance: "Every page listed is saved under code/ with generated=code and its covers, each claim cites path:line.",
	})
	if err != nil {
		return nil, "", err
	}
	return t, "Đã giao việc " + t.Title + ".", nil
}

func isTerminal(state string) bool {
	for _, s := range coord.TerminalTaskStates {
		if s == state {
			return true
		}
	}
	return false
}

func wikiCodePrompt(c *coord.Channel, head string, cfg WikiConfig, stale map[string]*coord.WikiStale) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Write the CODE section of the wiki of room %s: pages that explain this project's source code "+
		"(the checkout at %s, commit %s) to a developer who has never seen it.\n\n", c.ID, c.Workspace, head[:min(12, len(head))])
	if stale != nil {
		b.WriteString("This is a REFRESH. Only these generated pages are out of date; read each one (wiki_read), " +
			"read the files that changed, and rewrite what is no longer true. Keep what still is.\n\n")
		paths := make([]string, 0, len(stale))
		for p := range stale {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		for _, p := range paths {
			fmt.Fprintf(&b, "- %s — changed since it was written: %s\n", p, strings.Join(stale[p].Changed, ", "))
		}
		b.WriteString("\n")
	} else {
		b.WriteString("Structure (adapt it to the code; skip what does not exist):\n" +
			"- code/overview.md — what the project is, how it runs, the main parts, a mermaid diagram of them\n" +
			"- code/architecture.md — how the parts talk to each other and where data lives, with a mermaid diagram\n" +
			"- code/<module>.md — one page per main package/module: its job, key types and functions, how a request flows through it\n" +
			"- code/testing.md — how it is tested and how to run the tests\n\n" +
			"First list what is already under code/ (wiki_list) and update those pages rather than writing new ones beside them.\n\n")
	}
	if len(cfg.Pages) > 0 {
		b.WriteString("The project asks for these pages: " + strings.Join(cfg.Pages, "; ") + "\n\n")
	}
	if cfg.Notes != "" {
		b.WriteString("The project's notes for the wiki: " + cfg.Notes + "\n\n")
	}
	b.WriteString("Rules:\n" +
		"- Every statement about the code cites where it is, as `path/to/file.go:120` (or a range :120-140). Read the code; never describe what you did not read.\n" +
		"- Use mermaid code blocks for diagrams. Link related pages with [[code/other-page]].\n" +
		"- Write in the language the room uses (Vietnamese if unsure).\n" +
		"- Save each page with the wiki_write tool: path under code/, generated \"code\", and covers = the files the page describes. " +
		"Without the tool: `bomclaw wiki put --channel " + c.ID + " --path code/<page>.md --generated code --covers a,b --file <file>`.\n" +
		"- Finish with the list of pages written and their links.\n")
	return b.String()
}

// WikiOnCommit is told that a room's project reached a new commit (a PROD
// publish finished, or a push to its default branch). When the project asked
// for its code section to keep itself current, the pages that went out of
// date are given to an agent to refresh.
func WikiOnCommit(db *coord.DB, channelID string) (string, error) {
	c, err := db.GetChannel(channelID)
	if err != nil || c.Workspace == "" {
		return "", err
	}
	if ReadWikiConfig(c.Workspace).Code != "auto" {
		return "", nil
	}
	t, msg, err := WikiCodeTask(db, channelID, true, "wiki")
	if err != nil || t == nil {
		return msg, err
	}
	return "queued " + t.ID, nil
}

// WikiOnDeploy is an OnFinish hook: a PROD publish that succeeded is a new
// commit for the wiki.
func WikiOnDeploy(db *coord.DB) func(d *coord.Deployment, logTail string) {
	return func(d *coord.Deployment, _ string) {
		if d == nil || d.Slot != "" || d.Kind == coord.DeployKindDestroy || d.Status != coord.DeploySucceeded {
			return
		}
		go func() {
			if msg, err := WikiOnCommit(db, d.ChannelID); err != nil {
				log.Printf("wiki: after %s: %v", d.ID, err)
			} else if msg != "" {
				log.Printf("wiki: after %s: %s", d.ID, msg)
			}
		}()
	}
}
