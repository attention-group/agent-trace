# Agent Trace

[![CI](https://github.com/attention-group/agent-trace/actions/workflows/ci.yml/badge.svg)](https://github.com/attention-group/agent-trace/actions/workflows/ci.yml)

Agent Trace 是面向 AI 编程助手的本地可观测性面板。遇到助手反复运行测试时，可以从失败记录进入会话，看看两次测试之间改了什么，再核对哪些工具返回了最多内容。

![Agent Trace 运行概览，使用合成会话](docs/dashboard.png)

## 运行预览版

准备 Go 1.26 或更高版本、Node.js 24.15 或更高版本、npm 和 Make。在仓库根目录运行以下命令，首次构建需要下载依赖。

```sh
make demo
```

打开 [本地面板](http://127.0.0.1:9527/)。构建后可以直接运行 `./bin/agent-trace`，前端和样例已随 Go 程序一起打包。按 Ctrl+C 停止服务。

### 试着定位一次失败

1. 在「运行概览」的调用记录中选择「失败」，打开最近的 `npm test -- login`，查看退出码 1。
2. 点击「查看会话时间线」，检查最后三条调用。第一次测试失败，随后修改 `src/login.ts`，第二次测试成功。
3. 在「工具分析」选择 `ctx_execute`，点击「原始输出」按大小排序。也可以在顶部切换项目，比较调用分布和返回大小。

内置的 2 个项目、7 个会话和 71 次调用均为合成样例。示例命令没有实际执行。面板不会自动扫描个人日志。

## 读取 Context Mode 数据库

将路径换成本机已有的 `context.db`。如果演示服务仍在运行，可以让第二个进程使用另一个端口。

```sh
./bin/agent-trace -db "/path/to/context.db" -port 9528
```

打开 [只读面板](http://127.0.0.1:9528/)，点击「刷新」重新查询。服务只监听 `127.0.0.1`，没有账号鉴权，请勿转发到公网。

- **读取范围**　需要包含 `subagent` 列的 Context Mode 事件表。每次按序号读取最近 5,000 条工具调用，超过上限时在页面提示。仅按工作目录末级名称区分项目，同名目录会合并展示。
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

[GitHub Actions](.github/workflows/ci.yml) 在推送、拉取请求和手动触发时执行 TypeScript 类型检查、Vite 构建、Go 格式和依赖检查、`go vet`、竞态检测、SQLite 只读与隐私测试、统计测试，以及 Chrome 端到端测试。CI 使用已提交的合成样例，无需私人数据库。

```sh
make test
go test -race -cover ./...
make build
node --test web/dashboard.test.mjs
```

最后一项需要本机安装 Google Chrome，会临时启动 `127.0.0.1:19527`，验证失败排查、工具分析、项目切换及窄屏布局，结束后停止临时服务。

## 后续开发

预览版用 Go 标准库 HTTP 服务、SQLite、React 和 TypeScript 验证会话复盘流程。独立导入 Codex JSONL、实时 Hook、耗时及 Token 分析仍在规划中。

- [六阶段开发路线图](docs/roadmap.md) 列出各版本的功能、优先级与验收场景。
- [产品需求](docs/PRD.md) 定义目标使用场景和数据边界。
- [技术架构](docs/architecture.md) 描述后续独立采集器的设计。
