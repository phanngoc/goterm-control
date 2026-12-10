---
title: Workspace agents
layout: default
---

<section class="doc-page">
<div class="doc-content" markdown="1">

# Agent riêng của workspace (coord v36)

<p class="lead">Owner và admin của một workspace tự thêm, sửa, xoá agent của mình trên trang <strong>Agents</strong>, chọn lõi (core) và model, viết hướng dẫn. Mỗi agent là một dòng trong <code>coord.db</code>, không phải một process: gateway giữ lease sẽ chạy turn cho nó, và nó nói với tư cách chính nó, trong thư mục riêng của nó trong cây thư mục của workspace.</p>

## Ba khái niệm tách nhau

| | Là gì | Ở đâu |
|---|---|---|
| **Agent** | Tên, `@handle`, lõi, model, hướng dẫn, bộ nhớ | `agents` (kind `hosted`, `workspace_id`) |
| **Core** | CLI chạy turn: Claude Code, Codex, Hermes, omp | `coord.Cores()` (`internal/coord/cores.go`) |
| **Runner** | Gateway đang chạy các agent | lease `hosted_runner` trong `meta` |

Các agent của máy (`bomclaw`, `bomclaw2`, `bomclaw3`) vẫn là gateway như trước,
kind `host`, và chỉ ở trong workspace của operator. `ListAgents` không bao giờ
liệt kê agent hosted.

## Quyết định của owner (2026-12-10)

1. Workspace khách mới chỉ có agent hosted, tạo sẵn một agent Claude mặc định
   (`@claude`). Bot hệ thống chỉ ở `w_default`; `auth.workspace_bots` mặc định
   rỗng.
2. Bộ nhớ native của CLI là riêng từng agent, nằm ở
   `<root>/<ws>/agents/<id>/`.
3. Gói giới hạn **số lượng** (`Plan.Bots`), không giới hạn lõi. Agent mặc định
   không tính. Hạ gói thì các agent mới nhất bị tạm dừng (`paused: over_plan`),
   không bị xoá.
4. Hướng dẫn (system prompt) chỉ owner/admin đọc được; server xoá trường này
   trước khi trả cho member.
5. Một lõi chỉ "ready" khi turn của nó chạy trong sandbox, gọi model qua egress
   proxy bằng pool của chủ máy, và ghi token vào trace (credit tính từ trace).
   Hiện chỉ Claude Code ready. Codex, Hermes, omp được liệt kê kèm lý do, và
   không bao giờ được khởi động.
6. Xoá agent là xoá mềm: trong 7 ngày còn khôi phục được, sau đó xoá hẳn thư
   mục và các dòng riêng tư.
7. Workspace không giữ key nào. Mọi turn dùng pool của chủ máy, trừ vào credit
   của workspace.

## Thư mục

```
<sandbox.root>/<workspace-id>/agents/<agent-id>/   0700
    home/          $HOME của CLI: ~/.claude với bộ nhớ, phiên của chính nó
    state/         thư mục state của lõi (CODEX_HOME, HERMES_HOME… khi có)
    transcripts/   <session>.jsonl các turn của nó
    logs/
```

Chỉ lấy các đường dẫn này qua `coord.Layout.AgentDirs(id)`, đừng tự ghép.
Sandbox của một turn hosted:

- mount cả cây của workspace như mọi turn khách;
- che `agents/` bằng một thư mục rỗng (bwrap `--tmpfs`, seatbelt `deny`);
- mở lại riêng `agents/<id>/` của chính agent đó.

Vì vậy agent này không đọc được bộ nhớ của agent khác cùng workspace.
Kiểm chứng bằng `TestDarwinHostedAgentsAreApart`.

## Một turn của agent hosted

1. Người dùng gõ `@claude` hoặc `@Claude` trong phòng của workspace `acme`.
   `resolveMentions` dịch handle thành `claude-acme`, chỉ trong workspace của
   phòng đó. Gõ `@claude-bbb` từ workspace khác thì không đánh thức ai.
2. `NotifyAgents` thấy đây là agent hosted, nên gọi gateway đang giữ lease thay
   cho nó (`/api/tasks/poke`). Gateway đó dùng `HostedRunner.Poke`.
3. `MentionWatcher` của agent tạo session `ch_<thread>_<agent>` gắn
   `session.Persona`, rồi đưa qua turn engine của gateway.
4. `billing.Plan` và `Apply` đặt sandbox scope. Client Claude chạy sandbox với
   `Scope{Agent: <id>, Hosted: true}`, thêm phần "Who you are" cùng hướng dẫn
   vào system prompt (`chat.PersonaPrompt`).
5. Trace ghi `agent_id = <id>`, transcript ghi vào `agents/<id>/transcripts/`,
   và credit trừ vào workspace qua `settleTokens` như mọi turn.

Task cũng đi lối tương tự. Mỗi agent có một `taskrunner` riêng, với
`Config.Persona`, và claim bằng `ClaimTaskHosted`: task giao đích danh cho nó,
hoặc việc chưa giao của chính workspace nó. Nó không bao giờ lấy hàng đợi của
operator.

## Runner và lease

Mọi gateway có `sandbox.enabled`, `provider: claude` và trả lời mention đều chạy
`HostedRunner`, nhưng chỉ gateway giữ lease (90 giây, gia hạn mỗi 20 giây) mới
chạy các agent. Gateway giữ lease tắt thì nó nhả lease, và gateway khác nhận
lại trong vòng một tick. Mỗi lượt quét, runner làm ba việc:

- dọn các agent đã hết hạn trong thùng rác;
- khởi động agent mới, cập nhật persona của agent vừa được sửa, dừng agent đã
  xoá hoặc bị tạm dừng;
- cập nhật `last_seen_at` (chấm xanh trên trang Agents).

Kiểm tra: `grep "hosted:" ~/.bomclaw/logs/gateway.err.log`.

## RPC

| Method | Ai |
|---|---|
| `workspace.agents` | Mọi thành viên; member không nhận `system_prompt` và không thấy thùng rác |
| `workspace.agent_save` | Owner/admin. Không có `id` là tạo mới (kiểm tra trần gói); có `id` là sửa |
| `workspace.agent_delete` / `agent_restore` / `agent_purge` | Owner/admin |
| `workspace.cores` | Mọi thành viên |

Cả sáu method nằm trong `memberMethods` và `DetachedMethods`
(`internal/gateway/hostedagents.go` `init`). Workspace mặc định không có agent
hosted; agent ở đó là gateway (`docs/adding-an-agent.md`).

## Chưa làm

- Các lõi codex, hermes và omp: cần đường sandbox, proxy và ghi token vào trace
  cho từng lõi (`docs/design/byo-agents.md` §5).
- Egress proxy chỉ đổi key, không tự đếm token. Một lệnh `curl` gọi thẳng API
  từ trong sandbox có thể đi qua mà không bị tính tiền. Phần đo ở phía proxy
  còn để mở.

</div>
</section>
