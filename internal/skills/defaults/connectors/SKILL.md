---
name: connectors
description: 'Use when an app needs Stripe, email, Gmail, AI…: named connections (connection_* tools). NOT for: deploy keys.'
---

# connectors

A workspace keeps its accounts as **named connections** (`stripe-live`,
`stripe-test`, `resend-main`). A workspace admin makes them on the
Connections page — values go in once and are never shown again, not even to
you. A project **binds** a connection per connector and environment (`all`,
`preview`, `prod`). Code never holds a key: it calls BomClaw's connector
gateway, which puts the key on.

Tools (`bomclaw-connectors` MCP server):

- `connections_list` — the workspace's connections by name, which the project
  may use, what is bound where; BomClaw's own services (email, search, read,
  storage); connectors nobody connected yet.
- `connection_bind` — bind a connection shared with the project, for any env.
  Prefer a test connection for `preview` and the live one for `prod`.
- `connection_request` — ask an admin for a connection that does not exist
  (or is not shared with the project). Tell the person it is in the request
  inbox on the Connections page.
- `connection_guide` — how to call it from this turn and from the app.
- `connection_test` — does it work, which account, live or test.

`project` defaults to the project you are working in.

## The flow for "thêm thanh toán Stripe", "gửi email khi có đơn"…

1. `connections_list`. A `stripe-*` connection shared with the project?
   `connection_bind` it (`preview` → test, `prod` → live, or `all`). None?
   `connection_request connector=stripe why=…` and tell the person.
2. `connection_guide stripe`, then write the code:
   - server code (Worker `main` script, API route, Node server) calls
     `${env.BOMCLAW_GATEWAY_URL}/stripe/<API path>` with
     `Authorization: Bearer ${env.BOMCLAW_APP_KEY}`;
   - `/stripe/` reaches the connection bound for the env the app runs in;
     `/c/<name>/` reaches one connection by name;
   - only public values (a publishable key) are in the app's env, also as
     `VITE_…` / `NEXT_PUBLIC_…`.
3. Try it from your turn: `curl -H "Authorization: Bearer $BOMCLAW_TURN_TOKEN" "$BOMCLAW_CONNECT_URL/stripe/v1/…"`.
4. Preview restarts with a preview app key by itself. A PROD publish fails
   while a connector the project uses has no connection for prod.

## Rules

- **Never ask for a key in chat** and never write one into the project, a
  commit, a log or your answer. Keys are entered by people on the
  Connections page.
- Never call the gateway from browser code: the app key is a secret.
- Prefer test/sandbox connections until the person says live.
- A failing `connection_test`: say what the service answered; an admin
  rotates the key on the Connections page.
