# Connectors

What a project can plug into — Stripe, PayPal, Paddle, Resend, Telegram, Slack,
Gmail, Google Drive/Sheets/Calendar, Notion, Airtable, OpenAI, Anthropic, Google
Maps, Analytics… — the way Lovable's Connectors work.

1. **Connect** a service once for the machine. Keys go to `secrets.yaml` (the
   same store as Admin → Kết nối), are checked against the service, and are never
   shown again — only a mask. Google connectors sign in with your own OAuth client
   (`google-oauth`: Client ID/secret, redirect URI
   `https://<dashboard>/api/connectors/oauth/callback`).
2. **Enable** it on a project: `bomclaw.json` gets `"connectors": ["stripe"]`.
3. The project's code reads the keys as **environment variables**:
   - Preview: the dev server is started with them and restarts by itself when
     they change. Public values (publishable keys, GA id, Maps key) also as
     `VITE_<NAME>` / `NEXT_PUBLIC_<NAME>`.
   - Publish: Cloudflare — Worker secrets (`wrangler secret bulk`, needs
     `deploy.main`); a static site only gets public values at build time.
     Fly.io — app secrets (`flyctl secrets import --stage`).
   - `bomclaw connectors exec -- <cmd>` runs a command with them, without
     printing them.

## Three ways in, one store

| | |
|---|---|
| Dashboard | **Connectors** button in the editor title bar and the room header; Admin → Connectors |
| Chat | the bundled `connectors` plugin gives every agent `bomclaw mcp connectors`: `connectors_list`, `connector_guide`, `connector_connect`, `connector_verify`, `connector_enable`, `connector_disable`, `connector_disconnect` |
| Shell | `bomclaw connectors list|guide|connect|verify|enable|disable|disconnect|exec` |

Adding a connector: one entry in `internal/connectors/catalog.go` (fields,
category, guide for the agent) and a check in `verify.go`.

## Customer workspaces: connections and the connector gateway

The section above is the operator's own machine: keys in `secrets.yaml`, given
to a project's code by name. A customer workspace works differently — its
keys never reach its code or its agents (`internal/connectgw`,
`coord/connections.go`, `internal/vault`).

**Kinds of connection** (after Lovable):

| Kind | Account | Who makes it | Who may use it |
|------|---------|--------------|----------------|
| managed | BomClaw's: `email`, `search`, `read`, `storage` | on by plan | the workspace; charged in credit |
| workspace | the workspace's (Stripe, PayOS, Sheets…) | workspace owner/admin | shared with the workspace, or listed people/projects |
| personal | one person's (Gmail, Calendar, Drive, GitHub, Linear) | that person | only turns that person asked for — never others, schedules or apps |

**Keys** are pasted on the workspace page (Kết nối), sealed with AES-256-GCM in
`connector-vault.json` beside coord.db (`BOMCLAW_VAULT_KEY`, or a key file), and
never returned by any RPC, tool or page. The page shows what a check of the
account said.

**Calls** go through the connector gateway, which finds the connection the
caller may use, puts the key on the request, forwards, and logs the call
(no headers, no body; kept six months):

* from a sandboxed turn: `curl -H "Authorization: Bearer $BOMCLAW_TURN_TOKEN" "$BOMCLAW_CONNECT_URL/stripe/v1/customers"`
  — the path after the connector is the provider's own API path;
* from a published app's server code: `fetch(`${BOMCLAW_GATEWAY_URL}/stripe/…`, {headers: {Authorization: `Bearer ${BOMCLAW_APP_KEY}`}})`
  — only connectors the project enabled; refused from a browser.

**Managed connectors** (decided 2026-12-05): `POST /email/send` from the
workspace's verified domain (DNS records shown on the page) or
`no-reply@mail.bomclaw.org` with replies to the workspace owner, 0,1
credit/email, Free 20 / Pro 300 / Team 2.000 / Business 10.000 per day;
`GET /search?q=` 0,2 credit; `GET /read?url=` 0,05 credit, private addresses
refused; `PUT|GET|DELETE /storage/<key>` with the plan's quota, 1 credit per
GB-month. Their accounts are BomClaw's own secrets: `RESEND_API_KEY`,
`BRAVE_SEARCH_API_KEY` (in `secrets.yaml` or the environment).

**Agent tools** for a customer turn are served by the gateway over MCP/HTTP
(`/mcp/publish`, `/mcp/connectors`, `/mcp/business`), scoped by the turn's
token: a project argument can only name the workspace's own rooms. The
connector tools never take a key: `connector_connect` answers with the page
link.

**Publishing** a customer's project is hosted by BomClaw on its Cloudflare
account: install and build run in the workspace's sandbox, the upload runs in
a clean folder on the host, the Worker is named `ws-<workspace>-<project>`
on workers.dev, and it gets `BOMCLAW_APP_KEY` / `BOMCLAW_GATEWAY_URL` instead
of connector secrets; the build's minutes are charged. Preview (a dev server
on the host) is refused for customer projects until previews run sandboxed.

