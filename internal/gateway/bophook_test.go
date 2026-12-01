package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/bop"
)

func TestBOPHookOverHTTP(t *testing.T) {
	s, err := bop.Open(filepath.Join(t.TempDir(), "bop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	admin := bop.Actor{Workspace: "acme", Kind: "user", ID: "an", Role: "owner"}
	if _, err := s.DefineObject(admin, bop.ObjectSpec{Slug: "lead", Singular: "Lead", Plural: "Leads", TitleAttr: "name",
		Attributes: []bop.Attribute{{Slug: "name", Type: bop.TypeText, Required: true}, {Slug: "email", Type: bop.TypeEmail},
			{Slug: "budget", Type: bop.TypeCurrency}}}); err != nil {
		t.Fatal(err)
	}
	h, err := s.DefineHook(admin, bop.HookSpec{Slug: "site", Object: "lead", UpsertBy: "email"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(BOPHookHandler(Deps{BOP: s}))
	defer srv.Close()
	u := srv.URL + BOPHookPrefix + h.ID

	post := func(ct, body string, hdr map[string]string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(body))
		req.Header.Set("Content-Type", ct)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		json.NewDecoder(res.Body).Decode(&m)
		return res.StatusCode, m
	}

	if code, _ := post("application/json", `{"name":"A"}`, map[string]string{"X-Bop-Secret": "nope"}); code != 404 {
		t.Errorf("wrong secret = %d, want 404", code)
	}
	code, m := post("application/json", `{"name":"Lan","email":"lan@x.vn","budget":"15.000.000"}`, map[string]string{"X-Bop-Secret": h.Secret})
	if code != 201 || m["created"] != true {
		t.Fatalf("json create = %d %v", code, m)
	}
	// An HTML form posting straight to the hook, secret in a hidden field.
	form := url.Values{"email": {"lan@x.vn"}, "budget": {"20.000.000"}, "secret": {h.Secret}}
	code, m2 := post("application/x-www-form-urlencoded", form.Encode(), nil)
	if code != 200 || m2["record"] != m["record"] {
		t.Fatalf("form upsert = %d %v", code, m2)
	}
	rec, _ := s.GetRecord(admin, m["record"].(string))
	if rec.Data["budget"] != 20000000.0 {
		t.Errorf("budget = %v", rec.Data["budget"])
	}
	if code, _ := post("application/json", `{"email":"bad"}`, map[string]string{"Authorization": "Bearer " + h.Secret}); code != 422 {
		t.Errorf("invalid payload = %d, want 422", code)
	}
	if res, _ := http.Get(u); res.StatusCode != 405 {
		t.Errorf("GET = %d, want 405", res.StatusCode)
	}
}
