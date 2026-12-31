---
title: Ship engine
---

# Ship engine

How a project gets to PROD, stays there, and comes back when a release is bad.
It sits under everything that publishes — the dashboard's Publish button, the
agents' `publish` tool, `bomclaw env deploy`, a Business pipeline's `deploy`
job, a GitHub push — and learned its shape from Coolify: a deployment queue
with a history, builds from a commit, a health gate, rollback, previews per
pull request, variables per environment, and a monitor. The providers
themselves are in [environments](environments.md).

## The ledger is the queue and the lock

Every publish, rollback and preview is one row in `deployments` (coord.db):
who asked and how, which commit, where the files came from, the provider's
version id, the health check's verdict, the log.

- **One queue.** Whoever wants a deploy inserts a row and waits. The dashboard
  process serves the queue. When it is down, the CLI or the agent's tool that
  asked runs its own row, so `bomclaw env deploy` still works.
- **One lock.** A partial unique index allows one `running` row per project
  and slot. Two processes cannot publish the same project together; the
  second waits its turn. (Before, each process kept an in-memory flag, and the
  dashboard and an agent could deploy at once.)
- **A process that dies** stops beating; after 90 seconds its deployment is
  marked failed and the project is free again.
- A queued deployment can be cancelled at once; a running one at its next step.

```bash
bomclaw env history <channel>            # newest first
bomclaw env logs <channel> [--id dep_…]
bomclaw env cancel <channel> --id dep_…
```

In the dashboard: a room's Publish menu → **Môi trường** → **Deploys**.

## What is published: a commit

By default a publish is a clean checkout of `HEAD`, not the folder as it
stands — a half-finished edit does not reach PROD, and the ledger can name
exactly what is live. The checkout is a git worktree under
`<coord dir>/builds/<project>/<slot>`, reused between deploys so installed
dependencies survive; the working folder is never touched.

- Uncommitted files are **left behind**, and the room is told how many.
  `--dirty` (CLI), "kèm file chưa commit" (dashboard) or `include_uncommitted`
  (agent tool) publishes the folder as it is instead, and the ledger records
  that. `"source": "workdir"` in `bomclaw.json` makes that the project's default.
- Dependencies are installed in the checkout when its lockfile changed since
  the last deploy (`npm ci`, `pnpm install --frozen-lockfile`, …; override with
  `"install"`, or `"none"`).
- Untracked `.env*` files are copied from the project folder into the checkout.
- The database file is data, not source: it is always the project folder's.
- A folder that is not a git checkout, or whose `bomclaw.json` was never
  committed, is published as it is — and the log says why.
- So is a project whose commit cannot produce the site on its own: it serves
  a folder git does not hold and has no build command, or it has ignored
  files beyond the usual (dependencies, build output, caches, `.env`, the
  database) that its build may read. A clean checkout of such a project
  publishes a broken site that looks like a success, so its folder is
  published instead and the room is told what was missing. Commit those
  files to get commit builds, or set `"source": "workdir"` to say it is meant.
- `--commit <sha>` publishes another commit.

## Health gate and rollback

```json
"deploy": { "static": "dist", "health": { "path": "/healthz", "timeout": 60 } }
```

After the provider accepts a publish, the live URL has to answer (2xx/3xx, or
`"status"`, optionally `"contains"` some text) within `timeout` seconds. If it
does not, the deployment is **failed**, and PROD is returned to the last good
version automatically (`"rollback": false` to keep the broken one up).

A rollback is a deployment like any other:

```bash
bomclaw env rollback <channel>              # the version before the live one
bomclaw env rollback <channel> --to dep_…   # a named deployment
```

Asking twice goes two versions back; it does not flip between two. Where the
provider keeps versions (Cloudflare Workers, Vercel) the switch takes seconds
and builds nothing. Elsewhere (Fly.io, AWS) the older commit is rebuilt and
published again. Agents may roll back (`publish_rollback`), within the same
rules as publishing.

## GitHub: publish on push, a preview per pull request

Off unless the project asks:

```json
"deploy": { "auto": { "branch": "main" }, "previews": true }
```

```bash
bomclaw env github <channel>             # the webhook URL and secret
bomclaw env github <channel> --install   # create it on the repository
```

- A push to the branch queues a publish of that commit (fetched into the
  project's repository; the working folder is not moved).
- A pull request gets its own copy — `<name>-pr-<n>`, without PROD's domain or
  database, with the `preview` variables — and its address is written on the
  pull request in one comment that is kept up to date. Closing the pull request
  removes the copy.
- Every request must carry a valid `X-Hub-Signature-256` for the machine's
  secret. **A pull request from a fork is never built**: building runs its
  code here, beside the project's secrets.
- Previews need a provider whose copies bomclaw can delete: Cloudflare today.

## Variables per environment

A project's own settings, separate from the machine-wide connectors:

```bash
bomclaw env set <channel> API_URL=https://api.example --scope prod
bomclaw env set <channel> VITE_FLAG=on --build          # compiled into the bundle
bomclaw env vars <channel>
bomclaw env unset <channel> API_URL --scope prod
```

Scopes are `all`, `dev`, `preview`, `prod`; a scoped value wins over `all`.
`--build` puts it in the build's environment, `--runtime` (the default) hands
it to the running app: the dev server in DEV, Worker / Fly / Vercel secrets in
PROD. Stored in `project-env.json` beside coord.db, mode 0600.

## Watching PROD, and its data

- **Monitor.** A project with `health` is checked every minute. Three failures
  in a row say "🔴 PROD không trả lời" in its room; the first success after
  says "🟢". (`"monitor": false` to opt out.) What is checked is the last
  version published through bomclaw or, for a PROD that went out another way,
  the declared `domain` — that one only once it has been seen up, since a
  domain may be declared before anything is published there. The dashboard
  process does the checking, so it cannot report its own death.
- **Notifications.** `"notify": ["failure", "rollback", "down", "up"]` picks
  what the room hears; the default is everything but `start`.
- **Database copies.** Before `--with-db` replaces PROD's tables, PROD's
  database is exported to `<coord dir>/backups/<project>/`; if that fails,
  nothing is replaced. `"database": {"backup": "daily"}` also keeps copies on a
  schedule (14 are kept); `"off"` skips the copy, for a database the provider
  cannot export (D1 refuses ones with virtual tables).

```bash
bomclaw env backup <channel>
bomclaw env backups <channel>
bomclaw env restore <channel> <file> --yes   # backs up what is there first
```

## Decisions

1. The ledger in coord.db is the record of what shipped. A Business `release`
   record mirrors it: the pipeline's `deploy` job outputs `deployment`, `url`,
   `commit`, `version`, `health`.
2. PROD is built from a commit by default.
3. Publish-on-push is off by default; each project turns it on.
4. Automatic rollback is on when a project declares `health`.
5. Agents may roll back.
6. Self-hosting on a VPS (SSH, Docker, Caddy) is not built.

## Not verified against live providers

Cloudflare's version switch, Worker delete and D1 export, and Vercel's
promote, are tested against a mock of the API, not the real one.
