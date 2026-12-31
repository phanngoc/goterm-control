package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
)

const hostManifest = `{"deploy":{"target":"host","recipe":"bomclaw","domain":"prod.test"}}`

func setManifest(t *testing.T, c *coord.Channel, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(c.Workspace, deploy.Manifest), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAHostProdIsNotPublishedFromHere(t *testing.T) {
	m, c, _ := shipProject(t, nil)
	m.Provider = deploy.For
	setManifest(t, c, hostManifest)
	if _, err := m.Enqueue(ShipRequest{ChannelID: c.ID}); err == nil || !strings.Contains(err.Error(), "deploy.sh") {
		t.Fatalf("err = %v, want how it is deployed", err)
	}
	if list, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID}); len(list) != 0 {
		t.Error("a refused publish is in the ledger")
	}
}

// A customer writes their own bomclaw.json: it must open neither this
// machine's logs nor another project's Worker.
func TestACustomerRoomReachesNoOperatorProd(t *testing.T) {
	m, c, _ := shipProject(t, nil)
	m.Provider = deploy.For
	ws, err := m.coord.CreateWorkspace("Khach", "khach", "u_khach")
	if err != nil {
		t.Fatal(err)
	}
	cust, err := m.coord.CreateProjectIn(ws.ID, "khach-web", "", "u_khach", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cust.Workspace == "" || cust.Workspace == c.Workspace {
		t.Fatalf("folder %q", cust.Workspace)
	}
	for _, raw := range []string{hostManifest, `{"deploy":{"name":"rebds-danang","main":"w.js"}}`} {
		setManifest(t, cust, raw)
		if l, err := m.AppLogs(context.Background(), cust.ID, deploy.LogQuery{}); err == nil {
			t.Errorf("%s: logs %+v", raw, l)
		}
		if x, err := m.Metrics(context.Background(), cust.ID, time.Hour); err == nil {
			t.Errorf("%s: metrics %+v", raw, x)
		}
	}
	setManifest(t, cust, hostManifest)
	if st := m.Status(context.Background(), cust.ID); st.Declared || len(st.Prod.Processes) > 0 || st.Error == "" {
		t.Errorf("status = %+v", st)
	}
}

// PROD that never went through the ledger is watched on its domain, but only
// once it has been seen up.
func TestTheMonitorWatchesADeclaredDomain(t *testing.T) {
	var up atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	old := deploy.HealthClient
	deploy.HealthClient = srv.Client()
	defer func() { deploy.HealthClient = old }()

	m, c, _ := shipProject(t, nil)
	setManifest(t, c, `{"deploy":{"static":"dist","domain":"`+strings.TrimPrefix(srv.URL, "https://")+`","health":{"path":"/"}}}`)
	check := func(n int) {
		for i := 0; i < n; i++ {
			m.monitor(context.Background())
		}
	}
	check(monitorFails + 1)
	if h := m.coord.GetDeployHealth(c.ID); h.Status != "" || strings.Contains(roomSaid(t, m, c.ID), "🔴") {
		t.Fatalf("never seen up, yet %+v", h)
	}
	up.Store(true)
	check(1)
	up.Store(false)
	check(monitorFails)
	if said := roomSaid(t, m, c.ID); strings.Count(said, "🔴") != 1 {
		t.Errorf("the room heard %q", said)
	}
}
