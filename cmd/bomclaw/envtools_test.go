package main

import (
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/gateway"
)

func TestParseSince(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "30m": 30 * time.Minute, "7d": 168 * time.Hour, "900h": deploy.MaxLogSince} {
		if got, err := parseSince(in); err != nil || got != want {
			t.Errorf("parseSince(%q) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"yesterday", "-1h", "0s", "3dd"} {
		if _, err := parseSince(bad); err == nil {
			t.Errorf("parseSince(%q) was accepted", bad)
		}
	}
}

// What a publish is about is the turn's place: from the environment on the
// operator's server, never the gateway's own environment for a customer.
func TestTurnPlace(t *testing.T) {
	t.Setenv("BOMCLAW_TASK_ID", "task_1")
	t.Setenv("BOMCLAW_MENTION_ID", "cm_1")
	if turnTask(nil) != "task_1" || turnThread(nil) != "cm_1" {
		t.Error("the operator's turn lost its place")
	}
	sc := &coord.Scope{Task: "task_2"}
	if turnTask(sc) != "task_2" || turnThread(sc) != "" {
		t.Error("a customer's turn took the gateway's place")
	}
}

func TestDescribeEnvSaysWhatIsUnknown(t *testing.T) {
	st := gateway.EnvStatus{ChannelID: "ch_x", Declared: true, DevAhead: -1, Prod: deploy.ProdStatus{Connected: true, Deployed: true,
		Title: "Máy này", Error: "không trả lời: gateway-3", Processes: []deploy.HostProcess{{Name: "gateway-3", Port: 1, Error: "refused"}, {Name: "dashboard", Port: 2, Up: true}}}}
	got := describeEnv(st)
	for _, want := range []string{"PROD error: không trả lời: gateway-3", "gateway-3 :1 DOWN — refused", "dashboard :2 up", "Health monitor: off"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, target := range publishTargets() {
		if target == deploy.HostTarget {
			t.Error("host is offered as a place to publish to")
		}
	}
}
