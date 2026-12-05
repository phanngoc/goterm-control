# Model router and AI credit

Customers never pick a model. Each turn is routed to one of three tiers and
charged in credit; people see the mode and the credit, never a model name.

| Tier | Default model | Effort | Used for |
|------|---------------|--------|----------|
| T0 | `claude-haiku-5-5` | low | titles, summaries, short questions, `#nhanh` |
| T1 | `claude-sonnet-5-5` | CLI default | everyday agent work: drafting, multi-step lookups, small edits, tasks, schedules |
| T2 | `claude-opus-5-5` | high (`max` for `#max`) | code with a repo attached, long research/analysis, `/goal`, a task's second attempt, "sai rồi / làm lại", `#kỹ` |

Code: `internal/router` (decision), `internal/billing` (one turn end to end),
`internal/coord/credits.go` (ledger), `internal/models/pricing.go` (API prices).

## How a turn is routed

1. **Keyword** in the message wins: `#nhanh` → T0, `#kỹ`/`#ky` → T2, `#max` → T2 at
   maximum effort with the plan's larger cap. The keyword is removed before the
   model sees the message. A keyword applies even where the router only watches.
2. **Room mode** set by the room's managers (Nhanh / Tự động / Kỹ).
3. **Rules** over free signals: kind of turn, length, files, repo attached,
   goal, attempt number, rework phrases.
4. **Classifier** (optional, `router.classifier: true`): the T0 model sorts a
   message the rules are unsure about; otherwise T1.
5. **Stickiness**: inside the one-hour prompt-cache window a conversation never
   steps down on its own — switching model rewrites the whole context at the new
   model's price. It steps up on escalation.
6. **Plan ceiling**: Free reaches T0 only.

Modes: `router.mode` for customer workspaces (default `on`),
`router.internal_mode` for the operator's own workspace and chats (default
`shadow`: decide and record, run the default model). Every decision is in the
turn's trace tags: `tier:`, `router.rules:`, `router.reason:`,
`router.keyword:`, `router.shadow`.

## Credit

* 1 credit = 1.000đ at sale.
* A run is charged its tokens at API list price × 26.300 × 1,6 ÷ 1.000, plus 0,1
  credit per minute of the turn (the sandbox slot). Which pool account served
  the turn does not matter.
* `SettleCredits` walks finished runs (model calls by tokens, turn roots by
  minutes), attributes each through the same logic as the token-burn page, and
  writes one ledger line per run — unique on `(run_id, kind)`, so three gateways
  settling at once is harmless. Each spend records how much came from the
  month's included credit and how much from bought credit.
* Plans: Free 30 trial credits (once), Pro 200/month, Team 1.000/month,
  Business 3.000/month; Internal is recorded, never refused.
* Before a turn: the workspace must hold at least the tier's p90 cost (from its
  last 30 days, or a default) capped at the turn cap. Otherwise the turn is
  refused with a line saying so.
* During a turn: a meter adds each API call's cost as it lands; at the cap
  (100 credits, 300 for `#max`) the turn stops and says to reply “tiếp”. A task
  stopped at its cap, or with no credit, waits on a person.
* Concurrency per workspace per agent: Free 1, Pro 2, Team 4, Business 8.
* The superadmin records packs bought in Phân quyền → Workspace (`admin.grant_credits`).

## Lessons taken

* Devin: sell one unit of effort (ACU), not tokens — credit includes minutes.
* Cursor: Auto picks the model; billing follows the routed model's price;
  running out never silently downgrades quality.
* LLMRouterBench: many routers do not beat a single strong model. Keep the
  router in shadow where in doubt and compare with `bomclaw bench`.
