---
title: Project Variables
layout: default
---

<section class="doc-page">
<div class="doc-content" markdown="1">

# Project Variables

<p class="lead">The configuration of an app the agents build, per environment — and the line between what an agent does on its own and what waits for a person.</p>

A project's variables are its own settings: an API base URL that differs
between DEV and PROD, a feature flag, a public measurement id, a session
signing key. Credentials of a service (Stripe, Resend, a model provider) are
not project variables: the project enables a **connector** and the value
comes from the credential store at deploy time, one copy for the machine
(see `connectors.md`, `credential-pools.md`).

Since coord v29 they live in `coord.db` (`internal/projectvars`), not in
`project-env.json`; the first open imports that file once.

## Two kinds

| Kind | Who reads it | Stored | Shown |
|---|---|---|---|
| **config** | everyone on the project, agents included | plain | the value |
| **secret** | only the app | sealed under the vault key at once | a digest, never the value |

The model follows Fly.io (`fly.toml [env]` vs `fly secrets`), Lovable (Secrets
manager, write-only) and Laravel Cloud (custom variables vs Secrets Manager).

Each variable also has an environment (`all`, `dev`, `preview`, `prod`; an
environment's own value beats `all`) and where it goes:

- **build** — compiled into the browser bundle, so public by construction.
  A name starting `VITE_`, `NEXT_PUBLIC_`, `PUBLIC_`, `NUXT_PUBLIC_`,
  `EXPO_PUBLIC_`, `REACT_APP_` or `GATSBY_` is always a build value.
- **runtime** — handed to the running app: the dev server's environment in
  DEV, Worker secrets / Fly secrets / Vercel env in PROD.

## What is refused

- A **secret that is a build value** (or has a public prefix): it would ship
  to every visitor.
- A **build value that looks like a key** (`sk-…`, `sk_live_…`, `AKIA…`,
  `ghp_…`, a PEM private key…) or **is one of the credential store's keys**
  (matched by fingerprint, never by reading the value): use a connector.
- Names the platform sets: `BOMCLAW_*`, `PORT`, `BASE_PATH`, `HOME`, `PATH`.
- More than 100 variables per project.

## Agents and people

An agent never handles a secret's value.

- **It declares one**: `bomclaw env request <room> SESSION_SECRET --why "ký
  cookie" --scope prod [--required] [--generate hex32]`. Without
  `--generate`, the room is told and the Ship tab shows a slot a person fills
  in. With it, the server makes a random value nobody sees.
- **A required secret with no value stops a publish** of that environment
  before anything is built, saying which and why.
- **A person fills it** on Ship → Biến môi trường (or `bomclaw env set …
  --secret` from their own shell). Every change records who made it and
  whether that was a person or an agent (`actor_kind`).

### Production needs a person in customer workspaces

Each workspace has an agent production policy (`workspaces.agent_prod_approval`):

| Setting | Customer workspace | Operator's own (`w_default`) |
|---|---|---|
| default | agent publishes wait for a person | agents publish on their own |
| `required` | wait | wait |
| `off` | on their own | on their own |

Set it on the Ship tab or with `bomclaw env policy <room> --set required|off|default`
(people only). Under it:

- An agent's **PROD publish or rollback** files an approval through the
  approval gate (`coord.CheckApprovalIn`, rule `prod-publish`): announced in
  the room, good for that one action. Previews and dry runs are not gated;
  people are never gated.
- An agent's **change to a PROD (or `all`) config value** becomes a proposal
  (`project_var_proposals`) a person approves or rejects on the Ship tab or
  with `bomclaw env approve|reject <id>`; approving applies it as that person.
- **Áp ngay** (apply now) is a person's call.

## What PROD runs, and applying without a rebuild

Every deployment records its variables' names, kinds and digests
(`deployments.env_manifest`) — never values. The Ship tab compares PROD's
last good deployment with what is stored now and lists what changed.

- A changed **runtime** value can go out without a rebuild: **Áp ngay** /
  `bomclaw env apply <room>` pushes PROD's runtime values (Cloudflare:
  `wrangler secret bulk`; Fly.io: `flyctl secrets import`, which restarts the
  machines). Vercel bakes a deployment's environment into it: publish instead.
  A customer project's Worker never holds project secrets directly, so it
  changes on its next publish.
- A changed **build** value needs a publish.
- A **rollback** that switches to an older version says which secrets differ
  from what is stored now: that version runs with what it went out with.

## Commands

```bash
bomclaw env vars <room>                         # list (secrets as digests) + pending proposals
bomclaw env set <room> NAME=value --scope prod [--build] [--runtime] [--secret]
bomclaw env unset <room> NAME [--scope prod]
bomclaw env request <room> NAME --why "…" [--scope prod] [--required=false] [--generate hex32]
bomclaw env generate <room> NAME [--scope prod] [--method base64url32]
bomclaw env apply <room>                        # runtime values to PROD, no rebuild
bomclaw env approve|reject <proposal-id>        # people only
bomclaw env policy <room> [--set required|off|default]
```

</div>
</section>
