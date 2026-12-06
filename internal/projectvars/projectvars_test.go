package projectvars

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	me    = Actor{Kind: ActorHuman, ID: "owner"}
	agent = Actor{Kind: ActorAgent, ID: "bomclaw"}
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	dir := t.TempDir()
	return Open(filepath.Join(dir, "coord.db")), dir
}

// A secret is sealed in the database, never listed with its value, and
// opened only for a deploy; a config value is plain and readable.
func TestSecretsAreWriteOnly(t *testing.T) {
	s, dir := open(t)
	if err := s.Set("ch_a", SetInput{Name: "SESSION_SECRET", Value: "super-secret-value-1", Secret: true}, me); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("ch_a", SetInput{Name: "API_URL", Value: "https://api.shop.vn", Scope: ScopeProd}, agent); err != nil {
		t.Fatal(err)
	}
	vars, _ := s.List("ch_a")
	byName := map[string]Var{}
	for _, v := range vars {
		byName[v.Name] = v
	}
	if sec := byName["SESSION_SECRET"]; sec.Value != "" || !sec.Filled || sec.Digest != Digest("super-secret-value-1") || sec.Kind != KindSecret {
		t.Fatalf("secret listed as %+v", sec)
	}
	if cfg := byName["API_URL"]; cfg.Value != "https://api.shop.vn" || cfg.ActorKind != ActorAgent || cfg.UpdatedBy != "bomclaw" {
		t.Fatalf("config listed as %+v", cfg)
	}
	prod, _ := s.For("ch_a", ScopeProd)
	if len(prod) != 2 || prod[1].Value != "super-secret-value-1" {
		t.Fatalf("prod %+v", prod)
	}
	_ = s.Close()
	for _, f := range []string{filepath.Join(dir, "coord.db"), filepath.Join(dir, "coord.db-wal")} {
		raw, _ := os.ReadFile(f)
		if strings.Contains(string(raw), "super-secret-value-1") {
			t.Fatalf("%s holds the secret in the clear", f)
		}
	}
	// Keep: a flag edit without the value keeps it.
	if err := s.Set("ch_a", SetInput{Name: "SESSION_SECRET", Secret: true, Keep: true}, me); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.For("ch_a", ScopeDev); len(all) != 1 || all[0].Value != "super-secret-value-1" {
		t.Fatalf("after a keep edit: %+v", all)
	}
}

// What is public by construction cannot hold a secret.
func TestNothingSecretReachesTheBundle(t *testing.T) {
	s, _ := open(t)
	s.Fingerprints = func() map[string]string { return map[string]string{Digest("pool-key-abcdefgh"): "deepseek/main"} }
	cases := []struct {
		in   SetInput
		want error
	}{
		{SetInput{Name: "VITE_STRIPE", Value: "x", Secret: true}, ErrPublicSecret},
		{SetInput{Name: "FLAG", Value: "x", Secret: true, Build: true}, ErrPublicSecret},
		{SetInput{Name: "VITE_OPENAI", Value: "sk-proj-abcdefghijklmnop"}, ErrKeyInBundle},
		{SetInput{Name: "NEXT_PUBLIC_KEY", Value: "pool-key-abcdefgh"}, ErrKeyInBundle},
	}
	for _, c := range cases {
		if err := s.Set("ch_a", c.in, me); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v, want %v", c.in, err, c.want)
		}
	}
	for _, bad := range []string{"BOMCLAW_X", "PORT", "1X"} {
		if err := s.Set("ch_a", SetInput{Name: bad, Value: "v"}, me); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	// A public id is fine, and a VITE_ name is a build value whatever was asked.
	if err := s.Set("ch_a", SetInput{Name: "VITE_GA_ID", Value: "G-8XK2ABCD", Runtime: true}, me); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.List("ch_a"); !v[0].Build {
		t.Fatalf("VITE_ var is not a build value: %+v", v[0])
	}
}

// An agent declares a secret and never handles its value; a person fills it
// or the server generates it; a required one blocks its environment.
func TestAgentAsksAPersonFills(t *testing.T) {
	s, _ := open(t)
	if err := s.Set("ch_a", SetInput{Name: "STRIPE_SECRET", Value: "sk_live_x", Secret: true}, agent); err == nil {
		t.Fatal("an agent set a secret's value")
	}
	if _, err := s.Request("ch_a", RequestInput{Name: "WEBHOOK_SECRET", Scope: ScopeProd}, agent); err == nil {
		t.Fatal("a request without why was accepted")
	}
	needs, err := s.Request("ch_a", RequestInput{Name: "WEBHOOK_SECRET", Scope: ScopeProd, Why: "ký webhook PayOS", Required: true}, agent)
	if err != nil || !needs {
		t.Fatalf("request: needs %v err %v", needs, err)
	}
	miss, _ := s.Missing("ch_a", ScopeProd)
	if len(miss) != 1 || miss[0].Name != "WEBHOOK_SECRET" || miss[0].Why != "ký webhook PayOS" {
		t.Fatalf("missing %+v", miss)
	}
	if miss, _ := s.Missing("ch_a", ScopePreview); len(miss) != 0 {
		t.Fatalf("a prod slot blocks preview: %+v", miss)
	}
	// A person fills it; the slot keeps its why and required.
	if err := s.Set("ch_a", SetInput{Name: "WEBHOOK_SECRET", Scope: ScopeProd, Value: "whsec-person-typed", Secret: true}, me); err != nil {
		t.Fatal(err)
	}
	if miss, _ := s.Missing("ch_a", ScopeProd); len(miss) != 0 {
		t.Fatalf("still missing after filling: %+v", miss)
	}
	v, _ := s.List("ch_a")
	if !v[0].Required || v[0].Why == "" || v[0].ActorKind != ActorHuman {
		t.Fatalf("filled slot %+v", v[0])
	}
	// Generated: filled at once, value unseen.
	needs, err = s.Request("ch_a", RequestInput{Name: "SESSION_SECRET", Why: "cookie", Required: true, Generate: "hex32"}, agent)
	if err != nil || needs {
		t.Fatalf("generate: needs %v err %v", needs, err)
	}
	got, _ := s.For("ch_a", ScopeDev)
	if len(got) != 1 || len(got[0].Value) != 64 {
		t.Fatalf("generated %+v", got)
	}
}

// What changed since a deploy, without values; and an agent's production
// change waits for a person.
func TestManifestDiffAndProposals(t *testing.T) {
	s, _ := open(t)
	_ = s.Set("ch_a", SetInput{Name: "API_URL", Value: "https://a", Scope: ScopeProd}, me)
	_ = s.Set("ch_a", SetInput{Name: "VITE_FLAG", Value: "0", Scope: ScopeProd}, me)
	before, _ := s.Manifest("ch_a", ScopeProd)
	_ = s.Set("ch_a", SetInput{Name: "API_URL", Value: "https://b", Scope: ScopeProd}, me)
	_ = s.Set("ch_a", SetInput{Name: "VITE_FLAG", Value: "1", Scope: ScopeProd}, me)
	after, _ := s.Manifest("ch_a", ScopeProd)
	diff := Diff(before, after)
	if len(diff) != 2 || diff[0].Name != "API_URL" || diff[0].NeedsBuild || !diff[1].NeedsBuild {
		t.Fatalf("diff %+v", diff)
	}
	p, err := s.Propose("ch_a", SetInput{Name: "API_URL", Value: "https://c", Scope: ScopeProd}, false, agent)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := s.Proposals("ch_a"); len(list) != 1 {
		t.Fatalf("proposals %+v", list)
	}
	if _, err := s.Decide(p.ID, true, agent); err == nil {
		t.Fatal("an agent approved its own proposal")
	}
	if _, err := s.Decide(p.ID, true, me); err != nil {
		t.Fatal(err)
	}
	prod, _ := s.For("ch_a", ScopeProd)
	if prod[0].Value != "https://c" {
		t.Fatalf("approved proposal not applied: %+v", prod)
	}
	if _, err := s.Decide(p.ID, false, me); err == nil {
		t.Fatal("a decided proposal was decided again")
	}
}

// project-env.json is imported once: secrets sealed, build "secrets" kept
// public as they always were.
func TestLegacyFileImport(t *testing.T) {
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	dir := t.TempDir()
	legacy := `{"ch_a":[{"name":"KEY","value":"legacy-secret-1","scope":"prod","runtime":true,"secret":true},
	{"name":"VITE_X","value":"pub","scope":"all","build":true,"secret":true}]}`
	_ = os.WriteFile(filepath.Join(dir, LegacyFile), []byte(legacy), 0o600)
	s := Open(filepath.Join(dir, "coord.db"))
	vars, err := s.List("ch_a")
	if err != nil || len(vars) != 2 {
		t.Fatalf("%+v %v", vars, err)
	}
	if vars[0].Name != "KEY" || vars[0].Kind != KindSecret || vars[0].Value != "" || !vars[0].Filled {
		t.Fatalf("KEY %+v", vars[0])
	}
	if vars[1].Kind != KindConfig || vars[1].Value != "pub" {
		t.Fatalf("VITE_X %+v", vars[1])
	}
	prod, _ := s.For("ch_a", ScopeProd)
	if len(prod) != 2 || prod[0].Value != "legacy-secret-1" {
		t.Fatalf("prod %+v", prod)
	}
}
