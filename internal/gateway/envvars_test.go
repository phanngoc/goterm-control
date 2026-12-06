package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/projectvars"
)

// An agent's PROD publish waits for a person where the workspace says so;
// the person's yes lets that one publish through; people are never gated.
func TestAgentProdPublishWaitsForAPersonWhenThePolicySaysSo(t *testing.T) {
	m, c, _ := shipProject(t, nil)
	bot := coord.Member{Kind: coord.MemberAgent, ID: "bomclaw"}
	if m.coord.AgentProdApprovalRequired(c.WorkspaceID) {
		t.Fatal("the operator's own workspace should not need approval by default")
	}
	ship(t, m, ShipRequest{ChannelID: c.ID, By: bot})

	if err := m.coord.SetAgentProdPolicy(c.WorkspaceID, coord.AgentProdRequired); err != nil {
		t.Fatal(err)
	}
	_, err := m.Enqueue(ShipRequest{ChannelID: c.ID, By: bot})
	if err == nil || !strings.Contains(err.Error(), "needs a person's approval") {
		t.Fatalf("agent publish under the policy: %v", err)
	}
	// A preview and a dry run are not PROD; a person is not gated.
	if _, err := m.Enqueue(ShipRequest{ChannelID: c.ID, By: bot, DryRun: true}); err != nil {
		t.Fatalf("dry run gated: %v", err)
	}
	ship(t, m, ShipRequest{ChannelID: c.ID, By: coord.Member{Kind: coord.MemberUser, ID: coord.OwnerUserID}})

	pending, _ := m.coord.PendingApprovals(10)
	if len(pending) != 1 || pending[0].Rule != "prod-publish" {
		t.Fatalf("pending %+v", pending)
	}
	if _, err := m.coord.DecideApproval(pending[0].ID, true, "owner", "", time.Now(), coord.DefaultApprovalTTL); err != nil {
		t.Fatal(err)
	}
	ship(t, m, ShipRequest{ChannelID: c.ID, By: bot})
}

// The screen says what changed since PROD's last deployment, and a required
// secret nobody filled blocks the publish before anything is built.
func TestStagedChangesAndRequiredSecrets(t *testing.T) {
	m, c, _ := shipProject(t, nil)
	me := projectvars.Actor{Kind: projectvars.ActorHuman, ID: "owner"}
	_ = m.Vars.Set(c.ID, projectvars.SetInput{Name: "API_URL", Value: "https://a", Scope: deploy.ScopeProd}, me)
	ship(t, m, ShipRequest{ChannelID: c.ID})
	view := func() VarsView {
		raw, err := m.varsView(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		var v VarsView
		_ = json.Unmarshal(raw, &v)
		return v
	}
	if v := view(); len(v.Staged) != 0 {
		t.Fatalf("nothing changed, staged %+v", v.Staged)
	}
	_ = m.Vars.Set(c.ID, projectvars.SetInput{Name: "API_URL", Value: "https://b", Scope: deploy.ScopeProd}, me)
	if v := view(); len(v.Staged) != 1 || v.Staged[0].Name != "API_URL" || v.Staged[0].What != "changed" {
		t.Fatalf("staged %+v", v.Staged)
	}
	_, _ = m.Vars.Request(c.ID, projectvars.RequestInput{Name: "WEBHOOK_SECRET", Scope: deploy.ScopeProd, Why: "PayOS", Required: true},
		projectvars.Actor{Kind: projectvars.ActorAgent, ID: "bomclaw"})
	if v := view(); len(v.Missing[deploy.ScopeProd]) != 1 {
		t.Fatalf("missing %+v", v.Missing)
	}
	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if d.Status != coord.DeployFailed || !strings.Contains(d.Error, "WEBHOOK_SECRET") {
		t.Fatalf("publish without the required secret: %+v", d)
	}
}
