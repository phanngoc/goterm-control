package gateway

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

func TestWorkspaceAgentsRPC(t *testing.T) {
	f := newWSFixture(t)
	cdb := f.deps.Coord
	if err := cdb.SetWorkspacePlan(f.acme.ID, coord.PlanTeam, time.Now().Add(720*time.Hour), "", "test"); err != nil {
		t.Fatal(err)
	}
	// A member cannot add one.
	if _, err := f.as(f.binh, "workspace.agent_save", map[string]any{"name": "X", "core": "claude-code"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member saved an agent: %v", err)
	}
	// A core that is not ready cannot be chosen.
	if _, err := f.as(f.an, "workspace.agent_save", map[string]any{"name": "Cx", "core": "codex"}); err == nil {
		t.Fatal("saved an agent on a core that is not ready")
	}
	raw, err := f.as(f.an, "workspace.agent_save", map[string]any{"name": "Dev", "core": "claude-code",
		"model": "claude-sonnet-5-5", "system_prompt": "bí mật"})
	if err != nil {
		t.Fatal(err)
	}
	var dev coord.HostedAgent
	_ = json.Unmarshal(raw, &dev)

	// The owner reads the instructions; a member does not.
	var view hostedAgentsView
	raw, _ = f.as(f.an, "workspace.agents", map[string]any{})
	_ = json.Unmarshal(raw, &view)
	if !view.CanManage || len(view.Agents) != 2 || view.Used != 1 || view.Max != 3 {
		t.Fatalf("owner view: %+v", view)
	}
	raw, err = f.as(f.binh, "workspace.agents", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if json.Valid(raw) && containsBytes(raw, "bí mật") {
		t.Fatal("member read an agent's instructions")
	}
	// Another workspace's owner cannot reach it.
	if _, err := f.as(f.chi, "workspace.agent_delete", map[string]any{"id": dev.ID}); err == nil {
		t.Fatal("beta's owner deleted acme's agent")
	}
	if _, err := f.as(f.chi, "workspace.agents", map[string]any{"workspace_id": f.acme.ID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("beta's owner listed acme's agents: %v", err)
	}
	// Delete, restore, purge.
	if _, err := f.as(f.an, "workspace.agent_delete", map[string]any{"id": dev.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.an, "workspace.agent_restore", map[string]any{"id": dev.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.an, "workspace.agent_purge", map[string]any{"id": dev.ID}); err == nil {
		t.Fatal("purged an agent that was not deleted")
	}
	_, _ = f.as(f.an, "workspace.agent_delete", map[string]any{"id": dev.ID})
	if _, err := f.as(f.an, "workspace.agent_purge", map[string]any{"id": dev.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.an, "workspace.agent_restore", map[string]any{"id": dev.ID}); !errors.Is(err, coord.ErrAgentPurged) {
		t.Fatalf("restore after purge: %v", err)
	}
}

func TestHostedAgentMethodsReachMembers(t *testing.T) {
	for _, m := range hostedAgentMethods {
		if !memberMethods[m] || !DetachedMethods[m] {
			t.Errorf("%s: member=%v detached=%v", m, memberMethods[m], DetachedMethods[m])
		}
	}
}

func containsBytes(b []byte, s string) bool { return strings.Contains(string(b), s) }
