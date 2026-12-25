package chat

import (
	"testing"

	"github.com/ngocp/goterm-control/internal/plugins"
)

func TestPluginNote(t *testing.T) {
	kit := &plugins.Kit{AgentWorkspace: t.TempDir(), Plugins: []*plugins.Plugin{
		{Manifest: plugins.Manifest{Name: "wiki"}, Kind: plugins.KindPlugin, Status: plugins.Active}}}
	if n, r := PluginNote(kit, "", true, "hi"); n != "" || !r {
		t.Fatalf("new conversation: no note, remembered; got %q %v", n, r)
	}
	for _, cmd := range []string{"/goal tests pass", "/goal clear", "  /compact", "/goal"} {
		if n, r := PluginNote(kit, "c1", false, cmd); n != "" || r {
			t.Fatalf("%q: a slash command carries no note and is not remembered; got %q %v", cmd, n, r)
		}
	}
	if n, r := PluginNote(kit, "c1", false, "hi"); n == "" || !r {
		t.Fatalf("an unknown conversation is told the set; got %q %v", n, r)
	}
}
