# Business Object Platform (BOP)

Status: in progress, built phase by phase. Epic and child issues track each
engine; this file is the architecture they are reviewed against.

## Why

CRM, Ticket, HRM and Support are, underneath, the same four things repeated:
**objects** that hold data, **relationships** between them, **workflows** that
govern how they change, and **knowledge** that explains them. Hardcoding each
module rewrites those four every time. BOP builds them once as engines and
lets an admin define each application as metadata.

| Philosophy | Learned from | In BOP |
|---|---|---|
| Flexible data model: objects and attributes are data, not code | Attio | Universal Object Engine, Relationship Engine |
| A record has a context-specific life in a process | Attio Lists | Process Context Engine |
| Controlled change: states, transitions, guards | Jira | State Machine Engine |
| Accumulated organisational knowledge | Confluence | Knowledge Engine |
| Many ways to see the same data | Attio + Jira | View & Query Engine |
| Actors that execute work | — | AI Agent Engine (MCP) |
| Ship to infrastructure, governed by workflow | GitHub Actions | Pipeline Engine |

> Object is the entity, Workflow is the behaviour, Knowledge is the context,
> AI Agent is the actor, Pipeline is the road to infrastructure.

## Non-goal

A generic CRUD engine does not replace Jira or Attio. BOP gives every app the
same substrate, but leaves room for **domain logic**: transitions run guards
and actions in one transaction, attribute validation is typed, and every write
passes an authorization check. Where an app needs code (invoice numbering,
payroll rules) it plugs a Go hook into the transition/validation points rather
than forking the engine.

## Layers

```
 Human + AI agents        dashboard UI · gateway RPC · MCP tools · CLI
 ─────────────────────────────────────────────────────────────────────────
 Apps (metadata)          CRM · Project · HRM · Support   (templates/*.json)
 ─────────────────────────────────────────────────────────────────────────
 Pipeline Engine          on: transition/state/event → jobs DAG → runners
                          (deploy · infra · http · transition) → back to workflow
 View & Query Engine      filter/sort/group DSL → SQL; saved views
                          (table · board · timeline)
 State Machine Engine     workflows, transitions, guards, actions, events
 Process Context Engine   lists: a record's membership + stage in a process
 Knowledge Engine         notes/docs on records, activity timeline, FTS search
 Relationship Engine      typed, bidirectional record references
 Universal Object Engine  object types · attributes · records · validation
 ─────────────────────────────────────────────────────────────────────────
 Storage & Search         SQLite (bop.db, WAL) + FTS5
```

Every layer only calls the ones below it. The AI Agent Engine is not a layer:
it is the same API exposed as MCP tools, so an agent can do exactly what a
member can — through the same validation, workflow and permission checks —
and every change it makes is recorded with `actor = agent:<id>`.

## Decisions (open for review)

1. **Lives in bomclaw, package `internal/bop`.** It reuses workspaces,
   accounts, `gateway.Authorize`, the MCP server and the three agents instead
   of rebuilding them. It can be split out later; the package imports nothing
   from gateway.
2. **Own SQLite file, `bop.db`, beside coord.db.** Business data has its own
   volume and migration cadence; keeping it out of coord.db means a BOP
   migration never blocks the agents' coordination. Workspace ids are coord's.
   PostgreSQL (as in the reference diagram) is reachable later because all SQL
   is in one package; no storage interface is introduced before it is needed.
3. **Records store values as one JSON document** (`records.data`), validated
   in Go against the attribute definitions, queried with SQLite JSON functions.
   Chosen over EAV: one row per record reads and writes in one statement, and
   the query engine compiles filters to `json_extract`. Relationship values are
   *also* written to a `relations` table so both directions are indexable.
4. **Slugs are the API, ids are the storage.** Objects and attributes have a
   stable slug (`customer`, `email`) that metadata, queries and agents use.
5. **Status attributes owned by a workflow change only through transitions.**
   A plain `update` that touches them is rejected — this is the Jira lesson.
6. **Every write appends an event** (`events` table: who, what, before/after).
   The activity timeline, automation triggers and audit all read it.
7. **Apps are installable metadata bundles** (JSON): objects, attributes,
   workflows, lists, views. Installing is idempotent (upsert by slug).

## Engines

Each is a child issue of the epic; details live in the issue and in code docs.

- **Universal Object Engine** — `objects`, `attributes`, `records`. Attribute
  types: text, long_text, number, currency, checkbox, date, datetime, email,
  url, phone, select, multi_select, status, user, record (reference), rating.
  Options: required, unique, multi, default.
- **Relationship Engine** — `record` attributes with an optional inverse
  attribute on the target object; writes keep both sides in `relations`.
- **State Machine Engine** — `workflows` bound to an object's status
  attribute: states (with category todo/in_progress/done), transitions with
  guards (required fields, allowed roles) and actions (set attribute, create
  related record, add note).
- **Process Context Engine** — `lists` over one object, `list_entries` with
  their own attribute values and stage (a customer is a lead in "Sales 2026"
  and a renewal in "Q3 renewals" at once).
- **Knowledge Engine** — `notes` attached to records, `@record` mentions as
  backlinks, the activity timeline from `events`, FTS5 search across records
  and notes.
- **View & Query Engine** — a JSON filter DSL (and/or, eq, neq, contains,
  gt/lt, in, is_empty, relation paths up to 3 hops such as
  `customer.rep.region`, each hop a nested EXISTS over `relations`) compiled
  to parameterised SQL; sorting follows single-valued paths too; `views`
  save filter + sort + group + layout.
- **Pipeline Engine** — CI/CD after GitHub Actions. A pipeline names its
  triggers (`on`: a transition, a state entered, `record.created`), a DAG of
  jobs (`needs`, `uses`, `with`, `timeout`), `outputs` written back onto the
  record and `on_success` / `on_failure` transitions. Runs are queued in the
  triggering transaction (outbox) and executed by `Store.Work` in the
  dashboard process, outside any transaction. Runners: `http` and
  `transition` are built in; the gateway registers `deploy` (EnvManager:
  Cloudflare / Fly / AWS / Vercel, announced in the project room) and `infra`
  (pm2 apps inside the project folder). Both refuse a project room of another
  workspace, and there is deliberately no `shell` runner: pipeline metadata is
  written by workspace admins and must not become code execution on the host.
  The approval gate is the triggering transition's guard (GitHub's
  environment protection rules). A run interrupted by a restart is failed,
  never silently re-run.
- **AI Agent Engine** — MCP tools (`bop_schema`, `bop_query`, `bop_create`,
  `bop_update`, `bop_transition`, `bop_note`, `bop_search`).

## Permissions

Four layers, outermost first: workspace (nothing crosses it), role (owners
and admins see and change everything in their workspace, and alone change
the schema), the object's `access` policy, and restrictions on one record or
page.

- `access` sets, per action (`read`, `write`, `create`, `delete`), `all`
  (default), `own` (records you created or that name you in one of
  `owner_attrs`, user attributes) or `admins`.
- A record or note with restrictions (`SetRecordAccess` / `SetNoteAccess`,
  grants to `user:`, `agent:` or `role:` subjects at `view` or `edit`) is
  seen only by admins, its creator and the subjects granted; the object
  policy stops applying to it. A child page inherits its parent's
  restrictions when created. A note on a record follows the record unless it
  has restrictions of its own.
- One SQL predicate per alias (`vis`, `noteVis` in `access.go`) is used by
  every read: record reads, queries, aggregates and views, relation paths,
  search, backlinks, list entries, events and pipeline runs. A record you
  may not see is `not found`, never `forbidden`. Unique checks still count
  hidden records: a conflict says such a value exists.

## Apps

An app is a JSON bundle — `objects`, `workflows`, `lists`, `pipelines`,
`views` — installed by `InstallApp`: plain attributes first, `record`
attributes once every target object exists, then workflows, lists,
pipelines, views. Installing is idempotent, and apps sharing an object merge
into it (CRM and Support both bring Company). Unknown fields in a bundle are
an error, not ignored. Bundled in `internal/bop/apps/`:

| App | Shows |
|---|---|
| `crm` | Attio: company ↔ people; the deal's stage/value/owner live on the `sales` list entry |
| `support` | Jira: ticket workflow with a required resolution, an admin-only close, reopen |
| `hrm` | leave requests an agent may draft and submit but only a person approves (`actors: [user]`) |
| `release` | GitHub Actions: approve → `ship` pipeline (deploy → smoke `if:` URL) → live / failed |

## Surfaces

- **Dashboard RPC** `bop.*` (`internal/gateway/bop.go`): answered by the
  dashboard process, which holds the store and runs the pipeline worker.
  Every method is in `memberMethods` and `DetachedMethods` (added in one
  place, `bopMethods`, with a test). The actor is the caller's identity —
  workspace and role — and the store does all authorization.
- **Agents**: `bomclaw mcp bop`, brought to every agent by the bundled
  MCP-only `business` plugin. Its guidance is the server's initialize
  `instructions`, not a SKILL.md, so it costs nothing in the skills index.
- **Dashboard**: the Business pane (`/admin/business`, every member):
  saved views, objects and processes; table, board (dragging a card runs the
  workflow transition into that column), timeline and dashboard layouts; a
  record drawer with transitions, values, links, processes, notes, pipeline
  runs with job logs, activity and access restrictions.
- **CLI**: `bomclaw bop [--workspace id] apps|install|schema|query|get|create|update|transition|view|search|runs|run|work`.

## Not yet

- Automation rules beyond transition actions, `on_enter` and pipelines.
