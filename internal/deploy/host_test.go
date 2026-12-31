package deploy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/infra"
)

func hostSpec(t *testing.T) Resolved {
	t.Helper()
	s, err := Parse([]byte(`{"deploy":{"target":"host","recipe":"bomclaw","domain":"x.test","health":{"path":"/health"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	return s.Resolve(t.TempDir(), "ch_x")
}

func TestHostSpecIsChecked(t *testing.T) {
	for _, bad := range []string{
		`{"deploy":{"target":"host"}}`,
		`{"deploy":{"target":"host","recipe":"../../etc"}}`,
		`{"deploy":{"target":"host","recipe":"bomclaw","build":"make"}}`,
		`{"deploy":{"target":"host","recipe":"bomclaw","previews":true}}`,
		`{"deploy":{"target":"cloudflare","static":"dist","recipe":"bomclaw"}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestHostStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/18791"):
			w.WriteHeader(502)
		case strings.HasSuffix(r.URL.Path, "/api/self"):
			c := "aaaaaaa"
			if strings.HasPrefix(r.URL.Path, "/18790") {
				c = "bbbbbbb"
			}
			fmt.Fprintf(w, `{"commit":%q,"pid":7,"mem_bytes":1024}`, c)
		}
	}))
	defer srv.Close()
	h := &Host{Home: t.TempDir(), URL: func(p int) string { return fmt.Sprintf("%s/%d", srv.URL, p) },
		Runtime: func() error { return nil },
		Machine: func(context.Context) infra.Host { return infra.Host{CPUs: 8} }}
	r := hostSpec(t)
	st := h.Status(context.Background(), r)
	if !st.Deployed || st.Error != "không trả lời: gateway-3" || st.URL != "https://x.test" || st.Manual == "" {
		t.Fatalf("%+v", st)
	}
	if st.Version == nil || st.Version.Commit != "aaaaaaa" || st.Version.Message == "" {
		t.Fatalf("version %+v: must name the dashboard's and say the others differ", st.Version)
	}
	if m, err := h.ProjectMetrics(context.Background(), r, time.Hour); err != nil || m.Host.CPUs != 8 || len(m.Processes) != 5 {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := h.Deploy(context.Background(), r, Options{}, nil); err == nil || !strings.Contains(err.Error(), "deploy.sh") {
		t.Fatalf("deploy: %v", err)
	}
}

func TestHostErrorWords(t *testing.T) {
	for line, want := range map[string]bool{
		"bot: listening for updates (timeout=60s)...": false,
		"scheduler: ok in 12ms":                       false,
		"dial tcp: i/o timeout":                       true,
		"request timed out after 30s":                 true,
		"build failed: exit 1":                        true,
		"error=boom":                                  true,
	} {
		if hostBad.MatchString(line) != want {
			t.Errorf("%q: error = %v, want %v", line, !want, want)
		}
	}
}

func TestHostLogs(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	at := func(d time.Duration) string { return now.Add(-d).Format("2006/01/02 15:04:05") }
	token := "1234567890:" + strings.Repeat("Ab_9", 9)
	p := filepath.Join(home, ".bomclaw2", "gateway.log")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte(strings.Join([]string{
		at(3*time.Hour) + " old: failed long ago",
		"goroutine of the old one",
		at(30*time.Minute) + " scheduler: ok",
		at(20*time.Minute) + ` Post "https://api.telegram.org/bot` + token + `/getUpdates": connection reset by peer`,
		at(10*time.Minute) + " panic: boom",
		"goroutine 1 [running]",
	}, "\n")+"\n"), 0o644)
	h := &Host{Home: home}
	r := hostSpec(t)

	all, err := h.AppLogs(context.Background(), r, LogQuery{})
	if err != nil || len(all.Lines) != 3 {
		t.Fatalf("%+v %v", all, err)
	}
	if !strings.Contains(all.Lines[2].Text, "goroutine 1") {
		t.Errorf("a trace must stay with its line: %+v", all.Lines[2])
	}
	bad, _ := h.AppLogs(context.Background(), r, LogQuery{Errors: true, Service: "gateway-2"})
	if len(bad.Lines) != 2 {
		t.Fatalf("%+v", bad.Lines)
	}
	if strings.Contains(fmt.Sprint(bad.Lines), token) {
		t.Error("the bot token is shown")
	}
	one, _ := h.AppLogs(context.Background(), r, LogQuery{Limit: 1})
	if len(one.Lines) != 1 || one.Matched != 3 || !strings.Contains(one.Lines[0].Text, "boom") {
		t.Errorf("limit keeps the newest: %+v", one)
	}
	if got, _ := h.AppLogs(context.Background(), r, LogQuery{Contains: "SCHEDULER"}); len(got.Lines) != 1 {
		t.Errorf("contains: %+v", got.Lines)
	}
	if _, err := h.AppLogs(context.Background(), r, LogQuery{Service: "nginx"}); err == nil {
		t.Error("an unknown process must be refused")
	}
}
