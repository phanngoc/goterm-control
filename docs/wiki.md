---
title: Wiki
---

# Wiki

Every room has a wiki: plans, design docs, reports and, for a project with a
repository, a generated section that explains its code. Pages are rows in
coord.db (`wiki_pages`, every earlier version in `wiki_versions`), read the
same way by the dashboard, the agents and `bomclaw wiki`. Storage is
`internal/coord/wiki.go`; what follows is what the wiki knows beyond its pages
(schema v30, `internal/coord/wikiknow.go`, `internal/gateway/wikiknow.go`).

## Search

Full-text, FTS5 (`wiki_fts`) over each page's title and text. HTML pages are
searched by their text, not their markup. Accents are optional: `tim loi`
finds "tìm lỗi". All words must match; when no page has them all, any word
will do. The last word matches as a prefix, so results update while typing.

```bash
bomclaw wiki search --channel ch_x ngân sách quý
```

In the dashboard, the search box filters by title as you type, and from two
characters also lists **Trong nội dung** with the matching passage.

## Ask

**Hỏi wiki** answers a question from the room's wiki only. The pages search
finds are cut into sections by heading. The two sections of each page with the
most of the question's words, up to 12,000 characters in all, are numbered
and given to a one-shot model told to cite them as `[n]`. The answer links
each `[n]` to its page and heading. When nothing in the wiki matches, the
reply says so without calling a model.

The model is the backend session titles use (`bot.TitleBackend`: haiku with
an API key, else the agent's CLI). Ask is not charged to credits yet. Only
one question per person and room runs at a time, and each has a 90 second
limit.

## Links

`[[docs/arch]]`, `[[docs/arch.md|the design]]` and `[[Page title]]` link pages.
A target resolves in this order: the path as written, the path with `.md`
added, then a page of that title. A link to a page that does not exist yet is
shown red, and it works once that page is written. Each page ends with
**Được nhắc tới ở**, the pages that link to it (`wiki_links`, rewritten on
every save). Renaming a page rewrites the links that named its old path in
the pages that link to it. Each such page is saved as a new version by
`rename`. A link written as a title is left as it is.

```bash
bomclaw wiki links --channel ch_x --path docs/arch.md
```

## Diagrams

A ```` ```mermaid ```` block is drawn as a diagram, both in the dashboard
(mermaid 11.17.2, loaded only by pages that have a diagram) and on the hosted
page `/wiki/<room>/<page>`. In the editor, **Sơ đồ** in the `/` menu inserts
one.

## Pages that describe code

A page may say which files it describes: its **covers**. These are the files
passed with the save (`--covers a.go,b.go`, `wiki_write` `covers`) plus every
path the page cites in backticks or links (`` `internal/coord/wiki.go:120` ``)
that exists in the project folder. When the page is saved, it records the
commit the project is at. Later, when a commit has changed a covered file, the
page is marked as possibly out of date: a yellow dot in the tree, and a
banner listing the changed files. This is computed from the local checkout
with `git diff` and cached per commit.

```bash
bomclaw wiki stale --channel ch_x
```

Saving the page again records the new commit and clears the mark.

## The code section

**Sinh wiki Code** (or `bomclaw wiki code --channel ch_x`) gives an agent a
task to write `code/`. The pages are an overview, the architecture, one page
per main module, and testing. Every statement cites `path:line`, and each page
has mermaid diagrams and links to the other pages. The pages are saved with
`generated: code` and their covers. Only the room's managers may start it,
because it is an agent's work over the whole repository.

The project steers it from `bomclaw.json`:

```json
{ "wiki": { "code": "auto", "notes": "skip vendor/ and generated protobufs", "pages": ["Billing", "Sync engine"] } }
```

- `"code": "manual"` is the default: the section is written when someone asks.
- `"code": "auto"`: after every successful PROD publish, and every push to the
  default branch that GitHub reports, the generated pages that went out of
  date are given to an agent to refresh. A new refresh is not queued while
  another is still open.

`--refresh` (or **Giao agent cập nhật** on a stale generated page) refreshes
only the out-of-date pages.

A generated page can still be edited, but the next refresh may overwrite it.
Its history keeps every version.

## For agents

The bundled `wiki` plugin serves `bomclaw mcp wiki`:

| Tool | What it does |
|---|---|
| `wiki_list` | pages, with generated / out-of-date marks |
| `wiki_search` | full-text search with the matching passage |
| `wiki_read` | a page, or one `section` of it, and whether it is out of date |
| `wiki_write` | save a page with `covers`, `base_mtime`, `generated` |
| `wiki_backlinks` | links from a page and to it |

The room comes from the `channel` argument, else `$BOMCLAW_PROJECT` or
`$BOMCLAW_TASK_CHANNEL`, else the project folder the agent is in. A sandboxed
turn reaches it as `/mcp/wiki` through its egress proxy. There, the room is
always the turn's own, and passing another room's id is refused.

## RPC

All are ops of `channels.wiki` and pass `requireRoom` like the rest. The
exception is `code_gen`, which passes `requireManage`.

| op | params | returns |
|---|---|---|
| `search` | `q` | `results: [{path, title, format, snippet, updated_at}]`; matches in `snippet` are between `\u0002` and `\u0003` |
| `ask` | `q` | `answer`, `sources: [{n, path, title, heading, url}]` |
| `links` | `path` | `out: [{dst, label, title, exists}]`, `back: [{path, title}]` |
| `code_gen` | `refresh` | `task_id`, `title`, `message` |
| `save` | `covers` (optional) | as before |
| `read` / `list` | | as before, with `stale: {since, head, changed, commits}` and `generated` |
