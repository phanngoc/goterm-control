package connectgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// BomClaw's own connectors: on BomClaw's accounts, on for every workspace by
// plan, charged in credit (decided 2026-12-05: email, web search, web read,
// storage at launch).

// Prices, in credits. 1 credit = 1.000đ at sale.
const (
	EmailCredits     = 0.1  // per email sent
	SearchCredits    = 0.2  // per search (provider ≈ $0.005 × 26.300 × 1,6)
	ReadCredits      = 0.05 // per page read
	StorageGBMonth   = 1.0  // per GB kept for a month, charged daily
	maxEmailsPerCall = 50
	maxStoreObject   = 100 << 20
)

type managedFn func(g *Gateway, w http.ResponseWriter, r *http.Request, s coord.Scope, rest string)

var managed = map[string]managedFn{
	"email":   (*Gateway).email,
	"search":  (*Gateway).search,
	"read":    (*Gateway).read,
	"storage": (*Gateway).storage,
}

// Managed lists BomClaw's own connectors.
func Managed() []string { return []string{"email", "search", "read", "storage"} }

// pay checks the workspace can pay credits, for a managed call.
func (g *Gateway) pay(w http.ResponseWriter, s coord.Scope, credits float64) bool {
	if err := g.DB.CheckCredits(s.Workspace, credits); err != nil {
		jsonError(w, http.StatusPaymentRequired, err.Error())
		return false
	}
	return true
}

func (g *Gateway) charge(s coord.Scope, credits float64, note string) {
	if err := g.DB.Charge(s.Workspace, coord.CreditConnector, credits, 0, s.Channel, s.Requester, note); err != nil {
		log.Printf("connectgw: charge %s: %v", s.Workspace, err)
	}
}

// --- email ---

type emailReq struct {
	To       any    `json:"to"`
	Subject  string `json:"subject"`
	HTML     string `json:"html"`
	Text     string `json:"text"`
	FromName string `json:"from_name"`
	ReplyTo  string `json:"reply_to"`
}

func recipients(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// email: POST /connect/email/send. From no-reply@<the workspace's verified
// domain>, or the shared sending domain with the workspace as the name;
// replies go to the workspace's owner unless reply_to says otherwise.
func (g *Gateway) email(w http.ResponseWriter, r *http.Request, s coord.Scope, rest string) {
	if r.Method != http.MethodPost || strings.Trim(rest, "/") != "send" {
		jsonError(w, http.StatusNotFound, `email: POST /connect/email/send {"to", "subject", "html" | "text", "from_name"?, "reply_to"?}`)
		return
	}
	key := g.Operator("RESEND_API_KEY")
	if key == "" {
		jsonError(w, http.StatusServiceUnavailable, "email is not set up on this BomClaw yet")
		return
	}
	var req emailReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "body must be JSON")
		return
	}
	to := recipients(req.To)
	if len(to) == 0 || len(to) > maxEmailsPerCall || strings.TrimSpace(req.Subject) == "" || (req.HTML == "" && req.Text == "") {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("need 1–%d recipients, a subject and html or text", maxEmailsPerCall))
		return
	}
	for _, a := range to {
		if _, err := mail.ParseAddress(a); err != nil {
			jsonError(w, http.StatusBadRequest, "not an email address: "+a)
			return
		}
	}
	plan, err := g.DB.WorkspacePlan(s.Workspace)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if plan.EmailPerDay != coord.Unlimited {
		sent, _ := g.DB.ConnectorCallsToday(s.Workspace, "email")
		if sent+len(to) > plan.EmailPerDay {
			jsonError(w, http.StatusTooManyRequests, fmt.Sprintf("gói %s gửi tối đa %d email mỗi ngày (hôm nay đã gửi %d)", plan.Name, plan.EmailPerDay, sent))
			return
		}
	}
	cost := EmailCredits * float64(len(to))
	if !g.pay(w, s, cost) {
		return
	}
	wsName := s.Workspace
	if info, err := g.DB.WorkspaceByID(s.Workspace); err == nil && info.Name != "" {
		wsName = info.Name
	}
	name := strings.TrimSpace(req.FromName)
	if name == "" {
		name = wsName
	}
	domain := g.DB.VerifiedEmailDomain(s.Workspace)
	if domain == "" {
		domain = g.SenderDomain
	}
	replyTo := strings.TrimSpace(req.ReplyTo)
	if replyTo == "" {
		replyTo = g.ownerEmail(s.Workspace)
	}
	payload := map[string]any{
		"from":    fmt.Sprintf("%s <no-reply@%s>", strings.NewReplacer("<", "", ">", "", "\"", "").Replace(name), domain),
		"to":      to,
		"subject": req.Subject,
	}
	if req.HTML != "" {
		payload["html"] = req.HTML
	}
	if req.Text != "" {
		payload["text"] = req.Text
	}
	if replyTo != "" {
		payload["reply_to"] = replyTo
	}
	b, _ := json.Marshal(payload)
	out, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, resendAPI+"/emails", bytes.NewReader(b))
	out.Header.Set("Authorization", "Bearer "+key)
	out.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(out)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "email provider unreachable")
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 == 2 {
		g.charge(s, cost, fmt.Sprintf("email × %d", len(to)))
		for range to {
			g.log("", s, "email", "POST", "api.resend.com", "/emails", resp.StatusCode, 0, EmailCredits)
		}
	} else {
		g.log("", s, "email", "POST", "api.resend.com", "/emails", resp.StatusCode, 0, 0)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

var resendAPI = "https://api.resend.com"

func (g *Gateway) ownerEmail(ws string) string {
	ms, err := g.DB.WorkspaceMembers(ws)
	if err != nil {
		return ""
	}
	for _, m := range ms {
		if m.Kind == coord.MemberUser && m.Role == coord.RoleOwner && m.Email != "" {
			return m.Email
		}
	}
	return ""
}

var domainRE = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// AddEmailDomain registers a workspace's own sending domain with the email
// provider and records the DNS records the workspace must add.
func (g *Gateway) AddEmailDomain(ctx context.Context, ws, domain string) (*coord.EmailDomain, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !domainRE.MatchString(domain) || strings.HasSuffix(domain, "bomclaw.org") {
		return nil, fmt.Errorf("%q is not a domain you can send from", domain)
	}
	key := g.Operator("RESEND_API_KEY")
	if key == "" {
		return nil, errors.New("email is not set up on this BomClaw yet")
	}
	var res struct {
		ID      string            `json:"id"`
		Status  string            `json:"status"`
		Records []json.RawMessage `json:"records"`
		Message string            `json:"message"`
	}
	code, err := g.resend(ctx, key, http.MethodPost, "/domains", map[string]any{"name": domain}, &res)
	if err != nil {
		return nil, err
	}
	if code/100 != 2 {
		return nil, fmt.Errorf("email provider: %s", res.Message)
	}
	d := coord.EmailDomain{WorkspaceID: ws, Domain: domain, ProviderID: res.ID, Records: res.Records, Status: "pending"}
	if err := g.DB.SaveEmailDomain(d); err != nil {
		return nil, err
	}
	return &d, nil
}

// CheckEmailDomain asks the provider to verify a domain and records the
// answer.
func (g *Gateway) CheckEmailDomain(ctx context.Context, ws, domain string) (*coord.EmailDomain, error) {
	key := g.Operator("RESEND_API_KEY")
	if key == "" {
		return nil, errors.New("email is not set up on this BomClaw yet")
	}
	ds, err := g.DB.EmailDomains(ws)
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		if d.Domain != strings.ToLower(domain) {
			continue
		}
		_, _ = g.resend(ctx, key, http.MethodPost, "/domains/"+d.ProviderID+"/verify", nil, nil)
		var res struct {
			Status  string            `json:"status"`
			Records []json.RawMessage `json:"records"`
		}
		if _, err := g.resend(ctx, key, http.MethodGet, "/domains/"+d.ProviderID, nil, &res); err != nil {
			return nil, err
		}
		d.Records = res.Records
		if res.Status == "verified" {
			d.Status, d.VerifiedAt = "verified", time.Now()
		} else if res.Status != "" {
			d.Status = res.Status
		}
		if err := g.DB.SaveEmailDomain(d); err != nil {
			return nil, err
		}
		return &d, nil
	}
	return nil, coord.ErrNotFound
}

func (g *Gateway) resend(ctx context.Context, key, method, path string, body any, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, resendAPI+path, rd)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	}
	return resp.StatusCode, nil
}

// --- web search ---

var braveAPI = "https://api.search.brave.com/res/v1/web/search"

// search: GET /connect/search?q=…&count=…
func (g *Gateway) search(w http.ResponseWriter, r *http.Request, s coord.Scope, rest string) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		jsonError(w, http.StatusBadRequest, "search: GET /connect/search?q=…&count=10")
		return
	}
	key := g.Operator("BRAVE_SEARCH_API_KEY")
	if key == "" {
		jsonError(w, http.StatusServiceUnavailable, "web search is not set up on this BomClaw yet")
		return
	}
	if !g.pay(w, s, SearchCredits) {
		return
	}
	count := r.URL.Query().Get("count")
	if count == "" {
		count = "10"
	}
	u := braveAPI + "?" + url.Values{"q": {q}, "count": {count}}.Encode()
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	req.Header.Set("X-Subscription-Token", key)
	req.Header.Set("Accept", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "search provider unreachable")
		return
	}
	defer resp.Body.Close()
	var raw struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw)
	if resp.StatusCode/100 != 2 {
		g.log("", s, "search", "GET", "api.search.brave.com", "/web/search", resp.StatusCode, 0, 0)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("search provider answered %d", resp.StatusCode))
		return
	}
	g.charge(s, SearchCredits, "search")
	g.log("", s, "search", "GET", "api.search.brave.com", "/web/search", resp.StatusCode, 0, SearchCredits)
	hits := []map[string]string{}
	for _, h := range raw.Web.Results {
		hits = append(hits, map[string]string{"title": h.Title, "url": h.URL, "snippet": stripTags(h.Description)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"query": q, "results": hits})
}

// --- web read ---

var (
	scriptRE = regexp.MustCompile(`(?is)<(script|style|noscript|svg)[^>]*>.*?</(script|style|noscript|svg)>`)
	tagRE    = regexp.MustCompile(`(?s)<[^>]+>`)
	spaceRE  = regexp.MustCompile(`[ \t]+`)
	blankRE  = regexp.MustCompile(`\n\s*\n+`)
	titleRE  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

func stripTags(s string) string {
	s = scriptRE.ReplaceAllString(s, " ")
	s = regexp.MustCompile(`(?i)<(br|/p|/div|/h[1-6]|/li|/tr)[^>]*>`).ReplaceAllString(s, "\n")
	s = tagRE.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = spaceRE.ReplaceAllString(s, " ")
	return strings.TrimSpace(blankRE.ReplaceAllString(s, "\n\n"))
}

// read: GET /connect/read?url=… — a public page as text. Fetched from the
// host, so private and metadata addresses are refused (safeDial).
func (g *Gateway) read(w http.ResponseWriter, r *http.Request, s coord.Scope, rest string) {
	raw := strings.TrimSpace(r.URL.Query().Get("url"))
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		jsonError(w, http.StatusBadRequest, "read: GET /connect/read?url=https://…")
		return
	}
	if !g.pay(w, s, ReadCredits) {
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	req.Header.Set("User-Agent", "BomClawReader/1.0 (+https://bot.bomclaw.org)")
	resp, err := g.client.Do(req)
	if err != nil {
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
	g.charge(s, ReadCredits, "read "+u.Host)
	g.log("", s, "read", "GET", u.Host, u.Path, resp.StatusCode, int64(len(body)), ReadCredits)
	title := ""
	if m := titleRE.FindSubmatch(body); m != nil {
		title = strings.TrimSpace(html.UnescapeString(string(m[1])))
	}
	text := string(body)
	if strings.Contains(resp.Header.Get("Content-Type"), "html") {
		text = stripTags(text)
	}
	if len([]rune(text)) > 100_000 {
		text = string([]rune(text)[:100_000])
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"url": u.String(), "status": resp.StatusCode, "title": title, "text": text})
}

// --- storage ---

var keyRE = regexp.MustCompile(`^[A-Za-z0-9._\-][A-Za-z0-9._\-/]{0,400}$`)

func (g *Gateway) storeDir(ws string) string { return filepath.Join(g.StorageRoot, ws, "storage") }

// StorageUsed is a workspace's managed storage in bytes.
func (g *Gateway) StorageUsed(ws string) int64 {
	var n int64
	_ = filepath.WalkDir(g.storeDir(ws), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// storage: /connect/storage/<key> — PUT uploads, GET downloads (or lists
// under a prefix ending in /), DELETE removes. Per-workspace folder, plan
// quota, charged per GB-month (StorageBillingLoop).
func (g *Gateway) storage(w http.ResponseWriter, r *http.Request, s coord.Scope, rest string) {
	if g.StorageRoot == "" {
		jsonError(w, http.StatusServiceUnavailable, "storage is not set up on this BomClaw yet")
		return
	}
	key := strings.TrimPrefix(rest, "/")
	dir := g.storeDir(s.Workspace)
	if key == "" || strings.HasSuffix(key, "/") {
		g.storageList(w, dir, key)
		return
	}
	if !keyRE.MatchString(key) || strings.Contains(key, "..") {
		jsonError(w, http.StatusBadRequest, "keys use letters, digits, . _ - and /")
		return
	}
	path := filepath.Join(dir, filepath.FromSlash(key))
	switch r.Method {
	case http.MethodGet:
		f, err := os.Open(path)
		if err != nil {
			jsonError(w, http.StatusNotFound, "no such object")
			return
		}
		defer f.Close()
		fi, _ := f.Stat()
		http.ServeContent(w, r, filepath.Base(path), fi.ModTime(), f)
		g.log("", s, "storage", "GET", "storage", "/"+key, 200, fi.Size(), 0)
	case http.MethodPut:
		plan, _ := g.DB.WorkspacePlan(s.Workspace)
		limit := int64(plan.StorageGB) << 30
		if plan.StorageGB != coord.Unlimited && g.StorageUsed(s.Workspace)+r.ContentLength > limit {
			jsonError(w, http.StatusInsufficientStorage, fmt.Sprintf("gói %s lưu tối đa %d GB", plan.Name, plan.StorageGB))
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		tmp := path + ".part"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		n, err := io.Copy(f, io.LimitReader(r.Body, maxStoreObject+1))
		f.Close()
		if err != nil || n > maxStoreObject {
			os.Remove(tmp)
			jsonError(w, http.StatusRequestEntityTooLarge, "objects are at most 100 MB")
			return
		}
		if err := os.Rename(tmp, path); err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		g.log("", s, "storage", "PUT", "storage", "/"+key, 201, n, 0)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "bytes": n})
	case http.MethodDelete:
		if err := os.Remove(path); err != nil {
			jsonError(w, http.StatusNotFound, "no such object")
			return
		}
		g.log("", s, "storage", "DELETE", "storage", "/"+key, 204, 0, 0)
		w.WriteHeader(http.StatusNoContent)
	default:
		jsonError(w, http.StatusMethodNotAllowed, "GET, PUT or DELETE")
	}
}

func (g *Gateway) storageList(w http.ResponseWriter, dir, prefix string) {
	type obj struct {
		Key   string    `json:"key"`
		Bytes int64     `json:"bytes"`
		At    time.Time `json:"modified"`
	}
	out := []obj{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".part") {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, prefix) && len(out) < 1000 {
			if fi, err := d.Info(); err == nil {
				out = append(out, obj{Key: rel, Bytes: fi.Size(), At: fi.ModTime()})
			}
		}
		return nil
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"objects": out})
}

// StorageBillingLoop charges every workspace's stored bytes once a day, as a
// thirtieth of the GB-month price.
func (g *Gateway) StorageBillingLoop(ctx context.Context) {
	tick := time.NewTicker(24 * time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		entries, err := os.ReadDir(g.StorageRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			gb := float64(g.StorageUsed(e.Name())) / (1 << 30)
			if gb < 0.01 {
				continue
			}
			if err := g.DB.Charge(e.Name(), coord.CreditConnector, gb*StorageGBMonth/30, 0, "", "", fmt.Sprintf("storage %.2f GB · 1 day", gb)); err != nil {
				log.Printf("connectgw: storage charge %s: %v", e.Name(), err)
			}
		}
	}
}
