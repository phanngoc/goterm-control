package credentials

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResetAtReadsTheLimitMessage(t *testing.T) {
	saigon, err := time.LoadLocation("Asia/Saigon")
	if err != nil {
		t.Skip("no tzdata")
	}
	now := time.Date(2026, 11, 5, 14, 42, 0, 0, saigon)
	cases := []struct {
		msg  string
		want time.Time
	}{
		{"You've hit your 5-hour limit · resets 7:20pm (Asia/Saigon)", time.Date(2026, 11, 5, 19, 20, 0, 0, saigon)},
		{"You've hit your session limit · resets 3pm (Asia/Saigon)", time.Date(2026, 11, 5, 15, 0, 0, 0, saigon)},
		// already past today: tomorrow
		{"limit reached · resets 9am (Asia/Saigon)", time.Date(2026, 11, 6, 9, 0, 0, 0, saigon)},
		{"You've hit your weekly limit · resets Nov 7, 3pm (Asia/Saigon)", time.Date(2026, 11, 7, 15, 0, 0, 0, saigon)},
		{"weekly limit · resets 12am (Asia/Saigon)", time.Date(2026, 11, 6, 0, 0, 0, 0, saigon)},
	}
	for _, c := range cases {
		got, ok := ResetAt(c.msg, now)
		if !ok || !got.Equal(c.want) {
			t.Errorf("%q → %v %v, want %v", c.msg, got, ok, c.want)
		}
	}
	// The zone in the message wins over now's zone.
	got, ok := ResetAt("resets 7:20pm (Asia/Saigon)", now.UTC())
	if !ok || !got.Equal(time.Date(2026, 11, 5, 19, 20, 0, 0, saigon)) {
		t.Errorf("UTC now: %v %v", got, ok)
	}
	for _, msg := range []string{"429 rate limit", "resets soon", "resets 13pm", "resets Foo 3, 3pm"} {
		if _, ok := ResetAt(msg, now); ok {
			t.Errorf("%q should not parse", msg)
		}
	}
}

// A capped token is benched until the reset its error names, not for the
// configured cooldown: the 15-minute bench is what put a capped token back in
// front of the person every quarter hour on 2026-11-05.
func TestACapIsBenchedUntilItsReset(t *testing.T) {
	p := tokenPool(t, 5, tok("a", "ta"), tok("b", "tb"))
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Minute)
	p.MarkFailure("a", fmt.Errorf("claude error: You've hit your 5-hour limit · resets %s", reset.Format("3:04pm")))
	var until time.Time
	for _, st := range p.Status() {
		if st.Name == "a" {
			until, _ = time.Parse(time.RFC3339, st.CoolingHint)
		}
	}
	if want := reset.Add(time.Minute); !until.Equal(want) {
		t.Fatalf("benched until %v, want the reset plus a minute (%v)", until, want)
	}
}

func sharedPools(t *testing.T) (*Pool, *Pool) {
	t.Helper()
	path := filepath.Join(t.TempDir(), SharedFile)
	mk := func(agent string) *Pool {
		s, err := OpenShared(path, agent)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		p := tokenPool(t, 5, tok("tien", "tok-1"), tok("hue", "tok-2"))
		p.AttachShared(s)
		return p
	}
	return mk("bomclaw"), mk("bomclaw2")
}

// One agent finding a cap benches the token for all of them.
func TestACapSeenByOneAgentBenchesItForAll(t *testing.T) {
	one, two := sharedPools(t)
	one.MarkFailure("tien", errors.New("You've hit your 5-hour limit · resets 11:59pm"))
	for i := 0; i < 6; i++ {
		a, err := two.Pick(GroupPin)
		if err != nil {
			t.Fatal(err)
		}
		if a.Name == "tien" {
			t.Fatalf("turn %d: agent two used the token agent one found capped", i)
		}
	}
	for _, st := range two.Status() {
		if st.Name == "tien" && (st.CoolingHint == "" || st.LastError == "") {
			t.Fatalf("agent two does not report the shared bench: %+v", st)
		}
	}
	// A success anywhere lifts it everywhere.
	two.MarkSuccess("tien")
	for _, st := range one.Status() {
		if st.Name == "tien" && st.CoolingHint != "" {
			t.Fatal("the lifted bench still holds on agent one")
		}
	}
}

// When an agent starts a run it takes the token the others have used least,
// instead of every agent piling onto the first token after a restart.
func TestARunStartsOnTheLeastUsedToken(t *testing.T) {
	one, two := sharedPools(t)
	for i := 0; i < 4; i++ {
		if a, _ := one.Pick(GroupPin); a.Name != "tien" {
			t.Fatalf("agent one turn %d on %s", i, a.Name)
		}
	}
	if a, _ := two.Pick(GroupPin); a.Name != "hue" {
		t.Fatalf("agent two started on %s; tien already carries agent one's load", a.Name)
	}
}

// Keys are shared by secret, not by name, and never contain the secret.
func TestKeysIdentifyTheCredential(t *testing.T) {
	a := Account{Name: "x", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-secret"}
	b := Account{Name: "y", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-secret"}
	c := Account{Name: "x", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-other"}
	if a.Key() != b.Key() || a.Key() == c.Key() {
		t.Fatalf("keys: %s %s %s", a.Key(), b.Key(), c.Key())
	}
	if strings.Contains(a.Key(), "secret") {
		t.Fatalf("key leaks the secret: %s", a.Key())
	}
}

// A conversation stays with the token that holds its prompt cache, on every
// agent and across a restart, whatever the rotation is at.
func TestAWarmConversationStaysOnItsToken(t *testing.T) {
	a, b := sharedPools(t)
	for _, p := range []*Pool{a, b} {
		p.SetRotateEvery(1) // the next pick would move
	}
	first, err := a.PickFor(GroupPin, "conv")
	if err != nil {
		t.Fatal(err)
	}
	a.Served("conv", first)
	for i := 0; i < 4; i++ {
		if _, err := a.Pick(GroupPin); err != nil { // others keep rotating
			t.Fatal(err)
		}
		if got, _ := a.PickFor(GroupPin, "conv"); got.Name != first.Name {
			t.Fatalf("moved from %s to %s while warm", first.Name, got.Name)
		}
	}
	// b knows it only through the shared state, as a restarted gateway does.
	if got, _ := b.PickFor(GroupPin, "conv"); got.Key() != first.Key() {
		t.Errorf("after a restart: %s, want %s", got.Name, first.Name)
	}

	// Capped: it moves, and stays where it moved to.
	a.MarkFailure(first.Name, errors.New("You've hit your limit"))
	next, _ := a.PickFor(GroupPin, "conv")
	if next.Name == first.Name {
		t.Fatal("stayed on a capped token")
	}

	// Cold: back to the rotation.
	a.Served("old", first)
	a.warm["old"] = warmUse{key: first.Key(), at: time.Now().Add(-2 * WarmFor)}
	if _, err := a.shared.db.Exec(`UPDATE warm SET at = at - 7200 WHERE conversation = 'old'`); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.stay(GroupPin, "old"); ok {
		t.Error("held a conversation whose cache has expired")
	}
	if _, ok := a.stay(GroupPin, "never seen"); ok {
		t.Error("held an unknown conversation")
	}
}

func TestAConversationDoesNotStayOnABilledKey(t *testing.T) {
	billed := tok("billed", "k-billed")
	billed.Failover = true
	p := tokenPool(t, 5, tok("sub", "k-sub"), billed)
	p.Served("conv", billed)
	if got, _ := p.PickFor(GroupPin, "conv"); got.Name != "sub" {
		t.Errorf("stayed on %s", got.Name)
	}
}
