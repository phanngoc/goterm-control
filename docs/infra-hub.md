# Hạ tầng: the platform in one page

`/app/infra/<tab>` replaces six sidebar pages that each held a piece of the
platform and linked to one another: Status, Infra (Cloud + this machine),
Kết nối (keys for the same four clouds Infra listed), Economics and Token
burn. None of them said what was wrong.

| Tab | Was | Holds |
|---|---|---|
| `overview` | Status | alerts, agents, machine, apps, cloud traffic, model spend (14 days), credit, then the agent cards and 24h numbers |
| `alerts` | — | every open alert, acknowledge, "Kiểm tra ngay", 7 days of resolved |
| `cloud` | Infra → Cloud **and** Kết nối | each provider's card carries its key form (`secrets.*`); services with keys and no card (Supabase) below |
| `machine` | Infra → Máy này | apps, LaunchAgents, ports |
| `credit` | — | every workspace's AI credit this month; add credit |
| `tokens` | Token burn | unchanged |
| `economics` | Economics | unchanged |

Old addresses (`/app/overview`, `/app/status`, `/app/economics`, `/app/burn`,
`/app/connections`, `/app/infra#machine`, and their `/admin/…` forms) open
the matching tab. **Connectors** stays separate: those are a workspace's app
connections (Stripe, Google…) bound per project, not the platform's keys.

## Alerts (coord v38, `system_alerts`)

The dashboard process runs `gateway.AlertsLoop`: every 2 minutes each source
is evaluated and `SyncAlerts` records the result. An alert's id is stable for
its condition (`prod:<room>`, `machine:app:<name>`…), so the same outage is
one row; an alert no longer found resolves, and one found again reopens. A
source whose check errors is left out of the sync, so its alerts do not flap.

| Source | Bad | Warn |
|---|---|---|
| `prod` | the ship monitor marked PROD down | |
| `schedule` | | failing ≥ 2 in a row, or turned off by its failures (the scheduler already told the owner) |
| `machine` | app errored/unsupervised, LaunchAgent broken, disk < 5% | app not answering, disk < 10% |
| `agent` | a gateway seen this week stopped checking in | |
| `cloud` | > 25% of 24h requests errors | > 5% errors, metrics unreadable |
| `credit` | a metered workspace is out | under 10% of its allowance (5 credits when it has none) |
| `credential` | a model key failed auth or expired | expires within 7 days |
| `turn_stalled` | | a turn streamed nothing and used next to no CPU for `turns.stall_notice_minutes` (30); its card says so too. Never killed: ■ Dừng (`gateway/stall.go`) |

Every gateway with a Telegram bot runs `gateway.AlertNotifier`: a bad alert
seen by evaluations at least 3 minutes apart is claimed (`ClaimAlertNotices`, an `UPDATE … RETURNING`,
so it is sent once) and sent to the owner, and its clearing is sent too.
Warnings stay on the page. RPCs: `infra.alerts {refresh?}`,
`infra.alert_ack {id}`, `infra.credits` — operator only, answered by the
dashboard process.

A Mac that sleeps does not stop the wall clock. An alert is announced only
when evaluations at least 3 minutes apart both saw it, and the first
evaluation after a long gap (the machine slept, or only dark-woke for
maintenance) leaves `agent`, `machine` and `prod` as they were: their
heartbeats and health checks are as old as the sleep. Before this, a
night's dark wakes sent "agent không chạy" for all three gateways.
