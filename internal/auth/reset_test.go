package auth

import (
	"encoding/json"
	"net/http"
	"net/smtp"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/mailer"
)

type inbox struct {
	mu   sync.Mutex
	msgs []string
}

func (b *inbox) last(t *testing.T) string {
	t.Helper()
	for i := 0; i < 100; i++ {
		b.mu.Lock()
		n := len(b.msgs)
		b.mu.Unlock()
		if n > 0 {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.msgs[n-1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no email arrived")
	return ""
}

func mailManager(t *testing.T) (*Manager, *coord.DB, *http.ServeMux, *inbox) {
	t.Helper()
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	box := &inbox{}
	ml := mailer.NewWithSender(mailer.Config{Host: "smtp.test", From: "bot@test"},
		func(addr string, a smtp.Auth, from string, to []string, msg []byte) error {
			box.mu.Lock()
			box.msgs = append(box.msgs, "TO:"+to[0]+"\n"+string(msg))
			box.mu.Unlock()
			return nil
		})
	m := NewManager(Config{Enabled: true, SessionTTL: time.Hour, BaseURL: "https://bot.example.org", Mailer: ml}, nil)
	m.UseCoord(db)
	mux := http.NewServeMux()
	m.Routes(mux)
	return m, db, mux, box
}

var linkRe = regexp.MustCompile(`https://bot\.example\.org/app/(reset|invite)/([A-Za-z0-9_-]+)`)

func TestForgotPasswordEmailsAWorkingLink(t *testing.T) {
	_, _, mux, box := mailManager(t)
	call(t, mux, "POST", "/api/signup", `{"username":"ngoc","email":"ngoc@acme.vn","password":"secret123"}`, nil)

	w, _ := call(t, mux, "GET", "/api/auth/config", "", nil)
	if !strings.Contains(w.Body.String(), `"reset_by_email":true`) {
		t.Fatalf("config = %s", w.Body.String())
	}
	// Unknown account: same answer, no email.
	w, _ = call(t, mux, "POST", "/api/password/forgot", `{"login":"nobody@x.vn"}`, nil)
	if w.Code != 200 {
		t.Fatalf("forgot unknown = %d", w.Code)
	}
	w, _ = call(t, mux, "POST", "/api/password/forgot", `{"login":"ngoc@acme.vn"}`, nil)
	if w.Code != 200 {
		t.Fatalf("forgot = %d", w.Code)
	}
	msg := box.last(t)
	if !strings.HasPrefix(msg, "TO:ngoc@acme.vn") {
		t.Fatalf("mail to wrong person: %.80s", msg)
	}
	m := linkRe.FindStringSubmatch(msg)
	if m == nil || m[1] != "reset" {
		t.Fatalf("no reset link in %s", msg)
	}
	w, cookie := call(t, mux, "POST", "/api/password/reset", `{"token":"`+m[2]+`","new":"brandnew99"}`, nil)
	if w.Code != 200 || cookie == nil {
		t.Fatalf("reset = %d %s", w.Code, w.Body.String())
	}
	w, _ = call(t, mux, "POST", "/api/password/reset", `{"token":"`+m[2]+`","new":"another99"}`, nil)
	if w.Code != 400 {
		t.Errorf("reused reset link = %d", w.Code)
	}
	w, _ = call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"brandnew99"}`, nil)
	if w.Code != 200 {
		t.Errorf("login with reset password = %d", w.Code)
	}
}

func TestEmailInviteCarriesAJoinableLink(t *testing.T) {
	m, db, mux, box := mailManager(t)
	call(t, mux, "POST", "/api/signup", `{"username":"ngoc","password":"secret123"}`, nil)
	inv, token, err := db.CreateInvite(coord.DefaultWorkspaceID, coord.OwnerUserID, "an@acme.vn", coord.RoleMember, time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.EmailInvite(inv.Email, "Acme", "Ngọc", token); err != nil {
		t.Fatal(err)
	}
	msg := box.last(t)
	l := linkRe.FindStringSubmatch(msg)
	if !strings.HasPrefix(msg, "TO:an@acme.vn") || l == nil || l[1] != "invite" || l[2] != token {
		t.Fatalf("invite mail = %s", msg)
	}
	w, _ := call(t, mux, "POST", "/api/signup", `{"username":"an","email":"an@acme.vn","password":"secret123","invite":"`+l[2]+`"}`, nil)
	if w.Code != 200 {
		t.Fatalf("join from emailed link = %d %s", w.Code, w.Body.String())
	}
	var me MeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &me)
	if me.Account.WorkspaceID != coord.DefaultWorkspaceID {
		t.Errorf("joined %s", me.Account.WorkspaceID)
	}
}

func TestNoMailNoEmailClaims(t *testing.T) {
	m, _, mux := coordManager(t, SignupInvite)
	if m.CanEmail() {
		t.Fatal("CanEmail without a mailer")
	}
	w, _ := call(t, mux, "POST", "/api/password/forgot", `{"login":"x"}`, nil)
	if !strings.Contains(w.Body.String(), `"emailed":false`) {
		t.Errorf("forgot without mail = %s", w.Body.String())
	}
	if err := m.EmailInvite("a@b.c", "W", "X", "t"); err == nil {
		t.Error("EmailInvite without mail succeeded")
	}
}
