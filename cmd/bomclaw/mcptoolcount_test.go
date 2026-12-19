package main

import (
	"testing"

	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/skills"
	"gopkg.in/yaml.v3"
)

// Every MCP server a bundled plugin runs through `bomclaw mcp …` has a known
// tool count, under the name the plugin gives it — otherwise the panel's
// "N tools" would quietly leave it out.
func TestFirstPartyToolCountsCoverBundledServers(t *testing.T) {
	counts := firstPartyToolCounts()
	seen := 0
	for _, name := range skills.DefaultNames() {
		raw, err := skills.DefaultManifest(name)
		if err != nil {
			continue // a bare skill
		}
		var m struct {
			MCP map[string]plugins.MCPServer `yaml:"mcp"`
		}
		if err := yaml.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for server, s := range m.MCP {
			if s.Command != "bomclaw" {
				continue
			}
			seen++
			if counts[server] == 0 {
				t.Errorf("%s runs MCP server %q, which has no tool count (%v)", name, server, counts)
			}
		}
	}
	if seen < 4 {
		t.Errorf("found %d bundled bomclaw MCP servers, want at least 4 (publish, connectors, wiki, business)", seen)
	}
}
