package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// Rules is what every use of a connector in code has to respect. It leads
// connector_guide's answer.
const Rules = `How a project uses a connection (docs/connections.md):
- Keys never reach the project: not in a file, a commit, an env variable or a chat answer. Calls go through BomClaw's connector gateway, which puts the key on.
- From a turn: $BOMCLAW_CONNECT_URL with Authorization: Bearer $BOMCLAW_TURN_TOKEN. From the app's server code (Worker "main" script, API route, Node server): env.BOMCLAW_GATEWAY_URL with Authorization: Bearer env.BOMCLAW_APP_KEY — never from the browser.
- /<connector>/ reaches the connection bound to the project for the environment it runs in (Preview → preview, publish → prod); /c/<name>/ reaches that connection by name.
- Only public values (a publishable key) are given to the app as variables, also as VITE_<NAME> and NEXT_PUBLIC_<NAME> for the frontend.
- A static site has no server: anything that needs a secret needs a server route that calls the gateway.`

// Guide is how to use c in a project's code, for the agent.
func Guide(c *Connector) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s (%s)\n%s\n", c.Title, c.ID, c.Purpose)
	if c.Docs != "" {
		fmt.Fprintf(&b, "Credentials: %s\n", c.Docs)
	}
	b.WriteString("\nVariables:\n")
	for _, f := range c.Envs() {
		kind := "SECRET — server only"
		if f.Public {
			kind = "public — browser OK"
		}
		req := ""
		if f.Required {
			req = ", required"
		}
		fmt.Fprintf(&b, "- %s (%s%s): %s\n", f.Env, kind, req, f.Label)
	}
	if c.Guide != "" {
		b.WriteString("\nUsage:\n")
		b.WriteString(c.Guide)
		b.WriteString("\n")
	}
	return b.String()
}
