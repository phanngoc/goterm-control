package gateway

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

type netView struct {
	Mode       string              `json:"mode"`
	Allow      []string            `json:"allow"`
	Deny       []string            `json:"deny"`
	UpdatedBy  string              `json:"updated_by"`
	CanManage  bool                `json:"can_manage"`
	Sandboxed  bool                `json:"sandboxed"`
	Registries []string            `json:"registries"`
	Blocked    []coord.EgressBlock `json:"blocked"`
}

// netOf(t)(f.as(...)) decodes a call's result, failing the test on its error.
func netOf(t *testing.T) func(json.RawMessage, error) netView {
	return func(raw json.RawMessage, err error) netView { return decodeNet(t, raw, err) }
}

func decodeNet(t *testing.T, raw json.RawMessage, err error) netView {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var v netView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Everyone in a workspace reads its internet policy; its owners and admins
// change it; nobody reaches another workspace's. Saving a policy takes the
// hosts it now lets through off the "blocked" list.
func TestWorkspaceNetworkSettings(t *testing.T) {
	f := newWSFixture(t)
	f.deps.EgressAllow = []string{"op.example"}
	f.call = NewMethodHandler(f.deps)
	cdb := f.deps.Coord

	v := netOf(t)(f.as(f.binh, "workspace.network", map[string]any{}))
	if v.Mode != coord.NetworkOpen || v.CanManage || !v.Sandboxed || !contains(v.Registries, "op.example") || !contains(v.Registries, "github.com") {
		t.Errorf("member's view = %+v", v)
	}
	if _, err := f.as(f.binh, "workspace.set_network", map[string]any{"mode": "off"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("member changing the policy: %v", err)
	}
	if _, err := f.as(f.binh, "workspace.network_dismiss", map[string]any{"hosts": []string{"x.com"}}); !errors.Is(err, ErrForbidden) {
		t.Errorf("member dismissing: %v", err)
	}
	if _, err := f.as(f.an, "workspace.network", map[string]any{"workspace_id": f.beta.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("reading another workspace's policy: %v", err)
	}

	_ = cdb.RecordEgressBlock(f.acme.ID, "tinhte.vn", "not_allowed", "bomclaw", f.acmeGe)
	_ = cdb.RecordEgressBlock(f.acme.ID, "vnexpress.net", "not_allowed", "bomclaw", f.acmeGe)
	_ = cdb.RecordEgressBlock(f.acme.ID, "10.0.0.1", "private", "bomclaw", f.acmeGe)

	if _, err := f.as(f.an, "workspace.set_network", map[string]any{"mode": "wide"}); err == nil {
		t.Error("an unknown mode was saved")
	}
	if _, err := f.as(f.an, "workspace.set_network", map[string]any{"mode": "allowlist", "allow": []string{"not a host"}}); err == nil || !strings.Contains(err.Error(), "not a host") {
		t.Errorf("a bad pattern: %v", err)
	}
	v = netOf(t)(f.as(f.an, "workspace.set_network", map[string]any{
		"mode": "allowlist", "allow": []string{"https://TinhTe.vn/forum", "*.npmjs.org"}, "deny": []string{"gist.github.com"}}))
	if v.Mode != "allowlist" || strings.Join(v.Allow, ",") != "tinhte.vn,*.npmjs.org" || len(v.Deny) != 1 || v.UpdatedBy != f.an.AccountID || !v.CanManage {
		t.Errorf("after save = %+v", v)
	}
	var left []string
	for _, b := range v.Blocked {
		left = append(left, b.Host)
	}
	if strings.Join(left, ",") != "vnexpress.net,10.0.0.1" && strings.Join(left, ",") != "10.0.0.1,vnexpress.net" {
		t.Errorf("still blocked = %v, want vnexpress.net and the private address", left)
	}
	v = netOf(t)(f.as(f.an, "workspace.network_dismiss", map[string]any{"hosts": []string{"vnexpress.net"}}))
	if len(v.Blocked) != 1 || v.Blocked[0].Host != "10.0.0.1" {
		t.Errorf("after dismiss = %+v", v.Blocked)
	}
	// Beta is untouched.
	if n, _ := cdb.WorkspaceNetwork(f.beta.ID); n.Mode != coord.NetworkOpen {
		t.Errorf("beta = %+v", n)
	}
	// The operator's own workspace is not sandboxed: the page says so.
	if v := netOf(t)(f.as(f.op, "workspace.network", map[string]any{})); v.Sandboxed {
		t.Error("the default workspace reported as sandboxed")
	}
}
