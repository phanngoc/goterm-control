// Package router picks the model for each agent turn, so a customer never has
// to: they see credit spent, not model names.
//
// Three tiers. T0 is fast and cheap (Haiku): titles, summaries, short
// questions. T1 is the everyday agent (Sonnet): drafting, multi-step lookups,
// small edits. T2 is deep work (Opus, high effort): code across files, long
// research, goals, and whatever already failed a tier down.
//
// The decision is made before the CLI starts, from signals that cost nothing
// — what kind of turn, how long the message is, whether a repository is
// attached, whether a task is on its second attempt — and only when those
// say nothing clear is a cheap model asked to classify the message. A person
// can always decide for themselves with a keyword in the message: #nhanh,
// #kỹ, #max. A room can have a default mode.
//
// A conversation keeps its model while its prompt cache is warm: the cache
// belongs to one model, and switching mid-conversation means writing the
// whole context again at the new model's price. So a later turn only moves
// up (an escalation), never down, unless someone asks with a keyword.
//
// Lessons taken from Devin (one unit of spend, not tokens) and Cursor (Auto
// picks the model; running out never silently downgrades quality) — see
// docs/model-router.md.
package router

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ngocp/goterm-control/internal/agent"
)

// Tier is one rung of model strength.
type Tier string

const (
	T0 Tier = "T0"
	T1 Tier = "T1"
	T2 Tier = "T2"
)

func (t Tier) rank() int {
	switch t {
	case T0:
		return 0
	case T1:
		return 1
	case T2:
		return 2
	}
	return -1
}

func (t Tier) valid() bool { return t.rank() >= 0 }

func up(t Tier) Tier {
	switch t {
	case T0:
		return T1
	default:
		return T2
	}
}

// Keyword is what a person typed to choose for themselves.
type Keyword string

const (
	KeyNone Keyword = ""
	KeyFast Keyword = "nhanh"
	KeyDeep Keyword = "ky"
	KeyMax  Keyword = "max"
)

// Label is how a turn's mode is shown under its answer: never a model name.
func Label(kw Keyword, t Tier) string {
	switch kw {
	case KeyFast:
		return "Nhanh"
	case KeyDeep:
		return "Kỹ"
	case KeyMax:
		return "Max"
	}
	switch t {
	case T0:
		return "Tự động · nhanh"
	case T2:
		return "Tự động · kỹ"
	}
	return "Tự động"
}

var (
	keywordRE = regexp.MustCompile(`(?i)(^|\s)#(nhanh|kỹ|ky|kĩ|max)(\s|$|[.,!?;:])`)
	spacesRE  = regexp.MustCompile(` {2,}`)
)

// ParseKeyword finds a mode keyword in a message and returns the message
// without it. The last keyword wins; with or without the diacritic.
func ParseKeyword(text string) (Keyword, string) {
	kw := KeyNone
	cleaned := text
	// Twice: two keywords in a row share the space between them.
	for range 2 {
		cleaned = keywordRE.ReplaceAllStringFunc(cleaned, func(m string) string {
			sub := keywordRE.FindStringSubmatch(m)
			switch strings.ToLower(sub[2]) {
			case "nhanh":
				kw = KeyFast
			case "max":
				kw = KeyMax
			default:
				kw = KeyDeep
			}
			return sub[1] + sub[3]
		})
	}
	if kw == KeyNone {
		return KeyNone, text
	}
	return kw, strings.TrimSpace(spacesRE.ReplaceAllString(cleaned, " "))
}

// Kind is what a turn is for.
type Kind string

const (
	KindRoom     Kind = "room"     // a mention in a project room or a DM
	KindDirect   Kind = "direct"   // the owner's Direct room / dashboard chat
	KindTask     Kind = "task"     // a task run from the queue
	KindSchedule Kind = "schedule" // a scheduled run
	KindFlush    Kind = "flush"    // a memory flush
	KindTitle    Kind = "title"    // naming a session
	KindSummary  Kind = "summary"  // a summary nobody waits on
)

// Signals is what is known about a turn before it starts.
type Signals struct {
	Kind         Kind
	Session      string // conversation key, for stickiness
	Text         string // the message, keyword already removed
	Keyword      Keyword
	RoomMode     string // the room's default: "" | nhanh | ky
	HasFiles     bool
	RepoAttached bool
	Goal         bool
	Attempt      int  // a task's attempt number; > 1 is a rework
	Internal     bool // the operator's own workspace
	MaxTier      Tier // the plan's ceiling; "" = T2
	TurnCap      float64
	MaxTurnCap   float64
}

// Decision is the router's answer.
type Decision struct {
	Tier    Tier    `json:"tier"`
	Model   string  `json:"model"`  // "" = the agent's default model
	Effort  string  `json:"effort"` // "" = the agent's default effort
	Keyword Keyword `json:"keyword,omitempty"`
	Reason  string  `json:"reason"`
	// Rules is what the router would have chosen without the keyword — kept
	// in the trace to learn where people override it.
	Rules Tier `json:"rules"`
	// Applied is false in shadow mode: the decision is recorded, not used.
	Applied bool    `json:"applied"`
	Cap     float64 `json:"cap"` // credits this turn may spend; 0 = no cap
	Label   string  `json:"label"`
}

// Tags is the decision as trace tags (coord reads "tier:").
func (d Decision) Tags() []string {
	tags := []string{"tier:" + string(d.Tier), "router.rules:" + string(d.Rules), "router.reason:" + d.Reason}
	if d.Keyword != KeyNone {
		tags = append(tags, "router.keyword:"+string(d.Keyword))
	}
	if !d.Applied {
		tags = append(tags, "router.shadow")
	}
	return tags
}

// Mode is how far the router is trusted.
type Mode string

const (
	ModeOff    Mode = "off"    // never consulted
	ModeShadow Mode = "shadow" // decides and records, the default model runs
	ModeOn     Mode = "on"     // decides and applies
)

// Config is the router's part of the agent config.
type Config struct {
	Mode         Mode            // for customer workspaces
	InternalMode Mode            // for the operator's own workspace
	Models       map[Tier]string // tier → model id
	Effort       map[Tier]string // tier → CLI effort
	MaxEffort    string          // effort for #max
	Classifier   bool            // ask a cheap model when the rules are unsure
	ClassifyWith string          // model for that; "" = Models[T0]
	StickyFor    time.Duration   // how long a conversation keeps its tier
}

// Defaults fills what a config left out.
func (c Config) Defaults() Config {
	if c.Mode == "" {
		c.Mode = ModeOn
	}
	if c.InternalMode == "" {
		c.InternalMode = ModeShadow
	}
	models := map[Tier]string{T0: "claude-haiku-5-5", T1: "claude-sonnet-5-5", T2: "claude-opus-5-5"}
	for t, m := range c.Models {
		if m != "" {
			models[t] = m
		}
	}
	c.Models = models
	effort := map[Tier]string{T0: "low", T1: "", T2: "high"}
	for t, e := range c.Effort {
		effort[t] = e
	}
	c.Effort = effort
	if c.MaxEffort == "" {
		c.MaxEffort = "max"
	}
	if c.StickyFor == 0 {
		// The CLI's prompt cache lives an hour; past that a switch costs
		// nothing extra, because the cache is cold anyway.
		c.StickyFor = time.Hour
	}
	return c
}

// Router is safe for concurrent use.
type Router struct {
	cfg      Config
	classify agent.ModelProvider
	mu       sync.Mutex
	sticky   map[string]stuck
	now      func() time.Time
}

type stuck struct {
	tier Tier
	at   time.Time
}

// New builds a router. classifier may be nil (rules only).
func New(cfg Config, classifier agent.ModelProvider) *Router {
	return &Router{cfg: cfg.Defaults(), classify: classifier, sticky: map[string]stuck{}, now: time.Now}
}

// Config is the router's effective configuration.
func (r *Router) Config() Config { return r.cfg }

// Route decides one turn. A nil router decides nothing (the default model).
func (r *Router) Route(ctx context.Context, s Signals) Decision {
	if r == nil {
		return Decision{Applied: false, Reason: "off"}
	}
	mode := r.cfg.Mode
	if s.Internal {
		mode = r.cfg.InternalMode
	}
	if mode == ModeOff {
		return Decision{Reason: "off"}
	}

	rules, reason := r.rules(ctx, s)
	tier := rules

	// Stickiness: inside the cache window a conversation never steps down on
	// its own — that would rewrite its whole context at the new model.
	if s.Session != "" {
		r.mu.Lock()
		prev, ok := r.sticky[s.Session]
		r.mu.Unlock()
		if ok && r.now().Sub(prev.at) < r.cfg.StickyFor && prev.tier.rank() > tier.rank() && s.Keyword == KeyNone {
			tier, reason = prev.tier, "sticky"
		}
	}

	d := Decision{Keyword: s.Keyword, Rules: rules, Cap: s.TurnCap}
	switch s.Keyword {
	case KeyFast:
		tier, reason = T0, "keyword"
	case KeyDeep:
		tier, reason = T2, "keyword"
	case KeyMax:
		tier, reason = T2, "keyword"
		if s.MaxTurnCap > 0 {
			d.Cap = s.MaxTurnCap
		}
	}
	if s.MaxTier.valid() && tier.rank() > s.MaxTier.rank() {
		tier, reason = s.MaxTier, reason+"+plan"
		if s.Keyword == KeyMax {
			d.Cap = s.TurnCap
		}
	}
	d.Tier, d.Reason = tier, reason
	d.Model = r.cfg.Models[tier]
	d.Effort = r.cfg.Effort[tier]
	if s.Keyword == KeyMax && tier == T2 {
		d.Effort = r.cfg.MaxEffort
	}
	d.Label = Label(s.Keyword, tier)
	// A keyword is a person deciding: it applies even where the router only
	// watches (shadow).
	d.Applied = mode == ModeOn || s.Keyword != KeyNone
	if !d.Applied {
		d.Model, d.Effort = "", ""
	}
	if s.Session != "" && d.Applied {
		r.mu.Lock()
		r.sticky[s.Session] = stuck{tier: tier, at: r.now()}
		r.mu.Unlock()
	}
	return d
}

// Forget drops a conversation's stickiness (it was reset or rotated).
func (r *Router) Forget(session string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.sticky, session)
	r.mu.Unlock()
}

// words matches any of the phrases as whole words. Go's \b only knows ASCII
// letters, so "tra" would match inside "trường"; this boundary does not.
func words(phrases ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}])(` + strings.Join(phrases, "|") + `)($|[^\p{L}\p{N}])`)
}

var (
	codeWords = words("code", "bug", "lỗi", "deploy", "build", "refactor", "test", "merge", "commit", "pr",
		"pull request", "api", "endpoint", "migration", "database", "fix", "compile", "stack ?trace", "repo")
	deepWords = words("nghiên cứu", "research", "phân tích", "analy[sz]e", "kiến trúc", "architecture",
		"thiết kế", "design", "kế hoạch", "plan", "so sánh", "compare", "chiến lược", "strategy", "đánh giá",
		"review", "audit", "tối ưu", "optimi[sz]e")
	actionWords = words("làm", "tạo", "viết", "soạn", "sửa", "chạy", "cài", "gửi", "đặt", "tìm", "tra cứu",
		"cập nhật", "thêm", "xoá", "xóa", "dịch", "tóm tắt", "lập", "vẽ", "render", "write", "create", "make",
		"run", "send", "update", "add", "remove", "find", "search", "translate", "summari[sz]e", "draft")
	reworkWords = words("sai rồi", "làm lại", "chưa đúng", "không đúng", "vẫn lỗi", "vẫn sai", "chưa được",
		"wrong", "try again", "redo")
	questionStart = regexp.MustCompile(`(?i)^(ai|cái gì|gì|sao|tại sao|vì sao|khi nào|ở đâu|bao nhiêu|có|là|what|who|when|where|why|how|is|are|do|does|can)([^\p{L}]|$)`)
)

// rules is the deterministic part: kind of turn first, then the text.
func (r *Router) rules(ctx context.Context, s Signals) (Tier, string) {
	switch s.Kind {
	case KindTitle, KindSummary:
		return T0, "kind"
	case KindFlush:
		// A flush resumes the conversation it saves: whatever tier that
		// conversation is on is the cheap one (warm cache); stickiness keeps it.
		return T0, "flush"
	}
	switch s.RoomMode {
	case "nhanh":
		return T0, "room-mode"
	case "ky":
		return T2, "room-mode"
	}
	if s.Goal {
		return T2, "goal"
	}
	if s.Attempt > 1 {
		return T2, "rework"
	}
	text := strings.TrimSpace(s.Text)
	n := utf8.RuneCountInString(text)
	if reworkWords.MatchString(text) {
		if prev := r.stuckTier(s.Session); prev.valid() {
			return up(prev), "escalate"
		}
		return T2, "escalate"
	}
	if s.RepoAttached && codeWords.MatchString(text) {
		return T2, "code"
	}
	if deepWords.MatchString(text) && (n > 80 || s.Kind == KindTask) {
		return T2, "deep"
	}
	if s.Kind == KindSchedule {
		return T1, "schedule"
	}
	if s.Kind == KindTask {
		return T1, "task"
	}
	if n > 1500 || s.HasFiles {
		return T1, "long"
	}
	if n <= 200 && !actionWords.MatchString(text) && (questionStart.MatchString(text) || strings.HasSuffix(text, "?")) {
		return T0, "short-question"
	}
	if n <= 40 && !actionWords.MatchString(text) {
		return T0, "short"
	}
	if actionWords.MatchString(text) && n <= 600 {
		return T1, "action"
	}
	if r.cfg.Classifier && r.classify != nil {
		if t, ok := r.classifyText(ctx, text); ok {
			return t, "classifier"
		}
	}
	return T1, "default"
}

func (r *Router) stuckTier(session string) Tier {
	if session == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.sticky[session]; ok && r.now().Sub(p.at) < r.cfg.StickyFor {
		return p.tier
	}
	return ""
}

const classifyPrompt = `Bạn phân loại một yêu cầu gửi cho trợ lý AI làm việc trong công ty, để chọn mức máy phù hợp.
Trả lời đúng MỘT ký hiệu, không giải thích:
T0 = câu hỏi ngắn, tra cứu nhanh, dịch, tóm tắt ngắn, trả lời ngay được.
T1 = việc thường ngày nhiều bước: soạn văn bản, tra cứu vài nguồn, sửa nhỏ, chạy công cụ.
T2 = việc khó: viết hoặc sửa code nhiều file, nghiên cứu dài, phân tích sâu, lập kế hoạch lớn.`

// classifyText asks the cheap model; ok false on any trouble (the caller
// falls back to T1).
func (r *Router) classifyText(ctx context.Context, text string) (Tier, bool) {
	if utf8.RuneCountInString(text) > 4000 {
		text = string([]rune(text)[:4000])
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	model := r.cfg.ClassifyWith
	if model == "" {
		model = r.cfg.Models[T0]
	}
	ch, err := r.classify.Stream(ctx, agent.StreamParams{
		Model:        model,
		SystemPrompt: classifyPrompt,
		Messages:     []agent.Message{{Role: "user", Content: text}},
		MaxTokens:    8,
	})
	if err != nil {
		return "", false
	}
	var sb strings.Builder
	for ev := range ch {
		switch ev.Type {
		case "text":
			sb.WriteString(ev.Text)
		case "error":
			return "", false
		}
	}
	out := strings.ToUpper(sb.String())
	for _, t := range []Tier{T2, T1, T0} {
		if strings.Contains(out, string(t)) {
			return t, true
		}
	}
	return "", false
}

// Estimate is the credit a turn of a tier is assumed to need before it has
// history: measured BomClaw turns at API prices × the credit rate.
func Estimate(t Tier) float64 {
	switch t {
	case T0:
		return 2
	case T1:
		return 35
	}
	return 50
}
