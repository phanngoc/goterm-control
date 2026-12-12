package chat

import (
	"testing"

	"github.com/ngocp/goterm-control/internal/session"
)

func TestHostTokenEnvOnlyForHostTurns(t *testing.T) {
	var got session.SandboxScope
	closed := 0
	HostTokenFunc = func(sc session.SandboxScope) ([]string, func()) {
		got = sc
		return []string{"BOMCLAW_TURN_TOKEN=turn-x"}, func() { closed++ }
	}
	defer func() { HostTokenFunc = nil }()

	sess := session.New(1)
	if env, done := HostTokenEnv(sess); len(env) != 0 {
		t.Fatalf("a session with no host scope got %v", env)
	} else {
		done()
	}
	sess.SetHostScope(session.SandboxScope{Workspace: "w_default", Channel: "ch_shop"})
	env, done := HostTokenEnv(sess)
	if len(env) != 1 || got.Channel != "ch_shop" {
		t.Fatalf("host turn: %v %+v", env, got)
	}
	done()
	if closed != 1 {
		t.Fatal("the token was not ended")
	}
	// A customer's turn gets its token inside the sandbox, never this one.
	sess.SetSandboxScope(session.SandboxScope{Workspace: "w_acme"})
	if env, _ := HostTokenEnv(sess); len(env) != 0 {
		t.Fatalf("a sandboxed turn got a host token: %v", env)
	}
}
