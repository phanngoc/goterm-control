# Connections (coord v37)

One model for every workspace, the operator's `w_default` included. It
replaces the operator's `secrets.yaml` → environment-variable path for
project connectors. See also `docs/connectors.md` (the gateway, managed
connectors, app keys), which this extends.

## What a connection is

A row in `connector_connections` with its values sealed in the vault
(`internal/vault`), never in coord.db and never returned by any RPC.

| field | meaning |
|---|---|
| `name` | what agents, apps and bindings use: `stripe-live`. Suggested as `<connector>-<mode>` (mode from the key's prefix, then from what verify says: live / test / main), numbered when taken; unique per workspace; renamable; may not be a connector id |
| `kind` | managed · workspace · personal (unchanged) |
| `share` | private · workspace · list (`share_with`: projects and people) |
| `is_default` | the connector's connection when a project binds none (first one made) |
| `delivery` | `proxy` (default: the gateway puts the key on) · `env` (admin only: raw non-public values become the app's secrets at publish; logged as `reveal_env`) |
| `rotated_at` | last time its values were replaced |

Workspace owners and admins make, share, rotate, rename, disable and delete
the workspace's connections; anyone makes their own personal ones.

## Bindings

`connection_bindings(channel_id, env, connector, connection_id)`, env one of
`all | preview | prod`. A connection can be bound only when it is active,
not personal, and shared with the project.

Resolution (`coord.ResolveConnection`), for a scope with its env:

1. a ref that is a connection's **name** → that connection, if the scope may use it;
2. a **connector** id → the project's binding for the env, then its `all` binding,
   then the workspace default, then `UsableConnection`'s ranking
   (personal for its owner > default > workspace > managed).

Envs: a turn and a Preview resolve in `preview`; a published app's key in
`prod` (`app_keys.env`; old keys count as prod).

## Who gets what

| caller | holds | reaches |
|---|---|---|
| agent turn (sandboxed or the operator's on the host) | `BOMCLAW_TURN_TOKEN`, `BOMCLAW_CONNECT_URL` | `/connect/<connector or name>/…`, `/connect/c/<name>/…` |
| Preview (operator projects) | a preview `BOMCLAW_APP_KEY`, `BOMCLAW_GATEWAY_URL` (local dashboard), public values, delivery=env values | `/gw/…` |
| PROD app | a prod `BOMCLAW_APP_KEY`, `BOMCLAW_GATEWAY_URL` (public origin), public values (build), delivery=env values (secrets) | `/gw/…` |

A PROD publish fails (a Preview starts, and says so in its log) when a connector the project uses
— in `bomclaw.json` `"connectors"` or bound — has no connection for that env.
The gateway limits forwarded calls to 300 a minute per connection.

## Agents

MCP server `bomclaw-connectors` (`/mcp/connectors` in a sandbox, `bomclaw mcp
connectors` on the host): `connections_list`, `connection_guide`,
`connection_bind` (any env, any shared connection — PROD publish still waits
for `agent_prod_approval`), `connection_request` (the admins' inbox),
`connection_test`. None takes or shows a value.

## Log and inbox

`connection_events`: create, rotate, rename, share, default, delivery, bind,
unbind, disable, enable, delete, reveal_env, request — actor and actor kind
(person, agent, system), never a value. `connection_requests`: open, done
(closed when a connection for the connector is made), declined.

## CLI

`bomclaw connections list|catalog|guide|create|rotate|rename|default|bind|unbind|test|delete|requests|events`
(`--workspace`, default `w_default`). `connectors exec` is gone.

## Google sign-in

`/api/connectors/oauth/start?id=<connector>&project=<ch>` makes a connection
in the signer's workspace — personal for Gmail, Drive and Calendar, the
workspace's for Sheets (admins only). The client is the workspace's own when
an admin added a "Google OAuth client" connection (`google-oauth`, private,
never callable), else BomClaw's (the hidden `google-oauth` entry in the
machine's secrets). The connection remembers which client issued its refresh
token (`_OAUTH_CLIENT` in its vault values) and always refreshes with that
one. The Connections page shows the redirect URI a workspace's own client
must list.
