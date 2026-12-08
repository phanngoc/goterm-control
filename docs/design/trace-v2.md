# Trace v2: làm lại phần trace, học từ Langfuse

Trạng thái: **PLAN, chưa code.** Viết ngày 2026-12-07.

Nguồn Langfuse: commit `025932b` (2026-12-07). Đã đọc source các phần
`web/src/features/traces`, `trace-graph-view`, `sessions`,
`packages/shared/clickhouse`, `worker/src/services/IngestionService`,
`ClickhouseWriter` và `pricing-tiers`.

## 1. Hiện trạng: đo trên coord.db thật

Phạm vi đo: bảng `runs`, 2026-11-25 → 2026-12-07. Tổng cộng 2686 span, 571 trace.

| Quan sát | Số liệu | Hậu quả |
|---|---|---|
| Span tool **treo `pending` mãi mãi** | 43 `Read`, 8 `ToolSearch`, 2 `Agent`… (49 span pending quá 1 giờ) | Trace "đang chạy" vĩnh viễn; waterfall kéo tới "now" |
| Span tool có `duration_ms = 0` | 704/1884 | Không biết tool nào chậm |
| Span tool không có output | 744/1884 | Không debug được |
| Trace `schedule.command` | 471/571 | Danh sách bị nhấn chìm; turn thật khó tìm |
| Một span `llm` = cả một lần chạy CLI | 86 span llm, max 170 span/trace | Không thấy từng request tới model (TTFT, cache, ctx) |
| Cost chỉ nằm trên span `llm` | tổng $200.1 / 86 span | Danh sách không có cột cost; không biết turn nào đắt |
| Subagent (tool `Agent`) | tool call của subagent treo phẳng dưới span llm | Không thấy cây con |

Nguyên nhân gốc, đã đọc code:

- **Ghép tool call với result theo tên, kiểu FIFO** (`internal/bot/handler.go`
  `pushTool/popTool`). Comment trong code nói "CLI chạy tool lần lượt", điều này
  sai: Claude CLI chạy `Read` song song. `tool_use_id` có sẵn trong
  `internal/claude/client.go` (`cliBlock.ID`, `ToolUseID`), nhưng
  `chat.StreamCallbacks.OnToolCall(name, input)` làm rơi mất nó.
- **`taskrunner` đóng span tool ngay lúc mở** (`runner.go:675-679`,
  `followup.go:206-208`: `sp.End("", nil)`).
- **Không có chỗ nào dọn span mồ côi.** Gateway restart giữa turn thì span ở
  `pending` mãi.
- **Mỗi `assistant` line của CLI đã mang `message.id`, `model`, `usage`**, và
  `message_start` mang `ttft_ms`. Ta chỉ dùng chúng để `sess.Meter`, không ghi
  thành span.
- **UI** (`dashboard/src/admin/TraceExplorer.tsx`, 477 dòng) là một waterfall
  phẳng. Nó không collapse, không lọc theo loại, không có timeline scale, không
  có tổng cost/TTFT. List poll 4s và tải **toàn bộ** `inputs`/`outputs` của mọi
  span mỗi 3s.

## 2. Langfuse làm gì, và lấy gì

### 2.1 Data model

| Langfuse | Ta có | Lấy? |
|---|---|---|
| Observation type: SPAN, GENERATION, EVENT, AGENT, TOOL, CHAIN, RETRIEVER, EVALUATOR, GUARDRAIL… | `run_type` chain/llm/tool/memory/task/phase/command | Giữ nguyên tên ta, **thêm `generation` và `event`** (xem 3.1) |
| `level` DEBUG/DEFAULT/WARNING/ERROR + `status_message` | chỉ `status` + `error` | **Lấy.** Giữ `status` cho vòng đời (pending/success/error/lost) và thêm `level` cho mức độ. Ví dụ retry hay context bị cắt là WARNING; phase là DEBUG |
| `completion_start_time` → TTFT | phase con `first-token` | **Lấy** dưới dạng cột `first_token_at` trên generation |
| `usage_details` / `cost_details` dạng map, kèm bản `provided_*` | cột cố định in/out/cache_read/cache_write/cost | **Lấy** dạng JSON map, giữ các cột cũ làm cột tổng để index/sort |
| Giá theo `match_pattern` regex + tier; cost do SDK cung cấp thì thắng | `internal/models/pricing.go` (prefix) + `total_cost_usd` của CLI | Dùng bảng giá sẵn có để tính **cost từng generation**. Cost của CLI (provided) thắng ở cấp lần gọi CLI |
| Trace-level field copy xuống mọi span (`session_id`, `user_id`, `tags`, `trace_name`) | `session_id`, `chat_id`, `tags` chỉ đáng tin ở root | **Lấy**: `workspace_id`, `channel_id`, `trace_name` trên mọi span → filter không cần self-join |
| Không select IO khi lấy cây; IO tải theo node khi chọn hoặc hover | tải hết mỗi 3s | **Lấy**: `traces.get` không có IO, thêm `traces.io` |
| `input_length`, preview 200 ký tự cho list | `inputs LIKE` trên cả cột | **Lấy**: `input_preview`, `output_preview`, `input_len`, `output_len` |
| Metric trace tính lúc đọc (sum cost, max−min latency, worst level, đếm theo level) | 4 subquery tương quan cho mỗi root | Gom vào **một GROUP BY**; thêm rollup ghi lên root khi root End (mục 3.4) |
| Writer flush mỗi 1s hoặc 1000 dòng, retry 3 lần, chia đôi batch khi lỗi | mỗi span 1 statement, auto-commit | **Lấy**: 1 transaction cho mỗi lần flush |
| Merge create/update: field bất biến, không đè bằng rỗng, clamp end ≥ start | INSERT rồi UPDATE; nếu UPDATE tới trước thì mất | **Lấy**: `INSERT … ON CONFLICT DO UPDATE` với `COALESCE` |
| Scores, comments, bookmark | không có | Chỉ lấy **bookmark + ghi chú** (P5). Bỏ evals, annotation queue |
| Retention + masking | purge 7 ngày, giữ lỗi 90 ngày | Giữ như cũ, thêm cắt IO quá lớn (mục 3.3) |

### 2.2 UI

Những gì đáng chép:

1. **Split pane theo nội dung.** Cây được kẹp 340–460px, phần còn lại cho
   detail. Cả hai pane collapse được về rail 40px. Layout lưu trong localStorage.
   Node được chọn nằm trên URL (`?trace=…&obs=…&view=tree|timeline|log`).
2. **Dòng cây hai tầng.** Tầng 1: icon và màu theo loại, tên, badge level (chỉ
   hiện khi khác DEFAULT). Tầng 2 (mono): duration, **cost riêng của node**
   (không cộng con), và tokens khi không có cost. Có guide line thụt lề,
   chevron, và độ thụt bị giới hạn theo bề rộng.
3. **Cây xây bottom-up không đệ quy.** Mỗi node có tổng cost của subtree và
   wall-clock của subtree (max end − min start). Lọc theo level *đưa con lên
   thay cho cha*, không xoá nhánh.
4. **Ảo hoá** bằng `@tanstack/react-virtual` (overscan 16, key theo id). Hover
   prefetch IO; parse JSON lớn ngoài main thread.
5. **Timeline như bản đồ.** Tick theo bảng bước đẹp (1ms … 24h,
   `MIN_TICK_GAP_PX = 56`), zoom quanh con trỏ, kéo hộp để zoom, double-click để
   focus. Vạch TTFT nằm trong thanh generation. Nhãn hiện dần khi zoom.
6. **Detail header là dãy metric**: thời điểm, latency, TTFT, cost (tooltip
   breakdown input/output/cache kèm **cache hit rate**), tokens, model. Cảnh báo
   "missing cost/usage".
7. **IO dạng chat.** Prompt, thinking, text và thẻ tool call có số thứ tự. Hội
   thoại dài thì fold phần giữa (giữ tin đầu + 3 tin cuối). System prompt
   collapse được. Payload > 2M ký tự thì hiện head kèm nút tải về.
8. **Log view.** Bảng phẳng mọi span theo thời gian hoặc thứ tự cây. IO tải lười
   theo dòng.
9. **Session view.** Các turn đánh số; đoạn nghỉ > 5 phút hiện dải gạch chéo
   "+12 phút nghỉ"; tool liên tiếp gộp thành "3× Read · Grep · +2".
10. **Nhấn mạnh node ≥ 75%** tổng duration hoặc cost của trace.

Những chỗ Langfuse còn yếu, ta làm tốt hơn:

- **Tìm trong trace cả IO.** Langfuse chỉ khớp name/type/id; ta khớp cả IO
  bằng `input_preview` phía client, và tìm IO đầy đủ phía server.
- **Phím mũi tên trong cây.** Langfuse không có; ta thêm ↑↓ để chọn, ←→ để
  collapse/expand.
- **Heat thật.** Thay vì chỉ đổi màu chữ ở ngưỡng 75%, mỗi dòng có một mini-bar
  tỉ lệ thời gian.
- **Hiện wall-clock của subtree.** Langfuse tính nhưng không hiện; ta hiện nó,
  vì đó là cách thấy subagent chạy lâu hơn cha.

Không làm:

- **Agent graph (ELK).** Trace của ta gần như tuyến tính: một agent, một vòng
  tool. Giá trị thấp so với chi phí, xem lại ở P6.
- **Evals, datasets, prompt management, scores.**

## 3. Thiết kế

### 3.1 Cây một turn sau khi làm lại

```
turn (chain)                         root · trace_name, workspace, channel, tags
├─ queue (phase, DEBUG)              chờ lane
├─ claude (agent)                    một lần chạy CLI · cost do CLI cung cấp
│  ├─ cli-start (phase, DEBUG)
│  ├─ gen #1 claude-opus-5-5 (generation)   message.id · usage map · ctx · TTFT · cost tính
│  │   └─ thinking / text tóm tắt nằm trong output của gen, không phải span riêng
│  ├─ Read main.go (tool)            ghép bằng tool_use_id · duration thật · output
│  ├─ Read go.mod  (tool)            ← song song, không còn treo
│  ├─ gen #2 …
│  ├─ Agent "explore X" (tool)
│  │   ├─ gen #1 (generation)        ← lines có parent_tool_use_id = id của tool Agent
│  │   └─ Grep … (tool)
│  └─ goal-verdict (event)
└─ memory-flush (memory)
```

Quy ước:

- `agent` là run type mới cho **một lần gọi CLI**. Run type `llm` cũ được giữ
  khi đọc để hiển thị trace cũ.
- `generation` là **một request API** của CLI. Mỗi `assistant` line mang một
  `message.id` mới thì mở một generation. Generation đóng khi tới line đầu tiên
  có id khác, hoặc khi tới `result`.
- `event` là mốc tức thời, không có độ dài: `goal-verdict`, `goal-judge`, steer.
  Hiện nay chúng là `phase` với `start = end`.
- Tool là con của **generation sinh ra nó**. Điều này giống Langfuse (tool là
  con của step) và cho biết request nào gọi tool nào. *Phương án thay thế:* tool
  là anh em của generation dưới `agent`. Cách này dễ đọc timeline hơn, nhưng
  mất quan hệ ai gọi. **Đề xuất: là con của generation.**

### 3.2 Recording: sửa từ gốc

1. Đổi `chat.StreamCallbacks` sang dạng **có id**:
   ```go
   OnToolCall   func(ev ToolCall)   // ID, ParentID (subagent), Name, InputJSON, At
   OnToolResult func(ev ToolResult) // ID, Output, IsError, At
   OnGeneration func(ev Generation) // MessageID, ParentID, Model, Usage, TTFTms, StopReason, Start/End, TextPreview, ThinkingPreview
   ```
   Cả ba client (`claude`, `codex`, `opencode`) phải điền ID. codex và opencode
   có item id riêng; nếu thiếu thì tự sinh id nội bộ cho mỗi call, không còn
   ghép theo tên.
2. `handler.go`, `taskrunner`, `gateway/methods.go` dùng chung **một helper**
   `trace.TurnRecorder`. Helper này giữ `map[toolUseID]*Span` và
   `map[parentToolUseID]*Span`, thay cho 3 bản copy `pushTool/popTool` hiện có.
   taskrunner không còn `End("", nil)` ngay lúc mở.
3. **Không còn span mồ côi:**
   - `Span.End` của cha đóng mọi con còn mở với `status = error`,
     `level = WARNING`, `status_message = "not closed by provider"`.
   - Khi gateway khởi động: `UPDATE runs SET status='lost' WHERE status='pending'
     AND agent_id = ?`. Gateway của mỗi agent chỉ quét run của chính nó.
4. Cost theo generation = `models.APIPrice × usage` (đã có sẵn). Cost của CLI
   (`total_cost_usd`) ghi vào span `agent` làm `provided`. Nếu tổng các gen lệch
   so với CLI quá 5% thì đặt level WARNING. Đây là cách phát hiện bảng giá đã cũ.
5. Thinking: chỉ lưu preview 2KB và độ dài vào output của generation. Không lưu
   toàn bộ.

### 3.3 Storage (coord v31)

Thêm cột vào `runs`. Đây là migration add-column, không cần copy bảng.

| Cột | Ghi chú |
|---|---|
| `level TEXT DEFAULT 'DEFAULT'` | |
| `status_message TEXT` | |
| `first_token_at TEXT` | dùng cho generation |
| `usage_json TEXT` | `{input, output, cache_read, cache_write_5m, cache_write_1h, total}` |
| `cost_json TEXT` | `{input, output, cache_read, cache_write, total, provided}` |
| `input_preview TEXT`, `output_preview TEXT` | 300 ký tự đầu |
| `input_len`, `output_len INTEGER` | |
| `workspace_id`, `channel_id`, `trace_name TEXT` | copy từ root |
| `external_id TEXT` | `tool_use_id` / `message.id`, để ghép và để debug |

Root run có thêm các cột rollup, ghi khi root End. Root luôn đóng cuối cùng:

| Cột rollup | Ghi chú |
|---|---|
| `agg_cost_usd` | |
| `agg_tokens` | |
| `agg_spans` | |
| `agg_tools` | |
| `agg_errors` | |
| `agg_worst_level` | |
| `agg_ttft_ms` | TTFT của gen đầu tiên, đo từ lúc nhận tin nhắn |

Khi root còn `pending` thì list tính các số này bằng GROUP BY lúc đọc.

IO lớn:

- **IO lấy ra khỏi bảng `runs`, sang bảng `run_io(run_id PK, inputs, outputs)`.**
  Lý do: SQLite phải lần chuỗi overflow page để tới các cột nằm sau một giá trị
  lớn. Khi list hoặc tree chỉ cần cột nhỏ thì IO không được nằm chung row.
- IO quá 256KB được cắt, kèm `truncated: true` và độ dài thật.
- Đọc IO trong `runs` cũ vẫn chạy được qua `COALESCE` trong 7 ngày retention.
  Sau đó cột cũ chỉ còn để rỗng.

Index:

- `(parent_run_id, started_at DESC)` có sẵn.
- Thêm `(run_type, started_at DESC)` cho root.
- Thêm `(channel_id, started_at DESC)`.
- Thêm `(session_id, started_at)` cho session view.

Writer:

- Gom queue, flush mỗi 500ms hoặc 200 thao tác, trong **một transaction**.
- Upsert theo id với `COALESCE`: field bất biến không đổi; End tới trước Start
  vẫn đúng; clamp `ended_at >= started_at`.
- `Close()` flush hết.
- Số span bị drop được đẩy lên `/metrics` hoặc log, như hiện nay.

### 3.4 API (gateway, operator, giống hiện tại)

| RPC | Mô tả |
|---|---|
| `traces.list` | Cursor theo `started_at`. Filter: agent, **kind** (turn/task/schedule/memory; mặc định ẩn schedule), status, worst level, channel, session, tag, khoảng thời gian, `min_duration`, `min_cost`, search (preview + tags). Trả preview và rollup, **không trả IO** |
| `traces.get` | Cây không có IO, kèm aggregate từng subtree tính ở server: `subtree_cost`, `subtree_wall_ms` |
| `traces.io` | `{run_ids:[…]}`, theo batch, tối đa 20 |
| `traces.session` | Các turn của một session/channel, kèm gap và rollup, cho session view |
| `traces.stats` | Theo khoảng thời gian: p50/p95 của turn latency, TTFT, cli-start, queue; cost theo ngày, agent, model; top tool theo tổng thời gian và tỉ lệ lỗi; cache hit rate |
| `traces.insights` | Gợi ý tối ưu cho một trace (mục 3.6) |

Live:

- Gateway đã có sự kiện `notifyTurn` started/finished. Đẩy sự kiện `trace.updated`
  qua kênh event sẵn có, thay cho poll 3–4s.
- Trace đang `pending` thì poll `traces.get` 2s cho tới khi xong. Tree nhẹ vì
  không có IO.

### 3.5 UI (thay `TraceExplorer.tsx` bằng `admin/trace/*`)

- **Danh sách (bảng):** thời điểm, agent, kind, tên + input preview, duration,
  TTFT, cost, tokens, tools, lỗi (badge level), channel. Filter dạng chip và nằm
  trên URL. Nút "chỉ lỗi" và "chậm nhất". Click một dòng mở trace; J/K chuyển
  trace.
- **Trace view (split pane):**
  - Trái, ba tab:
    - `Cây`: ảo hoá, dòng hai tầng, mini heat-bar, phím mũi tên.
    - `Timeline`: trục tick, zoom/pan, vạch TTFT, dải màu theo loại, ẩn phase
      DEBUG theo mặc định.
    - `Log`.
  - Phải: header metric, nhóm **Phân rã thời gian** (stacked bar: queue ·
    cli-start · chờ model · tool · khác), tab `IO` / `Metadata` / `Raw`.
- **IO renderer:**
  - Tool Bash/Read/Edit/Grep giữ cách "primary field + copy" đang có. Đây là
    điểm mạnh hiện tại, không được mất.
  - Edit hiển thị dạng diff.
  - Generation hiển thị dạng chat (thinking collapse, text dạng markdown).
  - JSON dùng viewer collapse được, string > 500 ký tự thì fold.
  - Payload lớn thì hiện head kèm nút tải.
- **Settings menu:** hiện duration/cost/tokens, level tối thiểu (mặc định ẩn
  DEBUG), log theo thời gian hoặc theo cây.
- **Session view:** từ một room hay DM, mở "các turn của cuộc này". Mỗi turn có
  số thứ tự, có dải nghỉ, có nhóm tool.
- **Liên kết hai chiều:**
  - Từ tin nhắn trong room, task, schedule run mở trace. Hiện đã có
    `trace_id`/tag, chỉ cần nút.
  - Từ trace mở room hoặc task.
  - **Trace của task do agent khác làm** hiện thành node "linked trace" trong
    cây của turn đã giao việc.

Dependency mới: `@tanstack/react-virtual` (~10KB). Không thêm ELK hay d3.

### 3.6 "Nắm điểm tối ưu": phần ta có mà Langfuse không có

`traces.insights` chạy rule đơn giản trên một trace, mỗi rule trả câu nói và
link tới node liên quan:

| Rule | Ngưỡng ban đầu |
|---|---|
| Cache hit thấp | `cache_read / (input + cache_read) < 50%` trên gen thứ 2 trở đi |
| Context phình | ctx tăng hơn 30% giữa hai gen, hoặc vượt 70% cửa sổ (sắp rotation) |
| Tool lặp | cùng tool + cùng input ≥ 2 lần trong trace |
| Tool chậm | một tool chiếm ≥ 40% wall-clock của turn |
| Khởi động chậm | `cli-start` > p95 của agent; queue > 5s |
| TTFT cao | TTFT > p95 của model |
| Lỗi rồi retry | tool lỗi, rồi cùng tool được gọi ngay sau |
| Đắt | cost của turn > p95 của agent; gen dùng Opus cho việc chỉ có text ngắn (gợi ý router) |
| Bảng giá lệch | Σ cost gen so với cost CLI lệch > 5% |

Ở cấp toàn hệ (`traces.stats`), trang *Tối ưu* hiện:

- Top 10 tool theo tổng thời gian.
- Phân phối TTFT và cli-start.
- Cache hit theo agent.
- Cost/ngày theo model.
- Danh sách trace "đáng xem" do các rule trên chọn ra.

Phần này nối được với `bench.Harvest` sẵn có: trace bị rule gắn cờ trở thành ứng
viên cho bộ replay.

## 4. Các phase

Mỗi phase là một issue và một PR, theo quy trình đang dùng.

| Phase | Nội dung | Kiểm chứng |
|---|---|---|
| **P1: Ghi đúng** | Callback có id (3 provider); `TurnRecorder` dùng chung; generation theo `message.id`; subagent lồng dưới tool `Agent`; taskrunner có duration và output thật; đóng con khi cha End; quét `lost` khi khởi động | Test stream fixture có 2 `Read` song song và 1 subagent → 0 span pending; trên máy thật, sau 1 ngày, `pending>1h` = 0 |
| **P2: Storage v31** | Cột mới, `run_io`, preview/len, rollup trên root, writer theo batch + upsert, index | Test migration trên bản copy coord.db thật; benchmark `traces.list` 100 dòng trước/sau |
| **P3: API** | `list` (cursor + filter + ẩn schedule), `get` không có IO, `io`, `session`, event `trace.updated` | Test cho Authorize/relay (operator-only như hiện nay) |
| **P4: UI trace view** | Bảng list, split pane, cây ảo hoá, timeline, detail + IO renderer, log view, settings, phím | Playwright: mở một turn có 100+ span, chọn node, zoom timeline, lọc lỗi; ảnh chụp trước/sau |
| **P5: Tối ưu + session** | `insights`, `stats`, trang Tối ưu, session view, linked traces, bookmark + ghi chú | Rule chạy trên 7 ngày dữ liệu thật; liệt kê được trace bị gắn cờ, và người xem đồng ý ít nhất 1 cờ là đúng |
| P6 (tuỳ chọn) | Agent graph cho task nhiều agent; mở trace cho thành viên workspace (scope theo workspace) | Quyết định sau P5 |

P1 phải làm trước tiên vì nó **sửa dữ liệu sai**; UI đẹp trên dữ liệu thiếu thì
vô ích. P2 và P3 có thể chung một PR nếu nhỏ.

## 5. Cần owner quyết định

1. **Vị trí của tool trong cây:** con của generation (đề xuất) hay anh em của
   generation dưới `agent`?
2. **IO sang bảng `run_io`** (đề xuất), hay giữ trong `runs` và chỉ thêm
   preview? Dữ liệu hiện tại nhỏ (IO cộng lại khoảng 4MB), nên đây là đầu tư cho
   lúc lớn lên.
3. **Có lưu thinking không:** preview 2KB (đề xuất), toàn bộ, hay không lưu?
4. **Trace `schedule.command`:** ẩn mặc định trong list (đề xuất), hay tách
   thành tab riêng?
5. **Ai được xem trace:** chỉ operator như hiện nay (đề xuất cho v2), hay thành
   viên workspace xem trace của agent trong workspace mình (theo
   customer-agent-parity)?
6. **Retention:** giữ 7 ngày / lỗi 90 ngày, thêm "bookmark = giữ mãi"?

## 6. Đã làm (2026-12-08): khác plan ở đâu

Owner chọn toàn bộ đề xuất ở mục 5. P1–P5 làm chung trong một PR. Những chỗ
code khác với plan ở trên:

- **Không đổi tên `llm` thành `agent`.** Credits, burn và economics đọc
  `run_type IN ('llm', 'memory')`. Đổi tên thì phải sửa billing cùng lúc, mà
  không đổi tên vẫn được cây như mục 3.1. `generation` là run type mới, và
  không chỗ nào của billing (cũng như `agg_tokens`/`agg_cost_usd`) đếm nó:
  số của nó là phần tách nhỏ của span `llm`, không phải số cộng thêm.
- **Một callback thay vì ba:** `chat.StreamCallbacks.OnTrace(chat.TraceEvent)`
  với các kind GenStart/GenEnd/ToolStart/ToolEnd. `OnToolCall`/`OnToolResult`
  vẫn giữ để chat hiện tool, nhưng trace không còn dùng chúng.
  Helper dùng chung tên là `trace.Turn`, không phải `TurnRecorder`.
- **Run bị mất khi gateway tắt:** `status = 'error'`, `level = WARNING`,
  `status_message = "gateway restarted before this run ended"`, thay vì thêm
  status `lost`. Cách này để các filter status cũ vẫn đúng.
- **`tokens` của một trace có tính cache read/write.** Đo trên coord.db thật:
  một turn $10.45 trước đây hiện 1.494 token (chỉ in + out), thật ra là 874k
  token tính cả cache. Cost là giá của toàn bộ số đó.
- **Không có event `trace.updated`:** trace đang chạy thì UI poll, view 2s
  và list 5s.
- **Đo migration trên bản copy coord.db thật** (2.792 run, 32MB): open cộng
  migrate v31 cộng backfill mất 260ms; `traces.list` 50 dòng mất <1ms;
  `traces.stats` 7 ngày mất 39ms; tree 79 run cộng insights mất 1ms.
- **Chưa làm:** gom các tool liên tiếp trong session view; P6.
