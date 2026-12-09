package main

import (
	"log"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
)

// workspaceNetwork reads a workspace's internet policy for the sandbox, as a
// turn starts (coord/network.go).
func workspaceNetwork(db *coord.DB) func(string) (egress.Network, error) {
	if db == nil {
		return nil
	}
	return func(ws string) (egress.Network, error) {
		n, err := db.WorkspaceNetwork(ws)
		return egress.Network{Mode: n.Mode, Allow: n.Allow, Deny: n.Deny}, err
	}
}

// recordEgressBlock keeps what the proxy refused, per workspace. Off the
// request's goroutine: a refusal should not wait on the database.
func recordEgressBlock(db *coord.DB) func(egress.Scope, string, string) {
	if db == nil {
		return nil
	}
	return func(sc egress.Scope, host, reason string) {
		go func() {
			if err := db.RecordEgressBlock(sc.Workspace, host, reason, sc.Agent, sc.Channel); err != nil {
				log.Printf("egress: record block of %s for %s: %v", host, sc.Workspace, err)
			}
		}()
	}
}
