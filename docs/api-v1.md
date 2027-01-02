# Agent Trace 共享接口

## D01 已实现

`GET /api/calls` 保留原有字段。在 Codex JSONL 模式下，调用和上下文观测共享以下标识。前端按完整键比较，展示名称不参与关联。

| 字段 | 来源 | 用途 |
| --- | --- | --- |
| `projectId` | 会话首个非空 cwd，统一斜杠并去掉末尾分隔符 | 区分同名项目，页面仅在重名时附加六位短码 |
| `sessionKey` | 宿主、projectId、会话 ID | 关联调用与用量点，刷新重排后保持选择 |
| `callKey` | sessionKey、原始调用 ID | 调用去重、打开详情，仅出现在调用上 |

键是带类型前缀的字符串数组经 Go JSON 编码后的 SHA-256 十六进制摘要。调用方应视为不透明值。扫描文件名、扫描顺序和数字序号不参与 Codex 键计算。副本优先保留完成态调用和较长的用量历史。缺失调用 ID 时，每个文件只保留这类记录的总数和最后一条的源偏移，不新增调用或计入 skipped。根目录 `/` 与未指定目录分开处理。没有 cwd 时项目归入未指定，无法区分缺失目录且会话 ID 相同的来源。

Context Mode 使用 worktree、agent、session_id 及事件 seq 生成键。内置演示和旧版响应可缺省新字段，此时按原项目名、会话 ID、助手分组，按数字 id 查看调用。差异仍用 `POST /api/changes/{id}/{index}` 和 `X-Agent-Trace: view-diff`，id 取当前快照的数字值。

`main.go` 统一挂载 `registerTraceRoutes` 和 `registerAnalysisRoutes`，后者预留给 B。`web/src/main.tsx` 的 Board 用 `openSession(sessionKey)` 打开会话，用 `inspect(callKey)` 查看调用。A 维护 Timeline 和 FileReview，B 在 UsageReview 中展示该会话的 points。合成样例 `demo/codex` 的 example-login 应有 4 次调用、7 个有效输入点、1 次压缩。

## D02 索引状态

`GET /api/index/status` 在所有模式下可用。以下三个布尔字段表示初始化状态，不返回路径或底层错误。

| 状态 | enabled | ready | failed |
| --- | --- | --- | --- |
| 未启用 | false | false | false |
| 初始化中 | true | false | false |
| 表结构已就绪 | true | true | false |
| 初始化失败 | true | false | true |

仅 `-sessions <dir> -index <file>` 启用索引。初始化只接受空库或受支持版本的 Agent Trace 索引。重开时会核对应用标识、版本号和该版本各表在 `sqlite_schema` 中的建表语句。若语句文本与本版本不一致（包括手工调整格式），初始化失败并保留原库。

就绪仅表示表结构已建立或通过校验，本阶段仍沿用 `/api/calls`。分析组件可通过 `web/src/IndexStatus.tsx` 导出的 `TraceContext` 获取 `indexReady` 和当前会话的 `sessionKey`。

## D03 导入进度

首次读取和刷新 `/api/calls` 时按文件导入，每批最多 100 个完整行。事件以源路径摘要、代次和行首字节偏移去重。事件元数据、调用、用量及最后完整行的结束偏移一起提交。索引不保存原始行、命令参数或输出正文。

`GET /api/index/status` 增加当前扫描范围的四个字段。未启用时计数为 0。

- `committed` 是已提交的有效记录数，按来源行计数。
- `skipped` 是已提交批次中损坏或超长的行数。
- `partial` 是等待换行的尾行数，不消耗偏移。
- `retryable` 表示导入中断。表结构仍然可用，`ready` 和 `TraceContext.indexReady` 均为 true。查询只读取已提交的数据，刷新会从上次成功提交的位置重试。

## D04 来源校验与分析查询

v1 索引在事务中升级到 v2。首次遇到缺少摘要的旧游标时重建该文件。重启需重读已提交字节，校验 SHA-256 并在内存恢复待完成调用、轮次和用量去重状态。校验通过后仅导入完整的新行。增长文件也会核对已提交前缀。重建首批提交时同步替换旧代次的派生记录，并从其他副本恢复仍有效的调用。索引不保存日志正文。

`GET /api/index/status` 的 `resumed` 和 `rebuilt` 分别是从已校验游标恢复和已提交重建首批的文件数。后台采集（含 Live 刷新）产生的提示按文件保留到下一次前台扫描，重复读取状态不会清除提示。此后若无新恢复或重建，再次前台扫描时计数归零。若 `retryable` 为 true，后续批次可能尚未导入完。索引模式下补丁定位绑定来源、代次、偏移和内容，数字 id 仅用于请求当前差异，不用于排序。旧定位返回 409，请刷新当前会话再展开。

未写完的尾行不参与已提交前缀校验，即使尾行超过读取缓冲区也能查看此前有效的补丁。一次成功的目录遍历后，仅对当前进程已跟踪且确认消失的来源清理索引派生记录，并在同一事务里从其余副本恢复调用状态。保留代次，清空游标偏移和旧摘要，原路径重新出现时重新导入。没有路径证据的历史来源不做推断清理。

重建首批提交失败时，当前进程保留上次已提交的调用和用量，隐藏失效的文件差异。重启后若无可恢复的内存快照，需等重试成功才能看到该来源。

分析模块通过 `registerAnalysisRoutes(mux, read)` 接收只读函数 `read(ctx, projectID, sessionKey)`，返回 `[]Call`、`[]sessionObservation` 和错误。两键都必须匹配。调用按时间及稳定键倒序，用量保留记录顺序。结果取自最近一次扫描发布的已提交快照，查询不触发扫描。未启用索引、初始化失败、尚未发布快照或扫描中断且没有匹配记录时返回 `errIndexUnavailable`。完整扫描后范围不匹配才返回 `sql.ErrNoRows`。D05 统计接口由分析模块接入。

## D05 会话统计与趋势

`GET /api/sessions/{id}/stats` 通过 D04 的只读入口只读取单个会话：路径 `id` 为 `sessionKey`，查询参数 `projectId` 为必填的项目键，两键共同限定范围。缺少 `projectId` 返回 400；会话不存在或项目不匹配返回 404；索引未启用、未就绪或导入中断返回 503；响应不包含路径或底层错误。`Cache-Control: no-store` 并保持本地访问保护。

响应顶层直接包含 D02 的整段会话统计字段：`calls`、`duration`、`input`、`outputBytes`、`cost`；缺失量为 `null`，实测零保留 `0`，`cost` 暂无定价来源保持 `null`。缓存输入不叠加到 `input`。

同时返回：

- `sessionKey`、`projectId`：定位到的会话。
- `scope`：`{calls, points}`，表示整段会话纳入统计的调用数和用量观测数；与调用分页或筛选无关。
- `trend`：D03 趋势结果，基于同一会话的全部观测，位置使用 `sessionKey`、`turn`、`at`、`index`。
- `observations`：该会话的用量观测元数据（不含原始问答或输出正文），供逐次记录表展示。
- `sources`：有效输入观测的来源标签，按首次出现顺序。

`?include=stats` 只返回统计字段与 `scope`，省略 `trend`、`observations` 和 `sources`。

页面在索引就绪时监听当前 `sessionKey` 请求该接口：旧请求通过取消和会话键核对丢弃，切换会话时不显示上一会话的数字；加载中、404 空态、5xx 重试分别展示，并标出统计范围。同一会话的快照成功解析并替换后重新获取统计，即使用量点不变也能同步调用状态。等待新统计期间隐藏旧数字。快照请求暂时失败或解析失败时，保留上次的时间线与统计。旧模式保留基于已加载快照的本地用量面板。

## D08 后台采集与实时状态

仅显式指定 `-sessions <dir> -index <file>` 时启动后台采集。每次扫描结束后等待两秒再检查，未变动时跳过历史调用的重新汇总。手动扫描和后台采集共用导入游标。退出服务时取消采集并等待索引关闭。

`GET /api/live/status` 提供全部项目的索引进度和下列字段，响应不可缓存。普通查询不扫描文件。加 `?refresh=1` 时先尝试扫描，页面只有在刷新成功且 `retryable=false` 时才确认待更新的通知。未启用索引返回 404，初始化失败或手动扫描无法读取根目录返回 503。

| 字段 | 含义 |
| --- | --- |
| `lastSuccess` | 本次启动以来最近一次成功扫描或确认无变更的时间，Unix 毫秒，未成功时为 0 |
| `committedAt` | 最近一次成功导入事务的时间，Unix 毫秒，尚无提交时为 0。单纯轮询不修改该值 |
| `seq` | 已提交的最新通知序号，初始为 0。待更新次数按进入页面或上次成功刷新后的序号差计算 |

索引 v1、v2 在事务中升级到 v3。新增 `live_checkpoint` 和 `notifications`。调用新增或状态等派生字段变化时写入 `call`，来源失效时写入 `reset`。通知只含序号、时间、类型和必要的键，和导入游标同事务提交。提交成功后唤醒等待者，保留最新 1024 条以供后续重放。

## D09 实时推送与断线续传

仅显式索引模式提供 `GET /api/events`。返回不可缓存的 `text/event-stream`，每 15 秒发送注释心跳。SSE 的 `id` 为提交序号。初次连接用 `?after=序号` 从快照之后接收通知，未指定时从当前末尾开始。重连优先使用 `Last-Event-ID`。非法或负数游标返回 400，索引不可用返回 503。

- `call` 的 JSON 只有 `sessionKey`、`callKey`，不含正文。按序号去重，按会话回查，按调用键合并。
- 来源失效、序号超出当前上界或缺少待补发记录时发送 `reset`，数据为 `{}`。清除旧视图并重新获取快照，从新快照序号继续订阅。
- `GET /api/live/status?recent=1` 及手动刷新在进度之外返回 `recent` 数组。按开始时间和调用键倒序最多 20 条，含会话键、调用键、开始时间、项目名、会话名、工具和状态。可重复传 `sessionKey` 限定回查范围。普通进度轮询不带调用明细，不改变已接收的 SSE 序号。

## 后续索引模式约定

实时推送已在 D09 启用，告警、报告与对比接口留待后续开发。时间采用 Unix 毫秒，范围为左闭右开。缺失量为 null，实测零保留 0。

- `GET /api/events` 用 SSE id 传递已提交的递增序号。call、alert 和 reset 通知不带正文，按键回查详情。大输出告警要求已记录输出严格大于 102400 字节。
- `POST /api/learning/preview` 已按 D08 接入，见下文「D08 学习预览」。`POST /api/learning/reports` 绑定确认过的预览和 offline-mock，结果由 `GET /api/learning/reports/{id}` 获取。
- `POST /api/comparisons` 接收 projectId、tool、before 和 after，按调用开始时间分组。失败率分母仅含成功和失败，分母为零时返回 null，同时展示有效分母、排除数及覆盖率。

## D06 调用分页与时间线

显式索引模式下，`GET /api/sessions/{id}/calls?projectId=…` 读取已发布的单会话调用，路径中的 `id` 为 `sessionKey`。项目和会话必须同时匹配。请求不扫描日志，响应禁止缓存。旧模式不注册此路由。

- 返回 `{items, nextCursor}`，按开始时间和 `callKey` 倒序排列。`limit` 默认为 25，可选 1 至 100，末页的 `nextCursor` 为 null。
- 可组合 `tool`、`status` 和 `callKey` 精确筛选。状态取 `success`、`failed`、`unknown` 或 `pending`，未完成优先于结果状态。当前会话没有对应调用时返回空数组。筛选和翻页不改变整段会话统计。
- 续页将 `nextCursor` 作为 `cursor` 原样传回。无效参数、复用其他项目、会话或筛选条件的游标返回 400。调用数据发生变化（包括补写完成状态）时旧游标返回 409，应刷新会话后从首页重新加载。查无该会话返回 404，索引不可用、尚未发布快照或扫描中断且查无匹配时返回 503。

`GET /api/sessions/{id}/snapshot?projectId=…&view=timeline` 返回同一快照的首批至多 25 条 `calls` 及 `nextCursor`，续页使用上述调用接口。另含整段会话的 `context`、按调用倒序首次出现去重的工具名 `tools`、带文件变更元数据的调用 `edits`（不含补丁正文）及最早调用时间 `startedAt`（无调用时省略）。不传 `view` 仍返回完整调用列表。

## D05 会话列表与单会话快照

仅在显式索引模式下注册以下两个 GET 接口。旧模式首次请求列表返回 404，页面回到原面板。索引初始化失败或会话目录不可用时列表返回 503，页面提供重试。响应禁止缓存。

- `/api/sessions` 可选 `projectId`，按最近活动时间和 `sessionKey` 倒序排列。最近活动取有效记录中的最新时间，包括工具返回事件。`limit` 默认为 25，范围为 1 到 100。响应含 `items`、`nextCursor`、`skipped`，首批另含项目键到名称的映射 `projects`。每条摘要含双键、`session`、`project`、`at`、`calls` 和 `failures`，后两项为次数。末页 `nextCursor` 为 null。
- 翻页时保持项目范围并把上次的 `nextCursor` 作为 `cursor` 传回。无效参数或跨项目游标返回 400。首页刷新发布快照，续页复用快照。服务重启后首次续页会重建快照。已发布的会话摘要列表发生变化时，旧游标返回 409，需重新加载首页。
- `/api/sessions/{id}/snapshot?projectId=…` 用路径中的 `sessionKey` 和必填的项目键读取单个会话，返回 `calls` 数组及可选的 `context` 用量观测。请求不触发扫描。项目参数缺失、为空或重复返回 400。完整扫描后查无匹配返回 404，页面清除旧详情并返回当前范围的会话列表。索引不可用、快照尚未发布或扫描中断且查无匹配时返回 503。

## D06 学习候选

`GET /api/learning/candidates` 在用户确认学习范围后按需构造临时问答位置索引，不随页面加载、快照刷新或索引导入扫描会话。临时索引只存在于本次请求的处理过程中，仅记录会话键、项目、轮次、角色、消息时间与内容摘要，不保存或回传问答正文，也不向 SQLite 写入任何行。

查询参数：

- `from`、`to`：必填，Unix 毫秒，左闭右开 `[from, to)`；缺省、非整数、负数或 `to <= from` 返回 400。
- `projectId`：可选；提供时 `items` 只包含该项目。`projects` 始终列出该范围内出现过的项目，供页面切换。

响应：

- `from`、`to`、`projectId`（提供时回显）。
- `projects`：`{projectId, name}`，按名称及项目键排序；`name` 仅为目录末段，不含路径。
- `items`：按会话首次命中的消息时间升序，同一时间按 `sessionKey` 排序。每项包含 `projectId`、`projectName`、`sessionKey`、`firstAt`、`lastAt`、`snippetCount` 与 `snippets`。
- `snippets`：本次过滤后的片段总数。每个片段含 `id`、`at`、`turn`、`role`；`id` 为会话键、轮次、消息时间、角色与正文摘要计算的不透明稳定键。列表不返回正文、原文长度、绝对路径或底层错误。
- 会话只包含 `[from, to)` 内的片段；跨午夜的会话按消息时间切分。只含 user/assistant 问答、没有工具调用的会话同样出现在候选中。

未启用会话目录（如 `-demo` 或旧模式）以及会话目录不可读时返回 503。`Cache-Control: no-store` 并保持现有本地访问保护。页面在范围变化或跨本地午夜时丢弃旧结果；切换项目和重试前按当前本地日期复核已确认的窗口，日期范围已变化时取消未完成的请求、清空候选并要求重新确认，自定义日期不变时仍按原范围查询。

## D07 学习选区

候选列表上勾选的结果以显式片段列表提交，结构为 `{from, to, items}`：`from`、`to` 与候选查询使用同一个已确认窗口（Unix 毫秒，左闭右开），`items` 每项是 `{projectId, sessionKey, snippetId}`，项目随条目携带，因此「全部项目」下跨项目的选区也用同一种结构。页面把会话勾选和逐片段排除都展开成这个列表，不传勾选状态。

服务端复用选区校验函数 `validateLearningSelection`（`learn_selection.go`）得到允许集合：

- `from`、`to` 走与候选相同的窗口校验，越界、反序返回原错误。
- `items` 为空返回 `ErrLearningSelectionEmpty`。
- 每个片段必须命中该窗口下的候选位置，且位置的 `projectId`、`sessionKey` 与提交值都一致；项目不符、缺少项目、会话不符、时间不在 `[from, to)` 内或片段 ID 不存在都返回 `ErrLearningSelectionOutOfRange`，错误里只带被拒条目的序号，不回显片段、会话或项目。
- 重复提交的同一片段只保留一次；返回的 `Items` 按消息时间、`sessionKey`、片段 ID 排序，`Sessions` 为同序去重后的会话键。

页面行为：切换范围、重新查询、切换项目、候选读取失败或跨本地午夜丢弃候选时，选区、展开的行和就绪提示一起清空，不保留上一批材料的选择；空选区时「下一步：预览所选片段」和「清空选择」不可用并提示至少勾选一个片段；选中统计只计当前列表内的片段。「下一步：预览所选片段」把同一选区结构提交给 `POST /api/learning/preview`（见下文「D08 学习预览」）做回读与来源变更校验，成功后才显示预览面板和就绪统计。

冒烟（合成数据，隔离 `HOME`、`CODEX_HOME`）：

```sh
npm run build --prefix web && go build -o bin/agent-trace .
go test -run 'TestValidateLearningSelection' ./...
node --test web/learn.test.mjs
```

## D08 学习预览

`POST /api/learning/preview` 接收与 D07 选区相同的请求体 `{from, to, items}`，只回读已选中的问答消息并脱敏，不写 SQLite 或运行日志、不调用外部模型。响应禁止缓存。

服务端流程：

- 先按 D06 相同规则重新列出当前会话目录中的消息位置，用于校验选区；扫描期间只保留路径、偏移、行大小、行摘要和文件身份等定位元数据，不在内存保留任何会话的消息正文（包括未选中的会话），再按内容摘要生成片段 ID。选区校验使用 `validateLearningSelection`；空选区、非法窗口、畸形请求体（含未知字段、超过 1 MiB）以及合法 JSON 后的多余数据或超限空白都返回 400。
- 越界、伪造或已不存在的片段 ID，项目或会话不符，以及来源文件被替换、改写后旧片段 ID 不再命中，均返回 409 与 `{"error": "...", "code": "reselect"}`，错误不回显片段、会话或项目标识。
- 对每个选中的片段重新打开来源文件，核对打开文件的身份（与扫描时是同一文件）并按偏移读取原行复核行摘要，再按解析出的消息重算片段 ID；任一步不一致都返回 409。只有复核通过的文本才会进入脱敏步骤。
- 返回前移除敏感内容：围栏代码块（已闭合或未闭合）、私钥块（`-----BEGIN … PRIVATE KEY-----` 到结束标记，未闭合时隐藏到文本末尾）、原生补丁块（`*** Begin Patch` 到 `*** End Patch`，未闭合同样隐藏到末尾）、`Command output:` 起始的多行命令结果（隐藏到下一个空行，块外问答保留）、unified diff 片段、`Exit code:` 等命令结果行以及常见凭据样式（`sk-`、`ghp_`、AWS Key、`Bearer`、`token=`/`password=`/`api_key=`）替换为「[已移除…]」标记；单条文本超过 2000 字符时截断并标记。
- 仅在本进程内存中保存选择摘要、窗口和脱敏片段，有效期 10 分钟、最多 64 条；响应返回临时 `previewId`、`selectionDigest`、`sessions`、`snippets`（含 `projectId`、`projectName`、`sessionKey`、`snippetId`、`at`、`turn`、`role`、`text`、`redacted`、`truncated`）、`target: "offline-mock"` 与 `modelCalls: 0`。内存条目与响应都不包含来源路径、行偏移、原始差异或未脱敏正文。

页面行为：点击「下一步：预览所选片段」后展示加载状态与取消按钮；成功后面板列出所选窗口、片段时间和脱敏正文，标出目标离线模拟器与模型调用 0 次，并在脱敏或截断的片段上显示标记。取消预览、修改选区、切换范围或项目、重新查询会清空面板并取消未完成的请求；收到 409 时清空旧选区和预览并提示「来源已变化，请重新选择片段。」。

冒烟（合成数据，隔离 `HOME`、`CODEX_HOME`）：

```sh
npm run build --prefix web && go build -o bin/agent-trace .
go test -run 'TestLearningPreview|TestRedactLearningText' ./...
node --test web/learn.test.mjs
```
