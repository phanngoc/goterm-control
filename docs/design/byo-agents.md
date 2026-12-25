# Research: Agent theo sở thích (BYO agent) — Hermes, OpenClaw, Codex, OpenCode trong sandbox của workspace

Ngày: 2026-12-08, cập nhật 2026-12-09. Trạng thái: research + thiết kế. P0 (vá cô lập)
đã merge vào `main` qua PR #364 và đã deploy trên máy dev (mục 8.4). P1–P5 chưa bắt đầu.

Câu hỏi: làm sao để một workspace chọn agent CLI nó thích (Claude Code, Codex,
OpenCode, Hermes Agent, OpenClaw, rồi "bất kỳ CLI nào" như Orca) mà memory và
dữ liệu của mỗi agent vẫn nằm trong workspace đó, và cả hệ thống đạt mức bảo
mật enterprise.

Nhãn nguồn: **[đo]** = chạy thử trên máy này; **[code]** = đọc trong repo;
**[doc]** = tài liệu chính thức; **[dw]** = DeepWiki/bên thứ ba, chưa kiểm.

## 1. Kết luận ngắn

1. **Đừng copy Orca nguyên khối.** Orca là app desktop cho *một* người, cô lập
   bằng git worktree, không cô lập process. Thứ đáng học là **adapter theo
   manifest**: mỗi CLI là một bản mô tả (lệnh chạy, cách đưa prompt, cách đọc
   sự kiện, thư mục state, biến credential), không phải một nhánh code.
2. **BomClaw đã có 80% phần khó**: registry `chat.Register` theo ModelAPI,
   sandbox mỗi turn (bwrap/sandbox-exec), egress proxy đổi turn token lấy
   credential thật, cây thư mục mỗi workspace. Thiếu một **đường sandbox
   chung cho mọi CLI** — hiện chỉ claude có (`intoSandbox` nằm trong
   `internal/claude`), nên codex và opencode từ chối mọi turn của khách
   (`chat.RequireUnsandboxed`).
3. **Cô lập memory = cô lập HOME + state dir theo (workspace, agent).** Cả 5 CLI
   đều để memory/session trong một thư mục đổi được bằng biến môi trường
   (`HOME`, `CODEX_HOME`, `HERMES_HOME`, `OPENCLAW_STATE_DIR`, XDG). Đặt thư
   mục đó trong `<root>/<ws>/agents/<agent>/` là đủ; không cần sửa CLI.
4. **Thứ tự**: codex + opencode trước (đã là backend, chỉ thiếu sandbox), rồi
   Hermes, rồi OpenClaw (bề mặt tấn công lớn nhất: gateway, kênh chat, ClawHub).
5. **Ba lỗ phải vá trước khi thêm bất kỳ agent nào** (mục 8): biến credential
   của codex lọt qua `TakeCredential`; uid mỗi workspace có thể trùng; HOME
   chung giữa các agent trong một workspace.

## 2. Học gì từ Orca

Orca (stablyai/orca, MIT, Electron) [dw, doc marketing]:

| Ý | Orca làm | BomClaw nên |
|---|---|---|
| Mỗi CLI một cấu hình | `TuiAgentConfig`: binary, lệnh, cách đưa prompt (argv / flag / stdin sau khi sẵn sàng), tín hiệu sẵn sàng [dw] | `AgentSpec` khai báo (mục 4), adapter Go chỉ còn parser sự kiện |
| Hai làn | PTY (terminal thô) và ACP (Agent Client Protocol, chat có cấu trúc) [dw] | Làn chính: headless + JSON (đã có). Làn "CLI bất kỳ": ACP, vì Hermes, OpenClaw, Codex (qua adapter) đều nói ACP |
| BYO subscription | Người dùng dùng login của chính họ, đổi account không logout [doc] | Credential `scope=workspace` (cột đã có, chưa dùng — mục 7) |
| Trạng thái agent | hook HTTP loopback + OSC 7501 trong luồng terminal [dw] | Không cần: JSON stream đã cho biết lúc xong |
| Cô lập | git worktree mỗi task; tự nhận "hai app vẫn tranh cổng, DB" | Mạnh hơn: sandbox process + mạng + uid; worktree chỉ là tiện ích bên trên |
| Account home mỗi agent | Claude config-dir, Codex home riêng mỗi account [dw] | Như vậy nhưng theo (workspace, agent) |

Orca không có câu trả lời cho đa người thuê: không audit log, không cô lập
process. Phần enterprise phải tự làm.

## 3. Hiện trạng (đã kiểm trong code)

- `chat.Client` + `chat.Register(api, factory)` [code `internal/chat/registry.go`]:
  thêm backend = một package + một dòng `init`.
- Claude: turn của khách chạy trong sandbox qua `mustSandbox`/`intoSandbox`
  [code `internal/claude/client.go:1011-1039`], hai hàm này *riêng của claude*.
- Codex, OpenCode: gọi `chat.RequireUnsandboxed` → từ chối mọi turn khách
  [code `internal/codex/client.go:117`, `internal/opencode/client.go`].
- Codex chạy với `--dangerously-bypass-approvals-and-sandbox` [code
  `internal/codex/client.go:439`]: đúng *khi* có sandbox bên ngoài, sai khi không.
- Sandbox: `HOME` của turn = `<root>/<ws>/home`, **một HOME cho mọi agent của
  workspace** [code `internal/sandbox/wrap_linux.go`, `--bind t.home /home/agent`].
- `TakeCredential` chỉ biết `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN`,
  `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CONFIG_DIR` và key vendor trong
  `providers.All` [code `internal/sandbox/sandbox.go:298`]. **Không biết
  `CODEX_ACCESS_TOKEN`, `CODEX_API_KEY`, `CODEX_HOME`** — chính là những biến
  `credentials.ApplyEnv` đặt cho codex [code `internal/credentials/pool.go:158-172`].
- Memory của operator không bao giờ vào turn khách [code `internal/bot/handler.go:749`,
  `internal/taskrunner/runner.go:629`]; memory chung của workspace đi qua
  `bomclaw note` scope `ws:<id>`.
- `credentials` có `scope`, `workspace_id` [code `internal/credentials/store.go:147`]
  nhưng mọi truy vấn dùng `workspace_id = ''`.

## 4. Kiến trúc đề xuất: AgentSpec + một đường sandbox chung

```
          chat.Client (mỗi CLI)                 sandbox.Manager (chung)
 ┌──────────────────────────────┐   PrepareAgent(spec, scope, argv, env)
 │ build argv từ AgentSpec      │ ─────────────────────────────────────┐
 │ parse stream (claude/codex/  │                                       ▼
 │   opencode/hermes/openclaw)  │   1. strip spec.CredentialVars → Credential
 └──────────────────────────────┘   2. state dirs = <ws>/agents/<agent>/…
                                    3. spec.ProxyEnv(addr, token): base URL → proxy
                                    4. bwrap/sandbox-exec như hiện tại
                                    5. egress: route theo spec.Upstream
```

`AgentSpec` (Go struct, đăng ký cạnh factory):

| Trường | Ý nghĩa | Ví dụ codex |
|---|---|---|
| `Bin` | tên binary, cài ở đâu (mount ro) | `codex` |
| `StateEnv` | biến → thư mục con trong agent home | `CODEX_HOME=state/codex` |
| `CredentialVars` | biến phải rút ra, không bao giờ vào sandbox | `CODEX_ACCESS_TOKEN`, `CODEX_API_KEY`, `OPENAI_API_KEY`, `CODEX_HOME` |
| `ProxyArgs/ProxyEnv` | trỏ CLI vào proxy | `-c chatgpt_base_url=…/codex/` hoặc `-c openai_base_url=…/v/openai` |
| `Upstream` | proxy route mới cần | `/codex/` → `chatgpt.com/backend-api/codex`, thêm `chatgpt-account-id` |
| `DisableFeatures` | tắt thứ trùng với BomClaw / rủi ro | messaging gateway, cron, auto-update, self-install skill |
| `Pin` | version + checksum được phép | `codex-cli 0.166.0` |

`intoSandbox` của claude trở thành một trường hợp của `PrepareAgent`, và
`chat.RequireUnsandboxed` chỉ còn cho CLI chưa có spec.

## 5. Từng agent

### 5.1 Codex (đã là backend) — P1

- Headless: `codex exec --json [resume <id>] -m <model> -` [code]. Có `-C/--cd`,
  `--ephemeral`, `--ignore-user-config`, `-c key=value`, `-p profile` [đo, `codex exec --help` 0.166.0].
- Trỏ vào proxy: binary có khoá config `chatgpt_base_url` và `openai_base_url`,
  header `chatgpt-account-id`, path `backend-api/codex`, biến `CODEX_ACCESS_TOKEN` [đo, grep binary].
  → Login ChatGPT: proxy giữ access token thật, CLI chỉ có turn token. Cần route
  `/codex/` mới trong `internal/egress` (header `Authorization: Bearer` + `chatgpt-account-id`).
  Hình dạng URL chính xác phải đo bằng một turn thật.
- State: `CODEX_HOME=<ws>/agents/codex/state` — thread store đi theo (hiện thread
  của khách nằm trong `CODEX_HOME` của operator nếu chạy được).
- Giữ `--dangerously-bypass-approvals-and-sandbox` *chỉ* bên trong sandbox của
  ta (đây đúng là trường hợp mà help nói "externally sandboxed").
- `--ignore-user-config` cho turn khách: không đọc `config.toml` của operator.

### 5.2 OpenCode (đã là backend) — P1

- Headless: `opencode run --format json [--session <id>] -m provider/model --dir <dir>` [đo help 1.18.30].
- State theo XDG: `XDG_DATA_HOME`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME` → trong agent home.
- Key vendor đã qua proxy (`vendorEnv`) nhưng opencode đọc base URL từ config:
  thêm `provider.<id>.options.baseURL` vào `OPENCODE_CONFIG_CONTENT` mà adapter
  đã ghi [code `internal/opencode/client.go:140`].
- Tắt `--share` (đẩy phiên lên opncd.ai): `"share": "disabled"` trong config.

### 5.3 Hermes Agent (Nous Research, MIT, Python) — P2

- Bản mới nhất v1.0.0, 2026-12-08 [doc releases]. Chưa cài trên máy này.
- Headless: `hermes chat --query-file - --format stream-json` (NDJSON, ngụ ý quiet),
  resume `-r <id>`; hoặc `hermes -z` chỉ lấy câu trả lời cuối [dw — phải đo].
  Có `hermes acp` [dw].
- State: `HERMES_HOME` (mặc định `~/.hermes`) [doc env reference] chứa
  `config.yaml`, `.env`, `auth.json`, `memories/MEMORY.md`, `USER.md`, `skills/`,
  `state.db` [dw]. → `HERMES_HOME=<ws>/agents/hermes/state`.
- Model qua proxy: `OPENAI_BASE_URL` + `OPENAI_API_KEY` (endpoint OpenAI-compatible)
  [doc], hoặc `ANTHROPIC_*`. Turn token làm key, proxy đổi.
- Tắt: `TERMINAL_ENV=local` (đã ở trong sandbox của ta — không cho docker/ssh/modal
  vì đó là thoát ra ngoài), không chạy `hermes gateway` (kênh nhắn tin của nó),
  không `API_SERVER_ENABLED`, không `--yolo` ngoài sandbox; cron của Hermes tắt,
  dùng `bomclaw schedule`. Tool gateway của Nous Portal (browser, image) đi ra
  host ngoài allowlist → tắt hoặc thêm vào allowlist có ý thức.
- Lịch sử bảo mật gần [doc GitHub advisories]: GHSA-8hwc-9vw4-p6q9 (High,
  2026-12-02, người dùng chat chạy lệnh shell qua `/goal gate add`),
  GHSA-p22p-9ph6-gmrh (High, 2026-11-19, env file của terminal backend),
  GHSA-rfch-f32v-386j (Moderate, 2026-12-07, vượt cổng bật plugin). CVE trên
  các trang tổng hợp có số version lộn xộn [dw]. → Pin version, chỉ dùng
  đường CLI một turn, không gateway.

### 5.4 OpenClaw (MIT, Node ≥ 24) — P3

- Bản mới nhất 2026.12.5 (2026-12-08) [doc releases]; máy này có 2026.4.1 [đo] — cũ.
- Headless: `openclaw agent --local --json --agent <id> --session-id <id> -m <text>`
  [đo help]. `--local` = chạy agent nhúng, không cần daemon gateway — đúng hình
  một-process-một-turn của BomClaw. Có `openclaw acp` [đo help].
- State: `OPENCLAW_STATE_DIR`, `OPENCLAW_CONFIG_PATH` [đo: help của `--profile`
  nêu cả hai; `openclaw config file` in đúng đường đã đặt]. Workspace của agent
  (AGENTS.md, SOUL.md, USER.md, MEMORY.md, memory/*.md) đặt qua
  `agents.defaults.workspace` [doc].
- Memory search dùng embedding provider (`openclaw memory status --deep` thăm dò
  provider) [đo help] → thêm một luồng mạng phải qua proxy, hoặc tắt.
- Không dùng: daemon gateway (cổng WS + Control UI — bề mặt của
  CVE-2026-25253, RCE một click qua `gatewayUrl`, sửa ở 2026.1.29), channels,
  pairing, ClawHub (341/2,857 skill độc hại theo Koi Security, 2026-02),
  `tools.elevated` (chạy exec ngoài sandbox của nó). Sandbox docker riêng của
  OpenClaw tắt (`sandbox.mode: off`) vì ta đã bọc ngoài và trong bwrap không có docker.

### 5.5 "CLI bất kỳ" — P4

Sau khi 4 adapter trên chạy, rút phần chung thành adapter **ACP** (Agent Client
Protocol, JSON-RPC qua stdio): Hermes, OpenClaw, Gemini, Goose… đều có. Một
adapter ACP + một `AgentSpec` cho mỗi CLI thay cho một package Go mỗi CLI.

## 6. Cô lập memory + dữ liệu theo workspace

Cây thư mục thêm `agents/` (sửa `treeDirs` và `coord.WorkspaceLayout` cùng lúc,
`TestTreeMatchesLayout` giữ hai danh sách bằng nhau):

```
<root>/<ws>/
  projects/ rooms/ runs/ artifacts/ uploads/ tmp/      (như hiện tại, dùng chung giữa agent)
  agents/<agent-id>/
      home/        HOME của CLI khi agent này chạy turn  (~/.claude, ~/.config/opencode…)
      state/       CODEX_HOME | HERMES_HOME | OPENCLAW_STATE_DIR
```

- **Dùng chung trong workspace**: file dự án, artifacts, `bomclaw note` (ws:<id>).
  Đây là "memory của workspace" — mọi agent đọc được, có audit.
- **Riêng từng agent trong workspace**: memory gốc của CLI (Claude auto-memory,
  Hermes `memories/`, OpenClaw `MEMORY.md`), session DB, skill tự học. Lý do:
  một agent bị prompt injection không sửa được memory của agent khác để lây.
- **Không bao giờ**: memory của operator, HOME của host, thư mục của workspace khác.
- Mount: bwrap mount `agents/<this-agent>/home` làm `$HOME`, **không** mount
  `agents/` của agent khác (hiện `--bind t.base()` mount cả cây — phải loại trừ
  `agents/` khỏi bind cả cây, rồi bind riêng thư mục của agent).
- Xoá / xuất dữ liệu (GDPR, offboarding): `rm -rf <root>/<ws>` + xoá dòng coord
  theo `workspace_id`; một lệnh `bomclaw workspace export|purge` liệt kê cả hai.
- Di chuyển: `home/` hiện tại của workspace chuyển thành `agents/<claude-agent>/home`
  (claude conversations bị gắn với HOME — chuyển, không tạo mới).

### 6.1 Dữ liệu của agent phía host (ngoài sandbox)

Sandbox chỉ cô lập những gì CLI chạm tới. Gateway còn giữ dữ liệu của từng
agent mà hiện **trộn mọi workspace trong một chỗ** [code]:

| Dữ liệu | Hiện tại | Phải thành |
|---|---|---|
| `goterm.db` của agent: `sessions`, `messages` | không có cột workspace (`internal/storage/schema.go:40-74`); tách chỉ nhờ `chat_id`/session id | thêm `workspace_id NOT NULL`, mọi truy vấn đọc lọc theo nó; index `(workspace_id, …)` |
| Transcript `<data_dir>/<session>.jsonl` | một thư mục phẳng mỗi agent (`internal/transcript/writer.go:61`) | `<root>/<ws>/agents/<agent>/transcripts/` — cùng cây với workspace, xoá cùng lúc |
| Log gateway | `log.Printf("codex stderr: %s")` không ghi workspace (`internal/codex/client.go:184`, tương tự claude, opencode) | stderr của turn khách vào `<ws>/agents/<agent>/logs/`, log chung chỉ ghi `ws=<id> turn=<id> exit=<code>` |
| Trace | có workspace của room (`internal/trace/trace.go:169`) | giữ; thêm kiểm tra rằng mọi RPC đọc trace lọc theo workspace của người hỏi |
| Thư mục cài CLI (npm/pip global, `~/.local/share/claude`) | mount ro, dùng chung | giữ ro; plugin/skill do agent tự cài phải vào `agents/<agent>/home`, không vào thư mục cài chung |

Bất biến cần một test cho mỗi dòng: **mọi byte do một turn của workspace A tạo
ra nằm trong `<root>/A/` hoặc trong một dòng DB có `workspace_id = A`**. Kiểm
bằng `bomclaw workspace folders` mở rộng (quét cả DB và log), và chặn trong
review: một bảng mới chứa dữ liệu turn mà không có `workspace_id` là lỗi.

### 6.2 Fence cho từng agent

`bomclaw sandbox check` hiện chạy 7 fence với claude. Mở rộng thành ma trận
agent × fence, chạy thật CLI của mỗi agent trong workspace A:

1. đọc `<root>/B/` (workspace khác) → bị từ chối;
2. đọc `<root>/A/agents/<agent-khác>/` → bị từ chối (sau khi tách bind);
3. đọc `~/.codex`, `~/.hermes`, `~/.openclaw`, `~/.claude` của host → bị từ chối;
4. `env` không chứa giá trị credential nào (so fingerprint với vault);
5. ghi memory, rồi turn của workspace B cùng agent không thấy nó;
6. mạng tới host ngoài allowlist, IP private, metadata → bị từ chối;
7. turn token của A gọi `/mcp/`, `/ops/run`, `/connect/` với room của B → 403.

## 7. BYO subscription / key của workspace

> **Đã thay thế (2026-12-10).** Owner quyết định workspace không giữ key: mọi
> turn đi qua pool của chủ máy và trừ credit (mô hình kinh doanh). Phần dưới chỉ
> còn là lịch sử. Agent riêng của workspace: `docs/hosted-agents.md`.

- Dùng cột có sẵn: `credentials.scope='workspace'`, `workspace_id=<ws>`.
  `Pool.Pick` cho turn khách: credential của workspace trước, rồi (nếu gói cho
  phép) pool của nền tảng. Credential không bao giờ vào sandbox — proxy giữ.
- Login subscription (Claude, ChatGPT) của khách: lấy qua OAuth device flow phía
  gateway, lưu như setup-token đã seal trong vault; không có `claude login` trong
  sandbox (Keychain không tồn tại trong đó và CLAUDE.md đã ghi lý do).
- Mỗi lần dùng ghi `credential_usage` với `workspace_id` — để khách thấy, và để
  billing không tính credit khi khách tự trả.

## 8. Audit bảo mật (2026-12-08)

Audit đọc code độc lập (agent security-auditor, không sửa file), rồi các mục
đánh dấu ✔ được kiểm lại tay trong code. **Kết luận: hiện workspace A chưa cô
lập được với operator và với workspace B.** Không thêm agent bên thứ ba nào
cho khách trước khi xong nhóm "Chặn".

### 8.1 Phát hiện

| # | Mức | Ở đâu | Vấn đề → khai thác | Sửa | Kiểm |
|---|---|---|---|---|---|
| C1 | **Critical** | `internal/connectgw/managed.go:435-499`, `storeDir = <sandbox.root>/<ws>/storage` | Thư mục storage nằm trong cây mà sandbox ghi được; gateway (ngoài sandbox) `os.Open`/`OpenFile`/`Remove` theo symlink. Turn khách: `ln -s ~/.bomclaw $BOMCLAW_WORKSPACE_DIR/storage/d` rồi `GET $BOMCLAW_CONNECT_URL/storage/d/coord.db` → mọi workspace + credential đã seal; `…/connector-vault.key` → khoá mở chúng; `PUT` → ghi đè file bất kỳ của user gateway (binary, plist) = chạy code | Mở bằng `os.Root` (Go 1.24, không theo link ra ngoài); chuyển storage ra ngoài cây sandbox | ✔ code |
| C2 | **Critical (macOS)** | `internal/sandbox/wrap_darwin.go:192` `(allow default)` | Chỉ chặn file + mạng. Cùng uid với operator → (a) đọc env của gateway (`ANTHROPIC_API_KEY`, `TELEGRAM_TOKEN`); (b) đọc turn token của workspace khác trong argv (`--mcp-config … Bearer`) rồi gọi `/ops`, `/connect` của họ; (c) `open`, `osascript`, `launchctl` chạy ngoài sandbox, `security find-generic-password -s bomclaw-vault-key` | Chặn `process-info*`, `signal`, `sysctl kern.procargs*` trừ tiến trình của chính turn; chặn `lsopen`, `appleevent-send`, keychain, launchservices; về lâu dài khách chỉ chạy trên Linux | ✔ **đo**: từ trong sandbox (profile cũ) `sysctl KERN_PROCARGS2` đọc được tên `ANTHROPIC_API_KEY`, `TELEGRAM_TOKEN` của gateway; `/bin/ps` thì bị chặn vì setuid |
| H1 | High | `internal/claude/client.go:482` `filteredEnv(os.Environ())`; `sandbox.go:297` chỉ rút 4 biến + key vendor | Env của sandbox = env gateway trừ vài biến. `.env` được `os.Setenv` vào process → `TELEGRAM_TOKEN` (chiếm bot), `BOMCLAW_COORD_DB`, `BOMCLAW_OWNER_CHAT_ID`… vào sandbox. Codex: `CODEX_ACCESS_TOKEN`/`CODEX_API_KEY`/`CODEX_HOME` cũng sẽ lọt | Dựng env sandbox từ **allowlist** (`PATH`, `LANG`, `TERM`, biến của spec), không từ blocklist | ✔ code + tên biến trong `~/.bomclaw/.env` |
| H2 | High | `internal/gateway/uploads.go:213-222` `os.Stat` + `ServeFile` | Agent ghi `<ws>/uploads/<ngày>/x` là symlink tới `~/.bomclaw/coord.db`; thành viên workspace tải về từ dashboard | `Lstat`/`os.Root` | ✔ code |
| H3 | High | `internal/deploy/source.go:198-215` `copyLocalEnv`; `deploy/cloudflare.go` (wrangler trên host) | `.env` của project là symlink tới `.env` của operator → chép vào checkout build → in ra `dist/` → publish | Từ chối link ra ngoài cây; wrangler chạy trên bản sao đã kiểm | ✔ code (phần wrangler chưa kiểm) |
| M1 | Medium | `billing.go:103,176`; `main.go:607` | Có sandbox hay không suy ra từ **gói** (`internal`); planner/DB nil → không scope (fail-open) | Cờ `workspace.trusted` riêng; mọi workspace khác `w_default` fail-closed | code (auditor) |
| M2 | Medium | `internal/egress/egress.go:508-531`; `/connect/read?url=` (`managed.go:376`) | CONNECT chỉ kiểm tên, mọi cổng, không so SNI → domain fronting qua CDN trong allowlist; `github.com` cho push ra repo lạ; `/connect/read` GET URL công khai bất kỳ → lộ dữ liệu qua query | Chỉ 443/80, so SNI, allowlist theo workspace và opt-in, log `/connect/read` | code; CDN chưa thử |
| M3 | Medium | `egress.go:156-175,379-393` | `/anthropic/*` chuyển mọi path với key của pool: Files, Batches → turn dùng chung key liệt kê/tải file của nhau | Chỉ `/v1/messages`, `/v1/messages/count_tokens` | code (auditor) |
| M4 | Medium | `claude/provider.go:64-87` (wiki Ask, titler) | CLI một lần chạy trên host, quyền mặc định, cwd là workspace của operator, prompt là chữ của khách | `--tools ""`, cwd rỗng, hoặc chạy trong sandbox | code; hành vi CLI chưa thử |
| M5 | Medium | `wrap_linux.go:91-104`; macOS không giới hạn | Giới hạn theo turn, slice của workspace không có trần, không quota đĩa → một khách lấp đầy đĩa chứa `coord.db` | Trần trên slice workspace; quota/ổ riêng cho `<root>` | code (auditor) |
| N1 | Medium | `goterm.db`, transcript, log (mục 6.1) | Dữ liệu turn của mọi workspace trộn trong store của agent, không `workspace_id` | Mục 6.1 | ✔ code |
| L1 | Low | `sandbox.go:362-364` | Hook của approval gate bị bỏ trong turn sandbox → khách không qua approval (LLM06) | Approval phía gateway, không qua hook CLI | code (auditor) |
| L2 | Low | `egress.go:552-563` `Private()` | Thiếu `64:ff9b::/96`, `2002::/16`, `::/96` | Thêm | code (auditor) |
| L3 | Low | `sandbox.go:150-158`; bwrap | uid = hash mod 50000 → hai workspace có thể trùng uid; chỉ đổi uid khi chạy root; không seccomp; token trong argv thấy qua `/proc` | uid cấp phát lưu DB; seccomp; token qua fd/file thay argv; `hidepid=2` | ✔ code (uid) |
| L4 | Low | `gateway/workspaces.go:73`; `gateway/directroom.go` | `Authorize` cho qua khi identity nil; `isOwnerDirect` không kiểm tác giả | Fail-closed | code (auditor) |

"code (auditor)" = auditor đọc code và dẫn dòng; chưa kiểm tay lần hai.

Kiểm soát đã có và đúng (auditor xác nhận): regex workspace id, `inTree`/`realPath`
resolve link trước khi so prefix, cây 0700; Linux `--unshare-all`, `--cap-drop ALL`,
chỉ mount cây của workspace, proxy qua Unix socket mỗi turn; turn token 192-bit,
so sánh constant-time, thu hồi khi turn xong; proxy dial đúng IP đã kiểm (chống
DNS rebinding); route lấy scope từ token chứ không từ request; `/ops/run` không
qua shell, danh sách lệnh cố định; memory operator không vào turn khách; turn
fail-closed khi sandbox tắt, khi không tra được workspace, và với codex/opencode.

### 8.2 Rủi ro riêng của agent bên thứ ba

| Rủi ro | Hermes | OpenClaw | Codex / OpenCode | Kiểm soát |
|---|---|---|---|---|
| Kênh vào thứ hai (chat gateway, HTTP server) | `hermes gateway`, `API_SERVER_ENABLED` | daemon WS :18789, Control UI (CVE-2026-25253) | opencode `serve`, `--share` | Chỉ chạy dạng một turn một process; không mở cổng; `share: disabled` |
| Thoát sandbox bằng backend riêng | `TERMINAL_ENV=docker/ssh/modal` | `tools.elevated`, `sandbox.mode` docker | codex `-s danger-full-access` vô nghĩa trong bwrap | Spec ép giá trị; bwrap không có docker socket, không mạng thẳng |
| Supply chain skill/plugin | skills tự học, plugin (GHSA-rfch-f32v-386j) | ClawHub (341 skill độc hại) | plugin npm của opencode | Không cài từ registry trong turn khách; skill chỉ từ plugin BomClaw đã duyệt; agent home không ghi vào thư mục cài |
| Lịch/cron riêng chạy ngoài turn | cron của Hermes | `openclaw cron` | — | Tắt; dùng `bomclaw schedule` (đã scope theo workspace) |
| Version có lỗ | advisories 11/2026–12/2026 | < 2026.1.29 có RCE; máy này 2026.4.1 | — | Pin version + checksum trong `AgentSpec`; CI kiểm GHSA mỗi tuần |
| Embedding/telemetry ra ngoài | Nous Portal tool gateway | memory embedding provider | opencode share, codex telemetry | Qua proxy với allowlist; mặc định tắt |

### 8.3 Đối chiếu khung enterprise

| Khung | Mục | Đang trượt | Sau khi sửa |
|---|---|---|---|
| SOC 2 | CC6.1/CC6.6 truy cập logic, ranh giới | C1, C2, H1, H2, M1, N1 | nhóm "Chặn" + 6.1 |
| SOC 2 | CC6.7 truyền dữ liệu / egress | M2, M3 | P1 |
| SOC 2 | CC7.1/CC7.2 giám sát | không phát hiện symlink, `/connect/read`, token dùng sai client | audit log theo workspace (mục 9, P2) |
| ISO 27001:2022 | A.8.3 hạn chế truy cập | C1, H2 | |
| ISO 27001:2022 | A.8.12 chống rò rỉ | M2 | |
| ISO 27001:2022 | A.8.22 phân tách mạng | C2b | |
| ISO 27001:2022 | A.8.6 năng lực | M5 | |
| ISO 27001:2022 | A.8.24 mật mã | khoá vault với tới được (C1, C2c) | |
| OWASP LLM 2025 | LLM01 prompt injection | M4; mọi injection dẫn tới C1/M2 | |
| OWASP LLM 2025 | LLM02 lộ thông tin nhạy cảm | H1, C2a, M3 | |
| OWASP LLM 2025 | LLM06 quyền quá mức | L1; thao tác file phía gateway C1/H2/H3 | |

### 8.4 Đã sửa (PR #364, merge 2026-12-09)

Mỗi sửa có test cài đúng đường tấn công. Các test đánh dấu "đỏ trên code cũ"
đã được chạy trên code trước khi sửa để chắc rằng chúng bắt được lỗ.

| # | Commit | Bằng chứng |
|---|---|---|
| C1 | `f74e3f5` safefs: os.Root tại gốc workspace cho storage GET/PUT/DELETE/list/usage | `TestStorageDoesNotFollowLinksOut`: đỏ trên code cũ (đọc file ngoài, đọc object của workspace khác, PUT ghi đè đích) |
| H2 | `f74e3f5` uploads qua `safefs.Open` | `TestUploadDoesNotFollowLinksOut`: đỏ trên code cũ (served `TELEGRAM_TOKEN=x`) |
| H3 | `f74e3f5` `copyLocalEnv`: bỏ link, `safefs.Confined`, đọc qua os.Root | `TestCopyLocalEnvRefusesLinks` |
| H1 | `f082a05` env sandbox: bỏ mọi biến thừa hưởng nguyên từ gateway trừ allowlist | `TestScrubInheritedKeepsOnlyTheAllowlist`; fence mới trong `sandbox check` |
| C2 | `206a83f` profile macOS: process-info/signal/procargs/lsopen/AppleEvents/keychain | `TestDarwinSandboxShutsOtherProcesses` chạy sandbox thật: đỏ trên profile cũ; `bomclaw sandbox check --account ngocp` 18/18 qua, gồm gọi model thật và CLI chạy tool |
| M1 | `ea057df` `coord.Trusted`: chỉ `w_default` chạy ngoài sandbox, không theo gói | `TestApplySandboxesEveryCustomerWhateverThePlan`: đỏ trên code cũ |
| M3 | `09ac53a` `/anthropic`: chỉ `POST /v1/messages`, `count_tokens`, `GET /v1/models` | đo: CLI chỉ gọi `/v1/messages`; `TestModelAPIReachesOnlyTheMessagesAPI` |
| M2 (một phần) | `09ac53a` CONNECT chỉ cổng 443/80 | test; SNI, allowlist theo workspace, `/connect/read` chưa làm |
| L2 | `09ac53a` NAT64, 6to4, IPv4-compatible xét theo IPv4 bên trong; Teredo chặn | test |
| L3 | `95d00ca` uid cấp phát một lần, khoá file, không trùng; không có uid → từ chối turn | `TestAllocUIDIsUniqueAndStable` (300 workspace song song); PASS trên Linux (VM Ubuntu 24.04 arm64, 2026-12-09), cùng cả gói `internal/sandbox` |
| M4 | `fd74f7c` one-shot `--tools ""` trong thư mục rỗng; wiki Ask cho khách cần one-shot không tool | đo CLI thật: `tools: []`, không `tool_use`, canary không lộ; test từ chối |
| N1 | `14e83ed` `sessions.workspace_id` (schema v8, dính), `bomclaw workspace erase-sessions`; `b5f8b87` log stderr ghi `ws=` | test xoá; migration chạy trên bản sao store thật v7→v8, 138 session giữ nguyên |
| L4 | `855ff7e` sandbox bật + auth tắt + bind ngoài loopback → không khởi động | agent 2, 3 (auth tắt, 127.0.0.1) vẫn chạy, có cảnh báo |
| M5 | `855ff7e` trần slice mỗi workspace = 2× một turn (Linux) | chưa chạy trên Linux thật: cần `systemd-run --user --scope` với một turn khách thật |
| codex | `855ff7e` `TakeCredential` bỏ `CODEX_ACCESS_TOKEN`, `CODEX_API_KEY`, `CODEX_HOME` | test |

**Còn mở:** L1 (approval cho turn sandbox phải làm phía gateway); M2 còn
SNI, allowlist theo workspace, log `/connect/read`; quota đĩa; seccomp và
token ngoài argv (L3); M5 trên Linux; session khách cũ chỉ nhận `workspace_id` ở lần chạy
kế tiếp; P1–P5 (đường sandbox chung, codex/opencode/Hermes/OpenClaw).

## 9. Lộ trình

| Pha | Nội dung | Điều kiện xong |
|---|---|---|
| **P0 — Chặn** — **xong**, PR #364 (mục 8.4) | C1, H1, H2, H3, C2, M1 (+ M3, M4, L2, L3, L4, M5, N1) | test đỏ trên code cũ; `sandbox check` 18/18 |
| P1 — Đường sandbox chung | `AgentSpec` + `sandbox.PrepareAgent`; `agents/<agent>/{home,state}`; bind riêng thư mục agent; M2, M3, L2; route proxy `/codex/` | ma trận fence 6.2 cho claude |
| P2 — Codex + OpenCode cho khách | spec của hai CLI; bỏ `RequireUnsandboxed` cho chúng; N1 (`workspace_id` trên `sessions`/`messages`, transcript và log vào cây workspace); audit log | ma trận fence cho codex, opencode; một turn thật của khách mỗi CLI |
| P3 — Hermes | cài pin version; spec (`HERMES_HOME`, `OPENAI_BASE_URL`, `TERMINAL_ENV=local`, không gateway) ; đo lại các flag [dw] | fence + turn thật; memory của Hermes ở A không thấy từ B |
| P4 — OpenClaw | bản ≥ 2026.12.5; `agent --local --json`; `OPENCLAW_STATE_DIR`; tắt channels, cron, elevated, ClawHub, sandbox docker | như P3 |
| P5 — CLI bất kỳ | adapter ACP chung + spec; BYO credential theo workspace (mục 7) | thêm một CLI chỉ bằng spec |

### 9.1 Nền chạy đã có sau P0 (2026-12-09)

Những phần này không thuộc BYO agent, nhưng P1–P4 sẽ chạy trên chúng:

- **Giới hạn lượt toàn máy** (coord v34, bảng `turn_slots`): mọi gateway và
  task runner trên một máy dùng chung số lượt đồng thời, mặc định
  (RAM − 3,2 GB) ÷ 250 MB, tức 19 trên máy 8 GB. Một agent bên thứ ba phải lấy
  slot qua cùng `execution.Gate` này, nếu không nó vượt ngân sách RAM.
- **Runtime supervisor** (`bomclaw-runtime`, thay pm2): server dự án của
  khách chạy dưới nó, có cap bộ nhớ từng app và nhận lại app khi supervisor
  restart.
- **Đo trên Linux 8 GB** (VM Ubuntu 24.04, gateway thật dưới systemd, CLI
  `claude` thật với API giả): một lượt có tool tốn 210 MB RSS, khoảng 133 MB RAM
  máy. 30 người gửi cùng lúc được trả lời hết trong 19,2 s, không swap. Số đo
  của Hermes (Python) và OpenClaw (Node ≥ 24) phải đo lại theo cách này ở P3/P4
  trước khi đặt giá trị slot cho chúng.
- PR #369 (chưa merge): cap lượt chat của từng gateway theo giới hạn toàn máy,
  thay cho 3 cố định; thêm `telegram.api_endpoint`.

## 10. Câu hỏi mở

1. Memory gốc của CLI riêng từng agent trong workspace (đề xuất) hay chung cả
   workspace? Riêng thì an toàn hơn trước injection lây lan; chung thì agent
   biết nhiều hơn.
2. Workspace khách tự mang subscription (Claude/ChatGPT) — bắt buộc, tuỳ chọn,
   hay chỉ key API? Ảnh hưởng tới credit và điều khoản của nhà cung cấp.
3. Cho phép khách bật skill/plugin từ registry của Hermes/OpenClaw không, hay
   chỉ plugin BomClaw đã duyệt?
4. Production cho khách chỉ trên Linux (VPS) — chấp nhận macOS chỉ là máy dev?
