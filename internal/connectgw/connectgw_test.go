package connectgw

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/vault"
)

type fixture struct {
	db          *coord.DB
	g           *Gateway
	acme, other string
	an, binh    string
	room        string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	v, err := vault.Beside(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", Email: "an@acme.vn", PasswordHash: "x"})
	binh, _ := db.CreateAccount(coord.NewAccount{Username: "binh", Email: "binh@acme.vn", PasswordHash: "x"})
	acme, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := db.CreateWorkspace("Other", "", binh.ID)
	_ = db.AddWorkspaceMember(acme.ID, coord.MemberUser, binh.ID, coord.RoleMember)
	_ = db.SetWorkspacePlan(acme.ID, coord.PlanPro, time.Time{}, "", "t")
	room, err := db.CreateChannelIn(acme.ID, "shop", coord.ChannelPublic, "", an.ID, []coord.Member{{Kind: coord.MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}
	ops := map[string]string{"RESEND_API_KEY": "re_operator"}
	g := New(db, v, func(k string) string { return ops[k] }, filepath.Join(dir, "ws"))
	g.client = http.DefaultClient // tests talk to loopback fakes
	return &fixture{db: db, g: g, acme: acme.ID, other: other.ID, an: an.ID, binh: binh.ID, room: room.ID}
}

func (f *fixture) connect(t *testing.T, ws, connector, kind, owner, share string, vals map[string]string) *coord.Connection {
	t.Helper()
	c, err := f.db.CreateConnection(coord.Connection{WorkspaceID: ws, Connector: connector, Kind: kind, Owner: owner, Share: share, CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.g.Vault.Put(c.ID, vals); err != nil {
		t.Fatal(err)
	}
	return c
}

func call(g *Gateway, s coord.Scope, method, path string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://gw/connect/"+path, body)
	w := httptest.NewRecorder()
	p, _, _ := strings.Cut(path, "?")
	g.Serve(w, r, s, p)
	return w
}

func TestForwardInjectsTheKeyAndHonoursScope(t *testing.T) {
	f := setup(t)
	var gotAuth, gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path+"?"+r.URL.RawQuery
		w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	old := apis["stripe"]
	apis["stripe"] = apiSpec{base: up.URL, inject: bearer("STRIPE_SECRET_KEY")}
	defer func() { apis["stripe"] = old }()

	f.connect(t, f.acme, "stripe", coord.ConnWorkspace, f.an, coord.ShareWorkspace, map[string]string{"STRIPE_SECRET_KEY": "sk_live_ACME"})
	acmeTurn := coord.Scope{Workspace: f.acme, Channel: f.room, Requester: f.binh, Via: "turn"}
	w := call(f.g, acmeTurn, "GET", "stripe/v1/customers?limit=1", nil)
	if w.Code != 200 || gotAuth != "Bearer sk_live_ACME" || gotPath != "/v1/customers?limit=1" {
		t.Fatalf("forward: %d auth %q path %q", w.Code, gotAuth, gotPath)
	}
	if strings.Contains(w.Body.String(), "sk_live") {
		t.Fatal("the key came back in the response")
	}
	// Another workspace cannot use Acme's Stripe.
	if w := call(f.g, coord.Scope{Workspace: f.other, Requester: f.binh, Via: "turn"}, "GET", "stripe/v1/customers", nil); w.Code != http.StatusForbidden {
		t.Fatalf("other workspace: %d", w.Code)
	}
}

func TestPersonalConnectionOnlyForItsOwner(t *testing.T) {
	f := setup(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer up.Close()
	old := apis["github"]
	apis["github"] = apiSpec{base: up.URL, inject: bearer("GITHUB_TOKEN")}
	defer func() { apis["github"] = old }()
	// An's own GitHub, even "shared with the workspace".
	f.connect(t, f.acme, "github", coord.ConnPersonal, f.an, coord.ShareWorkspace, map[string]string{"GITHUB_TOKEN": "ghp_AN"})
	if w := call(f.g, coord.Scope{Workspace: f.acme, Requester: f.an, Via: "turn"}, "GET", "github/user", nil); w.Code != 200 {
		t.Fatalf("owner: %d", w.Code)
	}
	for _, s := range []coord.Scope{
		{Workspace: f.acme, Requester: f.binh, Via: "turn"}, // another member
		{Workspace: f.acme, Via: "turn"},                    // a schedule, nobody asked
		{Workspace: f.acme, Requester: f.an, Via: "app"},    // a published app
	} {
		if w := call(f.g, s, "GET", "github/user", nil); w.Code != http.StatusForbidden {
			t.Errorf("%+v: %d, want 403", s, w.Code)
		}
	}
}

func TestManagedEmailCapsChargesAndUsesTheWorkspace(t *testing.T) {
	f := setup(t)
	var sent map[string]any
	var auth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.Write([]byte(`{"id":"em_1"}`))
	}))
	defer up.Close()
	resendAPI = up.URL
	defer func() { resendAPI = "https://api.resend.com" }()

	s := coord.Scope{Workspace: f.acme, Channel: f.room, Requester: f.an, Via: "turn"}
	body := `{"to":["khach@example.com","b@example.com"],"subject":"Xin chào","text":"hi"}`
	w := call(f.g, s, "POST", "email/send", strings.NewReader(body))
	if w.Code != 200 || auth != "Bearer re_operator" {
		t.Fatalf("send: %d %s auth %q", w.Code, w.Body.String(), auth)
	}
	if sent["from"] != "Acme <no-reply@mail.bomclaw.org>" || sent["reply_to"] != "an@acme.vn" {
		t.Fatalf("from/reply-to: %v", sent)
	}
	b, _ := f.db.CreditBalanceOf(f.acme)
	if b.SpentThisMonth < 0.19 || b.SpentThisMonth > 0.21 {
		t.Fatalf("charged %.2f, want 0.2", b.SpentThisMonth)
	}
	// A verified domain of its own is used.
	_ = f.db.SaveEmailDomain(coord.EmailDomain{WorkspaceID: f.acme, Domain: "acme.vn", Status: "verified", VerifiedAt: time.Now()})
	call(f.g, s, "POST", "email/send", strings.NewReader(`{"to":"x@example.com","subject":"s","text":"t"}`))
	if sent["from"] != "Acme <no-reply@acme.vn>" {
		t.Fatalf("own domain: %v", sent["from"])
	}
	// The daily cap.
	big := `{"to":[` + strings.TrimSuffix(strings.Repeat(`"a@example.com",`, 50), ",") + `],"subject":"s","text":"t"}`
	for i := 0; i < 5; i++ {
		call(f.g, s, "POST", "email/send", strings.NewReader(big))
	}
	if w := call(f.g, s, "POST", "email/send", strings.NewReader(big)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("past the cap: %d", w.Code)
	}
}

func TestStorageIsPerWorkspaceAndSafe(t *testing.T) {
	f := setup(t)
	s := coord.Scope{Workspace: f.acme, Via: "turn"}
	if w := call(f.g, s, "PUT", "storage/docs/a.txt", bytes.NewBufferString("xin chao")); w.Code != http.StatusCreated {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	if w := call(f.g, s, "GET", "storage/docs/a.txt", nil); w.Body.String() != "xin chao" {
		t.Fatalf("get: %q", w.Body.String())
	}
	if w := call(f.g, coord.Scope{Workspace: f.other, Via: "turn"}, "GET", "storage/docs/a.txt", nil); w.Code != http.StatusNotFound {
		t.Fatalf("other workspace read: %d", w.Code)
	}
	if w := call(f.g, s, "GET", "storage/../../coord.db", nil); w.Code == 200 {
		t.Fatal("path traversal read something")
	}
	if w := call(f.g, s, "GET", "storage/", nil); !strings.Contains(w.Body.String(), "docs/a.txt") {
		t.Fatalf("list: %s", w.Body.String())
	}
}

// An agent writes its workspace's storage folder from inside its sandbox, so
// it can plant links there; the gateway serves that folder from outside the
// sandbox. A link must never lead it to a file of the operator or of another
// workspace (docs/design/byo-agents.md, C1).
func TestStorageDoesNotFollowLinksOut(t *testing.T) {
	f := setup(t)
	s := coord.Scope{Workspace: f.acme, Via: "turn"}
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "coord.db")
	if err := os.WriteFile(secret, []byte("every workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Another workspace's object, reachable by name from acme's tree.
	if w := call(f.g, coord.Scope{Workspace: f.other, Via: "turn"}, "PUT", "storage/b.txt", bytes.NewBufferString("other's")); w.Code != http.StatusCreated {
		t.Fatalf("put other: %d", w.Code)
	}
	store := filepath.Join(f.g.StorageRoot, f.acme, "storage")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"file":  secret,
		"dir":   secretDir,
		"other": filepath.Join(f.g.StorageRoot, f.other, "storage", "b.txt"),
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(store, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"file", "dir/coord.db", "other"} {
		if w := call(f.g, s, "GET", "storage/"+key, nil); w.Code == http.StatusOK {
			t.Errorf("GET %s followed a link out: %q", key, w.Body.String())
		}
	}
	// A write through the link must not land on the target.
	call(f.g, s, "PUT", "storage/dir/coord.db", bytes.NewBufferString("overwritten"))
	if b, _ := os.ReadFile(secret); string(b) != "every workspace" {
		t.Fatalf("PUT through a link overwrote %s: %q", secret, b)
	}
	call(f.g, s, "DELETE", "storage/dir/coord.db", nil)
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("DELETE through a link removed %s", secret)
	}
	// The whole storage folder swapped for a link: nothing behind it.
	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDir, store); err != nil {
		t.Fatal(err)
	}
	if w := call(f.g, s, "GET", "storage/coord.db", nil); w.Code == http.StatusOK {
		t.Errorf("storage/ as a link served %q", w.Body.String())
	}
	if w := call(f.g, s, "GET", "storage/", nil); strings.Contains(w.Body.String(), "coord.db") {
		t.Errorf("storage/ as a link listed %s", w.Body.String())
	}
	if n := f.g.StorageUsed(f.acme); n != 0 {
		t.Errorf("usage counted the link's target: %d", n)
	}
}

func TestReadRefusesPrivateAddresses(t *testing.T) {
	f := setup(t)
	f.g.client = New(f.db, f.g.Vault, f.g.Operator, "").client // the real, guarded client
	s := coord.Scope{Workspace: f.acme, Via: "turn"}
	for _, u := range []string{"http://127.0.0.1:18789/", "http://169.254.169.254/latest/meta-data", "http://localhost/"} {
		if w := call(f.g, s, "GET", "read?url="+u, nil); w.Code != http.StatusBadGateway {
			t.Errorf("%s: %d %s", u, w.Code, w.Body.String())
		}
	}
}

func TestBindingsAndNamesPickTheConnection(t *testing.T) {
	f := setup(t)
	var gotAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Write([]byte(`{}`))
	}))
	defer up.Close()
	old := apis["stripe"]
	apis["stripe"] = apiSpec{base: up.URL, inject: bearer("STRIPE_SECRET_KEY")}
	defer func() { apis["stripe"] = old }()

	live := f.connect(t, f.acme, "stripe", coord.ConnWorkspace, f.an, coord.ShareWorkspace, map[string]string{"STRIPE_SECRET_KEY": "sk_live_A"})
	test := f.connect(t, f.acme, "stripe", coord.ConnWorkspace, f.an, coord.ShareWorkspace, map[string]string{"STRIPE_SECRET_KEY": "sk_test_A"})
	_ = f.db.RenameConnection(test.ID, "stripe-test")
	if _, err := f.db.BindConnection(f.room, coord.EnvPreview, test.ID, f.an, "agent"); err != nil {
		t.Fatal(err)
	}
	turn := coord.Scope{Workspace: f.acme, Channel: f.room, Via: "turn", Env: coord.EnvPreview}
	if w := call(f.g, turn, "GET", "stripe/v1/x", nil); w.Code != 200 || gotAuth != "Bearer sk_test_A" {
		t.Fatalf("preview binding: %d %q", w.Code, gotAuth)
	}
	app := coord.Scope{Workspace: f.acme, Channel: f.room, Via: "app", Env: coord.EnvProd}
	if w := call(f.g, app, "GET", "stripe/v1/x", nil); w.Code != 200 || gotAuth != "Bearer sk_live_A" {
		t.Fatalf("prod falls to the default (%s): %d %q", live.Name, w.Code, gotAuth)
	}
	for _, p := range []string{"stripe-test/v1/x", "c/stripe-test/v1/x"} {
		gotAuth = ""
		if w := call(f.g, app, "GET", p, nil); w.Code != 200 || gotAuth != "Bearer sk_test_A" {
			t.Fatalf("%s: %d %q", p, w.Code, gotAuth)
		}
	}
	if w := call(f.g, app, "GET", "nope-thing/v1/x", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown ref: %d", w.Code)
	}
	if w := call(f.g, coord.Scope{Workspace: f.other, Via: "turn"}, "GET", "stripe-test/v1/x", nil); w.Code == 200 {
		t.Fatal("another workspace reached a connection by name")
	}
}

func TestForwardRateLimit(t *testing.T) {
	g := &Gateway{}
	for i := 0; i < forwardPerMinute; i++ {
		if !g.allow("w/c") {
			t.Fatalf("refused at %d", i)
		}
	}
	if g.allow("w/c") {
		t.Fatal("no limit")
	}
	if !g.allow("w/other") {
		t.Fatal("the limit is per connection")
	}
}

func TestWorkspaceOwnGoogleClient(t *testing.T) {
	f := setup(t)
	ops := map[string]string{"GOOGLE_CLIENT_ID": "bomclaw.apps", "GOOGLE_CLIENT_SECRET": "bc-secret"}
	f.g.Operator = func(k string) string { return ops[k] }
	if id, _, conn := f.g.GoogleClient(f.acme); id != "bomclaw.apps" || conn != "" {
		t.Fatalf("default client: %q %q", id, conn)
	}
	own := f.connect(t, f.acme, GoogleOAuthConnector, coord.ConnWorkspace, f.an, coord.SharePrivate,
		map[string]string{"GOOGLE_CLIENT_ID": "acme.apps", "GOOGLE_CLIENT_SECRET": "acme-secret"})
	id, secret, conn := f.g.GoogleClient(f.acme)
	if id != "acme.apps" || secret != "acme-secret" || conn != own.ID {
		t.Fatalf("own client: %q %q %q", id, secret, conn)
	}
	// Another workspace still signs in with BomClaw's.
	if id, _, _ := f.g.GoogleClient(f.other); id != "bomclaw.apps" {
		t.Fatalf("other workspace: %q", id)
	}
	// A Google connection refreshes with the client that issued it.
	if id, _ := f.g.clientOf(map[string]string{OAuthClientKey: own.ID}); id != "acme.apps" {
		t.Fatalf("issued by own client: %q", id)
	}
	if id, _ := f.g.clientOf(map[string]string{}); id != "bomclaw.apps" {
		t.Fatalf("issued by BomClaw's: %q", id)
	}
	// A disabled own client falls back to BomClaw's for new sign-ins.
	_ = f.db.SetConnectionStatus(own.ID, "suspended")
	if _, _, conn := f.g.GoogleClient(f.acme); conn != "" {
		t.Fatal("a disabled client was used")
	}
}
