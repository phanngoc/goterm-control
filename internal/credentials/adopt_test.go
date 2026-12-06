package credentials

import (
	"path/filepath"
	"testing"
	"time"
)

// config.yaml's accounts move into the one store: a literal token becomes a
// stored token kept for the agent it came from, one that reads its secret
// from the environment stays in config, and a login (a config dir, no
// secret) is dropped — logins are no longer part of a pool. A second start
// moves nothing and shadows nothing.
func TestConfigAccountsMoveIntoTheStore(t *testing.T) {
	store := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	accts := []Account{
		{Name: "default", Provider: ProviderClaude, ConfigDir: "~/.claude"},
		{Name: "lit", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-abcdefghijkl"},
		{Name: "off", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-mnopqrstuvwx", NoRotate: true},
		{Name: "env", Provider: ProviderClaude, OAuthTokenEnv: "SOME_TOKEN"},
	}
	rest, moved, dropped, err := store.AdoptReport(ProviderClaude, "bomclaw", accts)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 2 || len(rest) != 1 || rest[0].Name != "env" || len(dropped) != 1 || dropped[0] != "default" {
		t.Fatalf("moved %v, rest %+v, dropped %v", moved, rest, dropped)
	}
	all, _ := store.Load()
	byName := map[string]StoredToken{}
	for _, tk := range all[ProviderClaude].Tokens {
		byName[tk.Name] = tk
	}
	if l := byName["lit"]; l.Kind != KindSetupToken || l.Value != "sk-ant-oat01-abcdefghijkl" || !l.Rotate ||
		len(l.Agents) != 1 || l.Agents[0] != "bomclaw" || l.Source != "config.yaml" || l.ExpiresAt.IsZero() {
		t.Errorf("lit = %+v", l)
	}
	if o := byName["off"]; o.Rotate {
		t.Errorf("off was opted out of the rotation and must stay out: %+v", o)
	}
	if _, ok := byName["default"]; ok {
		t.Error("a login was stored")
	}

	// Again: nothing new, nothing returned to shadow the stored entries.
	rest, moved, err = store.Adopt(ProviderClaude, "bomclaw", accts)
	if err != nil || len(moved) != 0 || len(rest) != 1 {
		t.Errorf("second adopt moved %v, rest %v, err %v", moved, rest, err)
	}

	// The pool of the agent they came from has them; another agent's does not.
	for agent, want := range map[string]bool{"bomclaw": true, "bomclaw2": false} {
		p, _ := NewPool(ProviderClaude, rest, time.Minute)
		p.SetAgent(agent)
		p.AttachStore(store)
		has := false
		for _, n := range p.Names() {
			if n == "lit" {
				has = true
			}
		}
		if has != want {
			t.Errorf("%s pool has lit = %v, want %v (names %v)", agent, has, want, p.Names())
		}
	}
}

// Turns are kept for the chart and counted per credential, agent and bucket.
func TestHistoryCountsTurnsPerBucket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	a, err := OpenShared(path, "bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	defer a.db.Close()
	b, _ := OpenShared(path, "bomclaw2")
	defer b.db.Close()
	base := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	a.RecordTurn("k1", base.Add(5*time.Minute))
	a.RecordTurn("k1", base.Add(50*time.Minute))
	b.RecordTurn("k1", base.Add(70*time.Minute))
	a.RecordTurn("k2", base.Add(-30*24*time.Hour)) // past the query

	pts, err := a.History(base.Add(-time.Hour), time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, p := range pts {
		got[p.Key+"/"+p.Agent+"/"+time.Unix(p.Bucket, 0).UTC().Format("15")] += p.Turns
	}
	want := map[string]int{"k1/bomclaw/09": 2, "k1/bomclaw2/10": 1}
	if len(got) != len(want) || got["k1/bomclaw/09"] != 2 || got["k1/bomclaw2/10"] != 1 {
		t.Errorf("history = %v, want %v", got, want)
	}
	if last := a.LastUsed()["k1"]; !last.Equal(base.Add(70 * time.Minute)) {
		t.Errorf("last used = %v", last)
	}
}

// Deleting a moved account on the Accounts page sticks, even though the
// agent's config.yaml still lists it.
func TestADeletedMovedAccountStaysDeleted(t *testing.T) {
	accts := []Account{
		{Name: "a", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-aaaaaaaaaaaa"},
		{Name: "b", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-bbbbbbbbbbbb", NoRotate: true},
	}
	names := func(s *TokenStore) []string {
		all, _ := s.Load()
		var out []string
		for _, tk := range all[ProviderClaude].Tokens {
			out = append(out, tk.Name)
		}
		return out
	}
	store := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	if _, _, err := store.Adopt(ProviderClaude, "bomclaw", accts); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ProviderClaude, "b"); err != nil {
		t.Fatal(err)
	}
	if _, moved, _ := store.Adopt(ProviderClaude, "bomclaw", accts); len(moved) != 0 {
		t.Fatalf("restart moved %v back", moved)
	}
	if got := names(store); len(got) != 1 || got[0] != "a" {
		t.Fatalf("store = %v", got)
	}
}
