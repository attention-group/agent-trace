# Agent Trace API 与模块约定 v1

Day 01 草案，由 A 维护；双方在 D01 评审后以本文为准。B 在 D01 只改用量模块与测试，不改主入口、`ReviewPanel` 与键推导。

## 1. 稳定标识

调用与用量观测都需要跨刷新、跨扫描顺序稳定的定位。D01 起，Codex 快照中的 `Call` 与 `Observation` 增加以下字段（旧数据缺省时前端回退旧行为）：

| 字段 | 含义 | 是否稳定 |
| --- | --- | --- |
| `projectId` | 项目标识，`prj_` + 16 位十六进制 | 是；由规范化后的项目路径推导，不返回原始绝对路径 |
| `sessionKey` | 会话标识，`ses_` + 16 位十六进制 | 是；由宿主、`projectId`、会话 ID 推导 |
| `callKey` | 调用标识，`cal_` + 16 位十六进制 | 是；由 `sessionKey`、调用 ID 推导 |
| `id` | 原有数字序号 | 否；仅保留给 `POST /api/changes/{id}/{index}` 回读差异与旧版兼容 |

### 推导规则

`digest(parts...)` = 对每个部分依次写入 UTF-8 字节和 `0x00` 后计算 SHA-256，取前 16 个十六进制字符。

- 宿主 `host` = `agent`（`codex`、`claude-code` 等；为空时按 `codex`）。
- 项目路径 = `cwd`（Codex）或 `worktree`（Context Mode 只读库）规范化为 `/` 分隔并清理后的路径。
- `projectId` = `prj_` + `digest("project", 项目路径)`；来源没有路径时回退 `digest("project-name", 显示项目名)`。
- `sessionKey` = `ses_` + `digest("session", host, projectId, sessionID)`。
- `callKey` = `cal_` + `digest("call", sessionKey, callID)`；Context Mode 只读库没有调用 ID，使用事件序号 `seq:<id>` 作为 `callID`。

### 约束

- 扫描顺序、源文件路径与数字 `id` 不参与任何键。同一会话改变文件遍历顺序时 `projectId`/`sessionKey`/`callKey` 不变。
- 两个同名目录（如 `/a/shop` 与 `/b/shop`）即使会话 ID、调用 ID 相同，`projectId` 不同，`sessionKey`/`callKey` 也不同；快照按 `callKey` 去重，用量点按 `sessionKey` 归组，不串数据，副本不多计。
- 工具事件缺少 `call_id` 时不生成 `Call` 与 `callKey`，只作为来源事件存在，快照在 `unkeyed` 中计数；用量、压缩等本身没有调用 ID 的事件只产生 `Observation`，不产生调用。
- `context[]` 中的 `Observation` 同样带 `projectId` 与 `sessionKey`，与 `Call` 使用同一套推导，保证用量点能挂回正确会话。
- 旧数据（`demo/events.json`、未升级的响应）没有这些字段：`web/src/trace.ts` 的 `sessionKey(c)` 回退为 `JSON.stringify([c.project, c.session, c.agent])`，`callKey(c)` 回退为 `"id:" + c.id`；排序在同一时间戳时优先按 `callKey` 倒序，旧数据仍按数字 `id` 倒序。
- 绝对路径不得出现在 `/api/calls` 响应、日志与页面中；`projectId` 是路径摘要，不可直接还原路径。

### example-login 参考值

`demo/codex/rollout-example.jsonl`：`cwd = /sample/shop`，`session = example-login`，4 次调用、7 个有效输入点、1 次压缩。

| 项 | 值 |
| --- | --- |
| `projectId` | `prj_02220ce10f29ec9c` |
| `sessionKey` | `ses_c2bf1c4b9485f0f7` |

| `call_id` | 工具 | 轮次 | 本轮扫描数字 `id` 参考 | `callKey` |
| --- | --- | --- | --- | --- |
| `run-1` | `exec_command` | 1 | 1 | `cal_34276462428dd7ee` |
| `patch-1` | `apply_patch` | 1 | 2 | `cal_d9f13361618279ca` |
| `patch-2` | `apply_patch`（FileChange） | 2 | 3 | `cal_0d8744396dea4e78` |
| `run-2` | `exec_command` | 2 | 4 | `cal_df12a34144ec13d0` |

数字 `id` 随扫描顺序分配，只用于当前快照内的差异回读，不应被前端当作跨刷新标识。

## 2. 接口

### 现有接口

- `GET /api/calls`
  - Codex 快照：`{source:"codex", demo:false, truncated, skipped, unkeyed?, calls:[Call], context:[Observation]}`。`Call` 新增 `projectId`、`sessionKey`、`callKey`；`Observation` 新增 `projectId`、`sessionKey`（均可省略）。
  - 演示模式：内嵌 `demo/events.json`，不带新键，前端走旧版回退。
  - `-db` 只读模式：`calls[]` 带新键，`callID` 为 `seq:<id>`。
- `POST /api/changes/{id}/{index}`
  - 继续使用数字 `id` 与文件序号回读补丁；要求请求头 `X-Agent-Trace: view-diff`，响应 `Cache-Control: no-store`，最多 400 行或 64 KiB，来源变化返回 409。

### 路由注册入口

| 函数 | 文件 | 归属 | 当前注册 |
| --- | --- | --- | --- |
| `registerReviewRoutes(mux, db, sessions)` | `routes.go` | A | `GET /api/calls`、`POST /api/changes/{id}/{index}` |
| `registerAnalysisRoutes(mux, db, sessions)` | `routes_analysis.go` | B | 预留，暂不注册路由 |

`main.go` 的 `handler` 只依次调用这两个函数；双方新增路由写进各自函数，不直接修改 `main.go`，避免同文件冲突。

### 后续预留接口（D02 起按计划逐步启用，当前未注册）

- 仅在显式索引模式启用的接口：`GET /api/sessions`、`GET /api/sessions/{id}/calls`、`GET /api/sessions/{id}/stats`、`GET /api/events`、`/api/learning/*`、`POST /api/comparisons`。旧模式请求这些接口返回 404，服务异常返回 5xx，不能把故障当成旧模式。
- 分页接口返回 `{items, nextCursor}`；`limit` 默认 25、上限 100，末页 `nextCursor` 为 `null`。会话按最近活动、调用按开始时间，再按稳定键倒序。游标绑定筛选范围，数据变化时允许要求重载。项目传 `projectId`，调用筛选传 `tool`、`status`，精确定位传 `callKey`。
- 时间统一为 Unix 毫秒，区间 `[from, to)`，展示用本地时区；区分成功、失败、未知、未完成。统计缺失量为 `null`，已测零值为 `0`。
- `GET /api/events` 用 SSE 的 `id` 传递已提交的递增序号，事件类型含 `call`、`alert`、`reset`；用 `sessionKey` 与 `callKey` 定位记录，详情按需查询，通知不传正文。初版告警条件为已记录输出大于 102400 字节。
- 学习候选走独立的 `GET /api/learning/candidates`；`POST /api/learning/preview` 返回临时 `previewId` 与脱敏片段；`POST /api/learning/reports` 必须绑定已确认预览与 `offline-mock` 目标，`GET /api/learning/reports/{id}` 读取结果。
- `POST /api/comparisons` 接收 `projectId`、`tool`、`before`、`after`；按调用开始时间归组，分母仅含成功与失败，分母为零返回 `null`；必须展示有效分母、排除数与覆盖率。

## 3. 前端组件入口

- `web/src/trace.ts`
  - `Call`、`Observation`、`Session` 类型增加可选 `projectId`、`sessionKey`、`callKey`。
  - `sessionKey(c)`、`callKey(c)` 优先使用后端稳定键，缺省回退旧规则。
  - `recent(a, b)` 为时间线/快照排序：时间倒序，其次 `callKey` 倒序，旧数据按数字 `id` 倒序。
  - `sessionGroups(calls, observations)` 用 `sessionKey` 分组，调用与用量点共用同一键。
- 复盘组件（A）：`web/src/ReviewPanel.tsx` 导出 `ReviewPanel({calls})`，负责文件修改与差异回看。
- 分析组件（B）：`web/src/SessionReview.tsx` 导出 `SessionReview({calls, points})`，D01 起只保留用量趋势，由 B 维护；A 已把文件修改小节移到 `ReviewPanel`。
- 主入口 `web/src/main.tsx` 在会话详情中分开挂载：先 `SessionReview`（分析），再 `ReviewPanel`（复盘）。
  - `locateSession(sessionKey)`：按稳定会话键切换/保留当前会话；列表重排或刷新后选中状态不丢。
  - `locateCall(callKey)`：按稳定调用键打开调用详情，时间线行 `key` 也使用 `callKey`；旧数据回退 `"id:" + id`。
  - 前端不再用数字 `id` 作为行 `key` 或选中依据。

## 4. 双方 D01 联调边界

- B 只修改用量模块与测试（`context_usage.go`、`SessionReview.tsx` 的用量部分、独立测试文件），不改 `main.tsx`、`ReviewPanel.tsx`、`routes.go`。
- B 的 D01 验收：example-login 展示 7 个有效输入点、1 处压缩；重复上报不增加样本；零输入仍计为有效。
- 若需要调整共享键、路由注册或组件入口，先在本文件记录并由 A 更新。
