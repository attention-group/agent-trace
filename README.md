# Agent Trace

[![CI](https://github.com/attention-group/agent-trace/actions/workflows/ci.yml/badge.svg)](https://github.com/attention-group/agent-trace/actions/workflows/ci.yml)

**Agent Trace 是一款本地优先的 AI 编程助手可观测性与开发者成长工具。它以编程会话为线索，帮助开发者追踪执行过程、发现异常、优化工作流，并把解决问题的经验整理成可复习的个人知识。**

> Trace your agents. Optimize your workflow. Grow as a developer.

同一段调试经历有两种价值。你可以回看 Codex 在哪一步失败、改了哪个文件、重试花了多久。计划中的个人学习功能会把今天几段会话里反复遇到的问题放在一起，帮你梳理解决方法和下次可以独立完成的步骤。

## 四个核心场景

| 场景 | 你想知道什么 | 当前进度 |
| --- | --- | --- |
| 事后复盘 · Trace | 测试在哪一步失败？重试前改了什么？ | 已支持调用时间线、文件差异、退出码和上下文变化 |
| 实时监控 · Monitor | Agent 还在推进任务吗？何时值得介入？ | 可手动刷新查看未完成调用，实时推送和异常提醒待开发 |
| 长期优化 · Optimize | 调整项目规范后，同类任务的重试和耗时减少了吗？ | 可查看单次会话指标，跨会话效果对比计划在 v0.7 提供 |
| 个人学习 · Learn | 今天或过去几天解决了哪些问题？哪些知识值得复习？ | v0.6 计划从用户选定的多段会话生成学习笔记，附示例、复习题与来源 |

**当前预览版**重点支持事后复盘。个人学习已纳入产品规划，当前程序不会调用大模型生成笔记。计划中的学习功能由用户主动发起，可选择项目、会话和模型，发送到外部服务前可预览并排除敏感内容。详见[个人学习需求与示例](docs/PRD.md#个人学习)。

![Agent Trace 运行概览，使用合成会话](docs/dashboard.png)

## 默认读取本地 Codex 会话

准备 Go 1.26 或更高版本、Node.js 24.15 或更高版本、npm 和 Make。在仓库根目录运行以下命令，首次构建需要下载依赖。

运行下列命令后，浏览器首次请求数据时才会扫描本地会话。如果只想看合成数据，请改用 `make demo`。

```sh
make run
```

打开 [本地面板](http://127.0.0.1:9527/)。构建后可以直接运行 `./bin/agent-trace`，前端和样例已随 Go 程序一起打包。按 Ctrl+C 停止服务。

### 选择数据来源

| 启动方式 | 来源 |
| --- | --- |
| `./bin/agent-trace` | 默认读取 `$CODEX_HOME/sessions`，未设置时使用 `~/.codex/sessions` |
| `./bin/agent-trace -sessions /path/to/fixtures` | 只读取指定目录中的 JSONL，可使用自己构造的样本 |
| `./bin/agent-trace -demo` | 只使用内置演示数据 |
| `./bin/agent-trace -db /path/to/context.db` | 只读查询指定的 Context Mode 数据库 |

三个数据源选项互斥。目录不存在或不可读时会显示错误，不会自动切换到其他来源。服务仅监听本机回环地址，没有账号鉴权，切勿转发到公网。

仅在显式指定 `-sessions` 时可以加上 `-index`，例如 `./bin/agent-trace -sessions demo/codex -index ./bin/trace.db`。请指定独立的索引文件，父目录需已存在。首次打开和点击刷新时，服务将事件元数据、调用摘要、用量和读取位置分批写入索引。导入中断时点击刷新重试。索引初始化失败时索引列表会提示重试。检查文件版本和目录权限后重启，或去掉 `-index` 使用普通复盘。不指定 `-index` 时不会创建数据库。

### 本地会话的统计范围

- 递归读取目录中的普通 `.jsonl` 文件，跳过符号链接。首次请求逐行解析，刷新时读取新增记录，识别新建、替换、缩短、删除的文件。重启后仍重新扫描并按来源、代次和行偏移去重。
- 读取 `session_meta`、`turn_context` 和 `response_item`，按会话和调用 ID 关联函数调用、自定义工具调用及对应输出。有上下文记录但没有工具调用的会话也可以查看。没有匹配开始记录的文件修改结果会作为单独编辑显示。
- 默认仅返回会话 ID、项目简称、工具元数据、文件修改摘要和用量。面板不展示提示词和命令参数。文件摘要包括项目内相对路径或外部文件名。点击「查看差异」后才会将对应的补丁正文发给本机浏览器，代码可能包含敏感信息。同名项目目录按项目键区分，重名时附加短码。
- 日志输出按已记录文本的 UTF-8 字节数统计，可能已截断。耗时优先使用有效的宿主时长。负数、纳秒分量越界或换算溢出的时长会被忽略，有可用的调用与结果时间差时保留该值。无结束记录时显示“未完成”，未提供明确状态的结果显示“未知”。不推断压缩率、Token 或费用。
- 末尾尚未换行的记录留待下次刷新，损坏或超过 16 MiB 的行跳过并提示。较大的目录首次打开需要等待扫描，当前没有后台监听。

### 用合成会话体验文件差异和上下文趋势

构建后运行以下命令。它只读取仓库自带的合成 JSONL，不扫描个人会话。

```sh
make build
./bin/agent-trace -sessions demo/codex
```

进入「会话记录」→「example-login」。在「文件修改」里查看登录逻辑和测试文件的差异。在「上下文变化」里选择某一栏，或展开逐次记录，对照输入峰值、相邻变化与压缩节点。

![合成会话的上下文趋势和补丁详情](docs/session-review.png)

- 文件修改支持 `apply_patch` 请求、`patch_apply_end` 及 `FileChange` 事件。历史补丁可能只记录了请求。普通 Shell 命令写入的文件如果没有对应记录，面板无法还原。
- 上下文取自 `token_count.info.last_token_usage` 或 `token_usage_record.usage` 的单次输入 Token。窗口上限、缓存输入和输出按可用字段展示。不会用累计用量、字节数或输入量下降来推断当前占用或压缩事件。

### 用演示模式定位一次失败

使用 `make demo` 启动以下示例。

1. 在「运行概览」的调用记录中选择「失败」，打开最近的 `npm test -- login`，查看退出码 1。
2. 点击「查看会话时间线」，检查最后三条调用。第一次测试失败，随后修改 `src/login.ts`，第二次测试成功。
3. 在「工具分析」选择 `ctx_execute`，点击「原始输出」按大小排序。也可以在顶部切换项目，比较调用分布和返回大小。

内置的 2 个项目、7 个会话和 71 次调用均为合成样例。示例命令没有实际执行。演示模式不会扫描个人日志。

## 读取 Context Mode 数据库

将路径换成本机已有的 `context.db`。如果演示服务仍在运行，可以让第二个进程使用另一个端口。

```sh
./bin/agent-trace -db "/path/to/context.db" -port 9528
```

打开 [只读面板](http://127.0.0.1:9528/)，点击「刷新」重新查询。服务只监听 `127.0.0.1`，没有账号鉴权，请勿转发到公网。

- **读取范围**　需要包含 `subagent` 列的 Context Mode 事件表。每次按序号读取最近 5,000 条工具调用，超过上限时在页面提示。同名目录按工作目录生成的项目键区分。
- **隐私**　接口返回项目简称、会话 ID、助手、工具名、轮次、状态、退出码、时间与字节数等元数据。真实模式不读取提示词、命令参数、文件路径和输出正文，操作摘要只显示事件类型。
- **统计口径**　沿用 `ctx_stats` 对调用的筛选，排除无工具名、`cost` 和 `ctx_stats` 记录。按会话、助手和子助手分组，分别计算 `max(0, 原始输出总字节 − 返回总字节)` 后汇总，除以原始输出总字节得到节省率。后续检索返回的内容也会占用上下文。该指标仅覆盖已加载的调用，不等同于模型计费或 Token 节省率。

## 如何复用 Context Mode

[样例生成脚本](scripts/sample.mjs) 直接加载 [Context Mode 源码](https://github.com/attention-group/context-mode/tree/1744e42124655a7b5a635b0b64d770488882b932/src/core)，使用 `chunkText` 和 `selectChunksInMemory` 从合成输出选取内容，再通过 `openDb`、`ownCallRow`、`appendEvent` 和 `readSessionEvents` 写入、读回 SQLite 事件。脚本在 `.agent-trace/` 下新建一次性样例库，并更新 `demo/events.json`。

只有重新生成样例才需要 Context Mode 源码。默认使用同级目录 `../context-mode`，也可以指定 `CONTEXT_MODE_DIR`。

```sh
make sample
make build
```

## 自动化测试

[GitHub Actions](.github/workflows/ci.yml) 在推送、拉取请求和手动触发时执行 TypeScript 类型检查、Vite 构建、Go 格式和依赖检查、`go vet`、竞态检测、SQLite 只读与隐私测试、统计测试，以及 Chrome 端到端测试。CI 只使用合成数据。浏览器测试会把服务进程的 HOME 和 CODEX_HOME 指向一次性临时目录。

```sh
make test
go test -race -cover ./...
make build
node --test web/dashboard.test.mjs
```

最后一项需要本机安装 Google Chrome，会临时启动 `127.0.0.1:19527`，验证失败排查、工具分析、项目切换及窄屏布局，结束后停止临时服务。

## 产品与开发文档

- [产品需求](docs/PRD.md) 说明四个核心场景、目标用户、报告示例和验收条件。
- [八阶段开发路线图](docs/roadmap.md) 区分已完成的能力与各版本的后续工作。
- [技术架构](docs/architecture.md) 展示当前的本地数据流，以及实时监控、跨会话分析和个人学习的目标设计。
