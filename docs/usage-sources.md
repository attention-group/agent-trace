# 用量观测来源与有效点数（D01 · B）

本文只约定 `context_usage.go` 的观测点与 `SessionReview.tsx` 用量视图。共享键（`projectId` / `sessionKey` / `callKey`）、路由注册与组件入口以 A 的 `docs/api-v1.md` 为准。

## 观测来源 `source`

`observation` 新增可选字段 `source`，只标记来源流，不参与去重判断。

| `source` | 来源记录 | 说明 |
| --- | --- | --- |
| `token_count` | `event_msg` / `token_count` 且 `last_token_usage.input_tokens` 存在 | 宿主逐次上报，同一累计 `total_tokens` 重复时不再新增 |
| `token_usage_record` | `token_usage_record` 且 `usage.input_tokens` 存在 | 带 `response_id` 时按响应 ID 去重 |
| `compaction` | `compacted`、`context_compacted`、`item_completed` 的 `ContextCompaction`、`response_item` 的 `compaction` | 压缩节点独立标记，不是输入样本 |

镜像合并：相邻、不同来源、同项目同轮次、输入相同、间隔不超过 2 秒且输出相容（或缺失）的两条记录合并为一条。合并后保留主记录的字段并补全缓存、输出和窗口上限，`source` 用 `+` 记下两路来源（如 `token_count+token_usage_record`），重复来源只记一次。合并后不会继续吞并第三条相邻记录。

## 缺失与零值

| 情况 | Go 观测点 | 有效点数 | 页面 |
| --- | --- | --- | --- |
| `input_tokens` 缺失，或 `token_count` 无 `last_token_usage` | 不产生观测点 | 不计入 | 汇总项显示「未知」，逐次记录不补零 |
| `input_tokens` 为负数 | 不产生观测点 | 不计入 | 同上 |
| `input_tokens: 0` | 产生观测点 | 计入 | 显示 `0` |
| 压缩事件 | 产生压缩节点（相邻同轮次去重） | 不计入 | 橙色柱与「上下文压缩」行独立标记 |
| 旧数据没有 `source` | 不影响点数 | 按原规则计数 | 来源显示「未知」 |

- **有效点数** = 非压缩且 `input != nil` 的观测点数。
- **用量来源** = 这些有效点的 `source` 去重列表；镜像合并的点同时列出两路来源；没有有效点时显示「未知」。
- 缺失值与已测零值分开：缺失显示「未知」，`0` 按实测值展示和计数。逐次记录的 `窗口上限` 缺失沿用 `—`。
- 无效输入（缺失或负数）不更新去重状态：`token_usage_record` 的 `response_id` 和 `token_count` 的累计 `total_tokens` 只在输入有效后记录，随后更正为 `0` 的上报仍计为有效点，重复的有效上报仍只计一次。
- `token_count` 中的正值 `model_context_window` 属于窗口配置：即使该条缺少有效输入（被跳过、不产生观测点），仍会更新后续观测点使用的窗口上限。

## example-login 对照表

样例 `demo/codex/rollout-example.jsonl`，4 次调用（`run-1`、`patch-1`、`patch-2`、`run-2`）。

| # | 时间（UTC） | 类型 / 来源 | 输入 Token | 备注 |
| --- | --- | --- | --- | --- |
| 1 | 02:02 | 输入点 · `token_count` | 4,200 | 有效 |
| 2 | 02:05 | 输入点 · `token_count` | 6,800 | 有效 |
| 3 | 02:08 | 输入点 · `token_count` | 8,700 | 有效 |
| 4 | 02:10 | 输入点 · `token_count` | 10,200 | 有效 |
| 5 | 02:12 | 输入点 · `token_count` | 12,500 | 输入峰值 |
| 6 | 02:13 | 压缩节点 · `compaction` | — | 独立标记，不计入有效点 |
| 7 | 02:14 | 输入点 · `token_count` | 3,400 | 有效 |
| 8 | 02:17 | 输入点 · `token_count` | 3,900 | 最近输入 |

合计：`context` 共 8 条 = **7 个有效输入点 + 1 个压缩节点**；用量来源 `token_count`；输入峰值 12,500；最大单次增长 +2,600（4,200 → 6,800）；压缩后相邻差值为 −9,100（12,500 → 3,400）。

## 复现

```sh
go test -race -cover ./...
node --test scripts/trace.test.mjs
npm run build --prefix web
go build -o bin/agent-trace .
node --test web/dashboard.test.mjs
node --test web/usage.test.mjs
```

手工核对（隔离 HOME 与 CODEX_HOME，避免读取个人会话）：

```sh
home=$(mktemp -d)
HOME=$home CODEX_HOME=$home ./bin/agent-trace -sessions demo/codex -port 19556
# 打开 http://127.0.0.1:19556 → 会话记录 → example-login
# 或核对接口：GET /api/calls 中 context 数组的 source 字段
```
