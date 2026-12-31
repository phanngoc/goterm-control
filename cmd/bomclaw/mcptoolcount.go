package main

import (
	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
)

// firstPartyToolCounts is how many tools each of bomclaw's own MCP servers
// offers, by the server name its plugin gives it (internal/skills/defaults).
// The project Plugins panel shows "one turn here loads N tools"; for these
// servers that is known without starting them. Building the tool lists only
// makes closures — nothing here touches a database.
func firstPartyToolCounts() map[string]int {
	return map[string]int{
		"bomclaw":            len(publishTools(nil, nil, nil)),
		"bomclaw-connectors": len(connectionTools(nil, nil, coord.Scope{}, "")),
		"bomclaw-env":        len(envTools(nil, nil)),
		"bomclaw-wiki":       len(wikiTools(nil, nil)),
		"bomclaw-business":   len(bop.AgentTools(nil, nil)),
	}
}

// installMCPToolCounts tells this process's project plugin panel the counts.
func installMCPToolCounts() { gateway.SetMCPToolCounts(firstPartyToolCounts()) }
