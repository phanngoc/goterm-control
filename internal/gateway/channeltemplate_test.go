package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

func manifestPlugins(t *testing.T, dir string) ([]string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, coord.ProjectManifest))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var mf struct {
		Plugins []string `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return mf.Plugins, true
}

// The dashboard's "dự án mới" sends the template it chose; the project it
// makes starts with that template's plugins — for the operator and for a
// customer's workspace alike. Without one, nothing is written.
func TestChannelCreateWithTemplate(t *testing.T) {
	f := newWSFixture(t)
	for _, who := range []struct {
		name string
		id   *auth.Identity
	}{{"operator", f.op}, {"customer", f.an}} {
		id := who.id
		raw, err := f.as(id, "channels.create", map[string]any{"name": "shop-" + who.name, "template": "webapp"})
		if err != nil {
			t.Fatalf("%s: %v", who.name, err)
		}
		var c coord.Channel
		_ = json.Unmarshal(raw, &c)
		got, ok := manifestPlugins(t, c.Workspace)
		if want := []string{"preview", "publish", "connectors"}; !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: plugins = %v (file: %v), want %v", who.name, got, ok, want)
		}

		raw, err = f.as(id, "channels.create", map[string]any{"name": "plain-" + who.name})
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &c)
		if got, ok := manifestPlugins(t, c.Workspace); ok {
			t.Fatalf("%s: no template, yet bomclaw.json says %v", who.name, got)
		}
	}

	// The dialog with an existing project's name and a template says so,
	// rather than closing as if the template had been applied.
	if _, err := f.as(f.op, "channels.create", map[string]any{"name": "plain-operator", "template": "webapp"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("template on an existing project: %v", err)
	}
	if _, err := f.as(f.op, "channels.create", map[string]any{"name": "x", "template": "website"}); err == nil || !strings.Contains(err.Error(), "webapp") {
		t.Errorf("unknown template: %v", err)
	}
	if _, err := f.as(f.op, "channels.create", map[string]any{"name": "y", "plain": true, "template": "webapp"}); err == nil {
		t.Error("a room with no folder took a template")
	}
	for _, name := range []string{"x", "y"} {
		if _, err := f.deps.Coord.GetChannel("ch_" + name); err == nil {
			t.Errorf("ch_%s was made by a refused call", name)
		}
	}
}
