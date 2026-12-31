package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCloudflareLogs(t *testing.T) {
	now := time.Now().UnixMilli()
	events := fmt.Sprintf(`[
	 {"timestamp":%d,"source":{"message":"x"},"$metadata":{"type":"cf-worker-event","level":"info","message":"GET https://a.test/x?token=abcdef99"},
	  "$workers":{"outcome":"ok","cpuTimeMs":3,"wallTimeMs":9,"event":{"request":{"method":"GET","url":"https://a.test/x?token=abcdef99","headers":{"cf-connecting-ip":"203.0.113.9"}},"response":{"status":503}}}},
	 {"timestamp":%d,"source":{"message":"hello"},"$metadata":{"type":"cf-worker","message":"hello"},"$workers":{}},
	 {"timestamp":%d,"source":"s","$metadata":{"type":"cf-worker-event","level":"info","message":"GET"},
	  "$workers":{"outcome":"canceled","event":{"request":{"method":"GET","url":"https://a.test/ws"}}}}]`, now, now-2000, now-1000)
	enabled := false
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/script-settings") {
			fmt.Fprintf(w, `{"success":true,"result":{"observability":{"enabled":%v}}}`, enabled)
			return
		}
		b, _ := io.ReadAll(r.Body)
		asked = string(b)
		fmt.Fprintf(w, `{"success":true,"result":{"events":{"count":3,"events":%s}}}`, events)
	}))
	defer srv.Close()
	d := &Cloudflare{Client: &Client{Base: srv.URL, HTTP: srv.Client(), Creds: Creds{Token: "t", AccountID: "a"}}}
	r := (&Spec{Name: "w", Main: "w.js"}).Resolve(t.TempDir(), "ch_w")

	got, err := d.AppLogs(context.Background(), r, LogQuery{Contains: "x"})
	if err != nil || len(got.Lines) != 3 || got.Lines[0].Text != "hello" {
		t.Fatalf("%+v %v", got, err)
	}
	if !strings.Contains(asked, `"value":"w"`) || !strings.Contains(asked, `"needle"`) {
		t.Errorf("the question must name the project's Worker and the text: %s", asked)
	}
	b, _ := json.Marshal(got)
	for _, private := range []string{"203.0.113.9", "abcdef99"} {
		if strings.Contains(string(b), private) {
			t.Errorf("%s is shown: %s", private, b)
		}
	}
	bad, _ := d.AppLogs(context.Background(), r, LogQuery{Errors: true})
	if len(bad.Lines) != 1 || !strings.Contains(bad.Lines[0].Text, "→ 503") {
		t.Errorf("errors: a 5xx is one, a visitor leaving is not: %+v", bad.Lines)
	}

	events = "[]"
	if off, _ := d.AppLogs(context.Background(), r, LogQuery{}); !strings.Contains(off.Note, "CHƯA bật") {
		t.Errorf("silence from a Worker without logs must say so: %q", off.Note)
	}
	enabled = true
	if on, _ := d.AppLogs(context.Background(), r, LogQuery{}); on.Note != "" {
		t.Errorf("note %q", on.Note)
	}
	static := (&Spec{Name: "w", Static: "dist"}).Resolve(t.TempDir(), "ch_w")
	if s, err := d.AppLogs(context.Background(), static, LogQuery{}); err != nil || s.Note == "" {
		t.Errorf("static: %+v %v", s, err)
	}
	if _, on := WranglerConfig(r, "")["observability"]; !on {
		t.Error("a Worker with code is published with its logs on")
	}
}
