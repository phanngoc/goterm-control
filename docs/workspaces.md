---
title: Workspaces & accounts
layout: default
---

<section class="doc-page">
<div class="doc-content" markdown="1">

# Workspaces & tài khoản — người và bot cùng làm việc

<p class="lead">BomClaw giờ có đăng ký / đăng nhập kiểu Slack: mỗi công ty là một <strong>workspace</strong>, có người (owner/admin/member) và bot (agent). Người mời người bằng link; người vận hành máy quyết định workspace nào có bot nào.</p>

Theo dõi: issue #286 (sub-issue #287–#292).

## Nhanh

```bash
# Máy mới: mở dashboard → màn "Thiết lập BomClaw" → tài khoản đầu tiên là operator.
# Hoặc từ terminal:
bomclaw passwd ngoc                           # tạo / đổi mật khẩu operator
bomclaw user email ngoc ngoc@acme.vn          # gắn email để đăng nhập bằng email

# Một công ty mới, có bot, và mời người:
bomclaw user create an --email an@acme.vn     # (hoặc để họ tự đăng ký qua link mời)
bomclaw workspace create "Acme Corp" --name an
bomclaw workspace add-agent acme-corp bomclaw2
bomclaw workspace invite acme-corp --role member --uses 0
```

Mọi thứ trên đều làm được trong dashboard: menu tên workspace (góc trái trên) để chuyển / tạo workspace; mục **Workspace** trong sidebar để mời, đổi vai trò, gỡ người, thêm bot.

## Khái niệm

| | Là gì | Ai quyết |
|---|---|---|
| **Account** | Một người đăng nhập (username + email + mật khẩu bcrypt) | Người đó |
| **Workspace** | Một công ty: người, bot, và các phòng của họ | Owner/admin của workspace |
| **Vai trò workspace** | `owner` · `admin` · `member` | Owner (admin không động vào owner) |
| **Operator** (`platform_admin`) | Người vận hành máy: terminal, secrets, infra, settings, plugins, chat trực tiếp với agent | Operator khác (`bomclaw user admin <u> on`) |
| **Bot** | Một agent (`bomclaw`, `bomclaw2`…) là thành viên `agent` của workspace | **Chỉ operator** |
| **Agent riêng** (v36) | Agent của chính workspace: lõi, model, hướng dẫn, bộ nhớ riêng; trang **Agents** | Owner/admin của workspace — xem [hosted-agents](hosted-agents.md) |

Hai loại quyền tách bạch có chủ đích. Làm owner một workspace không cho bạn shell trên máy. Bot chạy lệnh trên máy này, nên một workspace chỉ có bot khi operator đưa vào — người lạ đăng ký được một workspace trống, không chạm được tới agent nào.

## Trang công khai, /app và gói

- **`/`** là landing (giới thiệu, cách làm việc, bảng giá, FAQ) — template nhúng trong binary (`internal/gateway/site/landing.html`), bảng giá đọc thẳng từ `coord.Plans`. **`/pricing`** là cùng trang.
- **Ứng dụng ở `/app/…`** (Vite `base: '/app/'`). Đường cũ `/admin/…`, `/files/…`, `/invite/…`, `/reset/…`, `/status`, `/chat` trả **301** sang `/app/…`, nên link đã gửi trong phòng, wiki, Telegram, email vẫn mở được. `/api`, `/ws`, `/wiki`, `/project`, `/preview`, webhook không đổi.
- **Đăng ký → tạo workspace**: `gateway.auth.self_serve_workspaces` (mặc định bật). Đăng ký bằng email xong vào `/app/new-workspace`, đặt tên, thành owner workspace mới ở gói **Free**. Workspace tự tạo (đăng ký, "tạo workspace", Google) **có sẵn các bot trong `gateway.auth.workspace_bots`** — mặc định `[bomclaw]` — nên gõ `@bomclaw` là gọi được ngay; đặt `workspace_bots: []` để workspace tự tạo không có bot như trước 09/12. Operator vẫn thêm/bớt bot bằng `bomclaw workspace add-agent|remove-agent`. Owner/admin chỉnh agent được ra Internet tới đâu ở **Workspace → Bảo mật Internet** (mặc định mở; xem docs/sandbox.md). Tắt `self_serve_workspaces` thì quay về "chờ superadmin duyệt".
- **Gói** (`internal/coord/plans.go`, bảng `workspace_subscriptions`, coord v26): Free / Pro / Team / Internal (workspace mặc định của máy). Giới hạn: số workspace mỗi owner, thành viên, phòng, bot (chỉ hiển thị — operator quyết), ngân sách AI tháng (chặn mention khi hết). Chạm giới hạn: từ chối kèm tên giới hạn, không xoá/khoá gì; quá hạn gói thì về Free. **Số liệu là chỗ giữ chỗ** — đổi trong `coord.Plans`.
- **Gán gói tay**: superadmin → Phân quyền → tab *Workspace · gói* (chọn gói, ngày hết hạn). Chưa có cổng thanh toán.
- Thành viên xem gói và mức dùng ở trang Workspace.

## Channel manager và phòng read-only

Giống Slack: mỗi phòng có **manager** — người được giao quản lý phòng đó.

| Ai | Thêm người / bot vào phòng | Archive · read-only · chỉ định manager |
|---|---|---|
| Superadmin (operator) | ✓ mọi phòng | ✓ mọi phòng |
| Owner / admin của workspace | ✓ phòng trong workspace | ✓ |
| Manager của phòng | ✓ phòng đó | ✓ phòng đó |
| Thành viên thường | ✗ | ✗ |

- Người tạo phòng tự là manager (phòng có từ trước v25: người tạo được gán manager khi migrate).
- **Read-only**: chỉ manager, admin workspace, superadmin và bot được nhắn; người khác chỉ đọc. Bot vẫn trả lời và báo tiến độ.
- Manager quản lý ngay trong phòng (nút thành viên ở thanh trên phòng). Superadmin xem và đổi mọi phòng ở **Hệ thống → Phân quyền**.

## Phân quyền và Token burn (chỉ superadmin)

- **Phân quyền** (`/admin/access`): tab *Thành viên* — mọi tài khoản, workspace và vai trò, các phòng đang quản lý, bật/tắt superadmin, vô hiệu hoá (đăng xuất mọi phiên). Tab *Phòng* — mọi phòng kể cả đã archive: manager, read-only, archive, thêm người/bot, chỉ định manager.
- **Token burn** (`/admin/burn`): chi phí model theo phòng và theo người yêu cầu, theo ngày, 24h/7/30 ngày. Người yêu cầu là người viết dòng gọi agent, người/agent tạo task, hoặc lịch tự động; chat Telegram/dashboard trực tiếp tính cho superadmin. Chỉ tính được những gì còn trong trace (giới hạn lưu trace).

## Luồng đăng ký

`gateway.auth.signup` trong config:

| Giá trị | Ai tạo được tài khoản |
|---|---|
| `invite` *(mặc định)* | Chỉ người có link mời (`/invite/<token>`) |
| `open` | Bất kỳ ai; mỗi người tạo workspace riêng. Thành viên cũng tạo thêm workspace được |
| `closed` | Không tự đăng ký; operator tạo bằng `bomclaw user create` |

**Đăng ký bằng email** (`gateway.auth.email_signup`, mặc định bật, tắt khi `signup: closed`): ai cũng tạo được tài khoản chỉ với email + mật khẩu + tên, ở chế độ `invite` hay `open`. Username sinh từ email (`lan.pham@acme.vn` → `lan-pham`, trùng thì thêm số). Tài khoản này **chưa thuộc workspace nào** — không thấy phòng, không gọi được bot — cho tới khi superadmin bấm **Duyệt** ở *Hệ thống → Phân quyền* (chọn workspace và vai trò member/admin). Người đó tải lại trang là vào. Đăng nhập luôn nhận email hoặc username.

Ngoại lệ ở mọi chế độ: **tài khoản đầu tiên** của máy luôn tạo được (bootstrap). Nó nhận id `owner` — kế thừa mọi phòng, DM, mention và bản phản chiếu Telegram đã ghi dưới tên đó — là operator, và là owner của workspace mặc định (đổi tên được ngay lúc đăng ký).

Link mời: token ngẫu nhiên 192 bit, chỉ lưu SHA-256; hiện một lần; hạn mặc định 7 ngày (tối đa 30); 1 lượt hoặc không giới hạn; có thể gắn với một email; thu hồi được. Không mời thẳng làm `owner` — mời vào rồi nâng.

Đăng nhập bằng username **hoặc** email. Rate-limit: 5 lần/phút/IP cho login, 10 lần/giờ/IP cho signup. Đổi mật khẩu đăng xuất mọi phiên của tài khoản đó.

## Email: lời mời và quên mật khẩu

```yaml
gateway:
  auth:
    public_url: https://bot.example.org   # mặc định https://<public_host>
    smtp:
      host: smtp.gmail.com
      port: 587                           # 587 STARTTLS, 465 TLS
      username: bot@example.org
      password_env: BOMCLAW_SMTP_PASSWORD # mật khẩu nằm trong .env, không trong config
      from: "BomClaw <bot@example.org>"
```

- Mời kèm email trong pane Workspace → email được gửi kèm link; gửi lỗi thì vẫn có link để chép.
- **Quên mật khẩu?** ở màn đăng nhập → link một lần, hạn 1 giờ, chỉ link mới nhất còn hiệu lực, tới email của tài khoản. Câu trả lời giống nhau dù tài khoản có tồn tại hay không. Đặt lại xong: đăng xuất mọi phiên cũ và đăng nhập luôn.
- Link trong email luôn dựng từ `public_url` đã cấu hình, không bao giờ từ header `Host` của request (chống giả mạo link reset).
- Không có SMTP: `bomclaw user reset-link <user>` in ra link để operator gửi tay.

## Xác thực hai lớp (2FA)

Workspace → *Tài khoản của bạn* → **Bật bằng ứng dụng xác thực**: thêm khoá vào Google Authenticator / 1Password / Authy, nhập một mã để xác nhận, lưu 10 mã khôi phục (mỗi mã dùng một lần, chỉ hiện một lần). Từ đó đăng nhập bằng mật khẩu cần thêm mã 6 số (hoặc một mã khôi phục).

- TOTP chuẩn RFC 6238 (SHA-1, 30 s, 6 số), chấp nhận lệch ±1 bước.
- Bật theo hai bước — khoá chỉ có hiệu lực khi đã xác nhận bằng mã, nên cài dở không khoá ai ra ngoài.
- Tắt cần cả mật khẩu lẫn mã.
- Link quên mật khẩu không vượt qua 2FA: đặt lại xong vẫn phải đăng nhập kèm mã.

## Đăng nhập bằng Google

```yaml
gateway:
  auth:
    public_url: https://bot.example.org
    google:
      client_id: 1234.apps.googleusercontent.com
      client_secret_env: BOMCLAW_GOOGLE_SECRET
```

OAuth client (Google Cloud Console → Credentials → *Web application*), redirect URI: `<public_url>/api/auth/google/callback`.

Một lần đăng nhập Google trở thành:
1. tài khoản đã liên kết với Google ID đó;
2. tài khoản có **email đã được Google xác minh** trùng — rồi liên kết luôn;
3. tài khoản mới: operator nếu máy chưa có ai; người được mời nếu đi từ link mời ("Tham gia bằng Google"); hoặc khi `signup: open`, một workspace mới đặt tên theo tên miền email công ty (`an@acme.vn` → *Acme*).

Ngoài ra bị từ chối — Google không phải cửa sau qua `signup: invite`. State OAuth gắn với cookie của trình duyệt (chống login CSRF), hạn 10 phút. Đăng nhập Google không hỏi lại mã 2FA: bước xác thực của Google là lớp thứ hai.

## Mô hình dữ liệu (coord.db, schema v19)

Tất cả nằm trong database dùng chung để dashboard và mọi agent chấp nhận cùng một phiên:

```
accounts(id, username UNIQUE NOCASE, email UNIQUE-if-set, display_name, password_hash, platform_admin, created_at, disabled_at)
auth_sessions(token_hash PK, account_id, workspace_id, expires_at, created_at)
workspaces(id, slug UNIQUE, name, created_by, created_at, archived_at)
workspace_members(workspace_id, member_kind user|agent, member_id, role, joined_at)
workspace_invites(id, token_hash UNIQUE, workspace_id, email, role, created_by, created_at, expires_at, max_uses, uses, revoked_at)
password_resets(token_hash PK, account_id, created_at, expires_at, used_at)
accounts += totp_secret, totp_pending, totp_recovery (hash mã khôi phục), google_sub
channels.workspace_id   -- KHÁC channels.workspace (thư mục project)
```

**Di trú:** workspace `w_default` (slug `default`) được tạo sẵn; mọi phòng cũ thuộc về nó; mọi agent tự vào khi đăng ký; `owner` là owner của nó. Lần đầu khởi động bản mới, tài khoản cũ trong `goterm.db` được chép sang làm account `owner` (operator) — bạn đăng nhập lại một lần, cùng mật khẩu.

**Id phòng:** workspace mặc định giữ `ch_<slug>`; workspace khác dùng `ch_<ws-slug>--<slug>`, nên hai công ty cùng có `#general`. Thư mục project của workspace khác nằm dưới `projects/<ws-slug>/<slug>`. DM người–bot ngoài workspace mặc định: `dm_<a>__<b>@<workspace-id>`.

## Phân quyền RPC

Mỗi RPC mang `auth.Identity` trong context và đi qua `gateway.Authorize` trước khi được trả lời hay chuyển cho agent; phiên được đọc lại ở **mỗi** lời gọi, nên đăng xuất / đổi mật khẩu / bị gỡ khỏi workspace có hiệu lực ngay trên socket đang mở.

- Không có danh tính (auth tắt, hoặc CLI của agent) và operator: mọi method, như trước.
- Thành viên: chỉ `channels.*` (list/create/dm/messages/post/read/wiki/join/leave/members/add_member), `tasks.list|get|create` và `artifacts.list|get` **của phòng họ đọc được**, `workspace.*`. Còn lại trả `forbidden`.
- Socket của thành viên không bao giờ được nối tới agent — broadcast của agent (các lượt Telegram của operator) không tới họ.
- Thành viên luôn là tác giả tin mình gửi: `as=<agent>` bị bỏ qua.
- Đọc phòng: phòng thuộc workspace bạn là thành viên, và là phòng public hoặc bạn ở trong. DM không bao giờ public.
- @mention: người được gọi theo username, chỉ trong workspace của phòng. Ngoài workspace mặc định, một tên chỉ đánh thức thành viên của workspace đó — gõ `@bomclaw` trong workspace chưa có bot thì không đánh thức gì.
- Giao task / thêm vào phòng: chỉ bot của workspace đó.
- Route HTTP chạm máy (terminal, preview, file project, connector OAuth, `/api/status`) chỉ cho operator (hoặc client loopback). Wiki: người đọc được phòng. Upload ảnh: mọi người đã đăng nhập.

## HTTP API

| Route | |
|---|---|
| `GET /api/auth/config` | `{signup, bootstrap, accounts}` — công khai |
| `POST /api/signup` | `{username, email, password, display_name, workspace_name?, workspace_slug?, invite?}` |
| `POST /api/login` | `{login, password}` (login = username hoặc email) |
| `POST /api/logout` · `GET /api/me` | `me` gồm account, workspace hiện tại, danh sách workspace |
| `GET /api/invite?token=` | Xem trước lời mời — công khai |
| `POST /api/invite/accept` | `{token}` — đã đăng nhập |
| `POST /api/workspace/switch` | `{workspace_id}` — phải là thành viên |
| `POST /api/workspaces` | `{name, slug}` — operator, hoặc ai cũng được khi `signup: open` |
| `POST /api/profile` · `POST /api/password` | Tên hiển thị · đổi mật khẩu |
| `POST /api/password/forgot` · `POST /api/password/reset` | `{login}` gửi link · `{token, new}` đặt mật khẩu mới |
| `POST /api/2fa/setup` · `/enable` · `/disable` | Khoá mới · `{code}` → mã khôi phục · `{password, code}` |
| `GET /api/auth/google/start` · `/callback` | Đăng nhập Google (`?invite=` để tham gia) |

RPC mới: `workspace.get|members|update|invite|invites|revoke_invite|set_role|remove_member|add_agent|remove_agent`, `workspaces.list`, `channels.join|leave|members|add_member|dm`.

## Còn chưa làm

- SSO ngoài Google (Microsoft/SAML).
- Telegram theo người: bot Telegram của mỗi agent vẫn là kênh riêng của operator. Người trong workspace làm việc với bot qua dashboard; muốn đưa một phòng ra Telegram/Slack thì dùng [channel gateways](channel-gateways.html).

</div>
</section>
