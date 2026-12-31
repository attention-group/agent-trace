import { useEffect, useRef, useState, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import {
  Activity,
  LayoutDashboard,
  MessagesSquare,
  Wrench,
  MessageSquare,
  Database,
  ChevronDown,
  ChevronRight,
  FolderGit2,
  RefreshCw,
  Search,
  X,
  Terminal,
  FileText,
  FilePenLine,
  ArrowLeft,
  CalendarDays,
  ArrowDownUp,
  CircleHelp,
} from "lucide-react";
import {
  agent,
  date,
  failures,
  bytes,
  duration,
  callKey,
  projectKey,
  sessionKey,
  sessionGroups,
  size,
  status,
  sum,
  summary,
  time,
  title,
  tools,
  type Call,
  type Snapshot,
} from "./trace";
import { useCallPages } from "./useCallPages";
import { useDashboard } from "./useDashboard";
import { Charts, Metrics } from "./Charts";
import { IndexStatus, TraceContext, useIndexStatus } from "./IndexStatus";
import { Live } from "./Live";
import "./style.css";

import { Files, FileReview, UsageReview } from "./SessionReview";
const pages = ["运行概览", "会话记录", "工具分析", "实时采集"] as const;
const icons = [LayoutDashboard, MessagesSquare, Wrench, Activity];
const toolIcons: Record<string, typeof Terminal> = {
  Read: FileText,
  apply_patch: FilePenLine,
  ctx_search: Search,
  Bash: Terminal,
  ctx_execute: Terminal,
};

function Tool({ name }: { name: string }) {
  const Icon = toolIcons[name] || Wrench;
  return (
    <span className="tool flex">
      <span
        className={"badge " + (name.startsWith("ctx_") ? "ctx" : name === "Read" ? "read" : "")}
      >
        <Icon size={15} />
      </span>
      {name}
    </span>
  );
}

function Dialog({
  heading,
  close,
  children,
}: {
  heading: string;
  close: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    ref.current?.showModal();
  }, []);
  return (
    <dialog
      ref={ref}
      onCancel={close}
      onClick={(e) => {
        if (e.target === e.currentTarget) close();
      }}
    >
      <article>
        <div className="between">
          <h2>{heading}</h2>
          <button aria-label="关闭" className="icon" onClick={close}>
            <X size={18} />
          </button>
        </div>
        {children}
      </article>
    </dialog>
  );
}

function Timeline({
  calls,
  heading,
  inspect,
  snapshot,
  ascending = false,
  local,
}: {
  calls: Call[];
  heading: string;
  inspect: (call: Call) => void;
  snapshot?: Snapshot;
  ascending?: boolean;
  local: boolean;
}) {
  const [query, setQuery] = useState("");
  const [state, setState] = useState("");
  const [tool, setTool] = useState("");
  const [order, setOrder] = useState(ascending ? "正序" : "倒序");
  const [count, setCount] = useState(25);
  const [picked, pick] = useState("");
  const [focus, setFocus] = useState("");
  const pages = useCallPages(snapshot, tool, state, focus);
  const rows = pages?.items ?? calls;
  const visible = rows.filter(
    (c) =>
      (!focus || c.callKey === focus) &&
      (!state || status(c) === state) &&
      (!tool || c.tool === tool) &&
      [c.tool, c.project, c.session, summary(c), title(c), agent(c)]
        .join(" ")
        .toLowerCase()
        .includes(query.trim().toLowerCase()),
  );
  if (order === "正序") visible.reverse();
  if (order === "输出") visible.sort((a, b) => bytes(b) - bytes(a));
  // Filtering and paging should not change the date format of a session.
  const latest = snapshot?.calls[0] ?? rows[0];
  const earliest = snapshot?.startedAt ?? rows.at(-1)?.at;
  const days = latest && earliest != null && date(latest.at) !== date(earliest);
  function reset(key = "") {
    setState("");
    setTool("");
    setQuery("");
    setFocus(key);
    setCount(25);
  }
  return (
    <section className="table">
      <div className="between filters">
        <h2>
          {heading} <small>{visible.length}{pages?.nextCursor ? "+" : ""}</small>
        </h2>
        <div className="flex">
          <label className="search flex">
            <Search size={15} />
            <input
              type="search"
              placeholder={pages ? "搜索已加载调用" : "搜索调用或会话"}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
          </label>
          <select value={tool} aria-label="按工具筛选" onChange={(e) => { setFocus(""); setTool(e.target.value); }}>
            <option value="">全部工具</option>
            {(snapshot?.tools ?? tools(calls).map(([c]) => c.tool)).map((name) => (
              <option key={name}>{name}</option>
            ))}
          </select>
          <select value={state} aria-label="按状态筛选" onChange={(e) => { setFocus(""); setState(e.target.value); }}>
            <option value="">全部状态</option>
            <option>失败</option>
            <option>成功</option>
            <option>未知</option>
            {local && <option>未完成</option>}
          </select>
          {snapshot && (state || tool || focus || query) && (
            <button onClick={() => reset()}>全部调用</button>
          )}
          {snapshot && picked && !focus && !visible.some((c) => c.callKey === picked) && (
            <button onClick={() => reset(picked)}>定位已选调用</button>
          )}
        </div>
      </div>
      <div className="scroll">
        <table>
          <thead>
            <tr>
              <th>
                <button
                  className="flex"
                  onClick={() => setOrder(order === "正序" ? "倒序" : "正序")}
                >
                  时间 <ArrowDownUp size={12} />
                </button>
              </th>
              <th>工具</th>
              <th>操作摘要</th>
              <th>状态</th>
              <th>
                <button
                  className="flex"
                  onClick={() => setOrder(order === "输出" ? "倒序" : "输出")}
                >
                  {local ? "日志输出" : "原始输出"} <ArrowDownUp size={12} />
                </button>
              </th>
              <th>{local ? "耗时" : "返回大小"}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {(pages ? visible : visible.slice(0, count)).map((c) => (
              <tr key={callKey(c)} aria-selected={!!picked && picked === c.callKey}
                onClick={() => { pick(c.callKey ?? ""); inspect(c); }}>
                <td>
                  {days ? date(c.at).slice(5) + " " : ""}
                  {time(c.at)}
                </td>
                <td>
                  <Tool name={c.tool} />
                </td>
                <td>
                  <button className="summary">{summary(c)}</button>
                </td>
                <td>
                  <span className={"state s" + c.ok}>
                    <i />
                    {status(c)}
                  </span>
                </td>
                <td>{local && c.outputBytes == null ? "—" : size(bytes(c))}</td>
                <td>{local ? duration(c.durationMs) : size(c.returned)}</td>
                <td>
                  <ChevronRight size={15} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {pages?.error && (
        <div role="alert" className="index-status retry">
          {pages.error}{!pages.stale && <button onClick={pages.load}>重试</button>}
        </div>
      )}
      {pages?.busy && <div className="empty">正在加载调用…</div>}
      {!visible.length && !pages?.busy && !pages?.error && (
        <div className="empty">{pages?.nextCursor ? "已加载的调用中没有匹配项" : "没有符合条件的调用"}</div>
      )}
      {pages?.nextCursor && !pages.error && (
        <button className="more" disabled={pages.busy} onClick={pages.load}>加载更多</button>
      )}
      {!pages && visible.length > count && (
        <button className="more" onClick={() => setCount(count + 25)}>
          加载更多
        </button>
      )}
    </section>
  );
}

function Board({ dashboard }: { dashboard: ReturnType<typeof useDashboard> }) {
  const { refresh, busy, error, navigate, more } = dashboard;
  const { snapshot: data, list, page, project, session, indexed } = dashboard.data!;
  const index = useIndexStatus(data);
  const [tool, setTool] = useState("");
  const [info, setInfo] = useState(false);
  const [inspected, setInspected] = useState<{ call: Call; snapshot: Snapshot }>();
  const inspect = (call?: Call) => setInspected(call && { call, snapshot: data });
  const [keyword, setKeyword] = useState("");
  const local = data.source === "codex";
  const all = data.calls;
  const observations = data.context ?? [];
  const projects = list
    ? new Map(Object.entries(list.projects))
    : new Map([...all, ...observations].map((c) => [projectKey(c), c.project]));
  const names = new Set<string>();
  const duplicates = new Set<string>();
  for (const name of projects.values()) {
    if (names.has(name)) duplicates.add(name);
    names.add(name);
  }
  const label = (key: string) => {
    const name = projects.get(key);
    return name && duplicates.has(name) ? name + " · " + key.slice(0, 6) : name;
  };
  // Keep the scope explicit if its last session disappears during refresh.
  const missingProject = project && !projects.has(project);
  const calls = all.filter((c) => !project || projectKey(c) === project);
  const groups = sessionGroups(
    calls,
    observations.filter((p) => !project || projectKey(p) === project),
  );
  const sessions = list
    ? list.items.map((row) => ({ head: { ...row, agent: "codex" }, count: row.calls, failed: row.failures }))
    : groups.map(({ head, calls }) => ({ head, count: calls.length, failed: failures(calls) }));
  const selected = groups.find(({ head }) => sessionKey(head) === session);
  const active = selected?.calls || (tool ? calls.filter((c) => c.tool === tool) : calls);
  const current = inspected?.snapshot === data
    ? inspected.call
    : inspected && all.find((c) => callKey(c) === callKey(inspected.call));
  const go = (p: number, s = "", t = "", scope = project) => {
    const head = s && (sessions.find(({ head }) => sessionKey(head) === s)?.head ?? selected?.head);
    navigate(p, scope, s, head ? projectKey(head) : "");
    setTool(t);
    setKeyword("");
    inspect(undefined);
    window.scrollTo(0, 0);
  };
  const openSession = (key: string) => go(1, key);
  const opening = selected?.points[0];
  const oldest = data.startedAt == null ? active.at(-1) : { at: data.startedAt };
  const first = opening && opening.at < (oldest?.at ?? Infinity) ? opening : oldest;
  const last = selected?.head ?? active[0];
  const viewTitle = selected ? title(selected.head) : tool || pages[page];
  return (
    <>
      <aside>
        <div className="brand flex">
          <span>
            <Activity size={23} strokeWidth={2.6} />
          </span>
          Agent Trace
        </div>
        <nav>
          {pages.map((label, i) => {
            if (i === 3 && !indexed) return null;
            const Icon = icons[i];
            return (
              <button key={label} className={page === i ? "active" : ""} onClick={() => go(i)}>
                <Icon size={18} />
                {label}
              </button>
            );
          })}
        </nav>
        <div className="recent">
          <div className="between">
            最近会话
            <button aria-label="全部会话" onClick={() => go(1)}>
              <ChevronRight size={15} />
            </button>
          </div>
          {sessions.slice(0, 5).map(({ head: c }) => (
            <button
              className={session === sessionKey(c) ? "selected" : ""}
              key={sessionKey(c)}
              onClick={() => openSession(sessionKey(c))}
            >
              <MessageSquare size={15} />
              <span>{title(c)}</span>
            </button>
          ))}
        </div>
        <button className="source" onClick={() => setInfo(true)}>
          <Database size={18} />
          <span>
            {local ? "本地会话" : data.demo ? "演示数据" : "本地数据库"}
            <small>{local ? "Codex JSONL" : "Context Mode"}</small>
          </span>
          <CircleHelp size={15} />
        </button>
      </aside>
      {page === 3 ? <Live /> : <main>
        <header className="between">
          <div className="flex">
            <label className="picker flex">
              <FolderGit2 size={17} />
              {missingProject ? "所选项目暂无会话" : label(project) || "全部项目"}
              <ChevronDown size={14} />
              <select
                aria-label="选择项目"
                value={project}
                onChange={(e) => {
                  go(page, "", "", e.target.value);
                }}
              >
                <option value="">全部项目</option>
                {missingProject && <option value={project}>所选项目暂无会话</option>}
                {[...projects.keys()].map((p) => (
                  <option key={p} value={p}>{label(p)}</option>
                ))}
              </select>
            </label>
            <span className="crumb">/</span>
            {pages[page]}
          </div>
          <div className="flex">
            <button className="mode flex" onClick={() => setInfo(true)}>
              <i />
              {local ? "Codex 只读" : data.demo ? "演示模式" : "只读模式"}
            </button>
            <button className="refresh flex" onClick={refresh} disabled={busy}>
              <RefreshCw className={busy ? "spin" : ""} size={14} />
              刷新
            </button>
          </div>
        </header>
        <div className="content">
          <IndexStatus state={index} />
          {error && (
            <div role="alert" className="index-status retry">
              {error}
              <button disabled={busy} onClick={refresh}>重试</button>
            </div>
          )}
          <div className="between heading">
            <h1>
              {(selected || tool) && (
                <button aria-label="返回列表" onClick={() => go(page)}>
                  <ArrowLeft size={21} />
                </button>
              )}
              {viewTitle}
            </h1>
            {first && last && (
              <span className="range flex">
                <CalendarDays size={15} />
                {date(first.at)} {time(first.at).slice(0, 5)} –{" "}
                {date(last.at) !== date(first.at) ? date(last.at) : ""} {time(last.at).slice(0, 5)}
              </span>
            )}
          </div>
          {!!data.skipped && <p>有 {data.skipped} 个文件或记录未能读取，统计可能不完整。</p>}
          {data.truncated && (
            <p>本次仅加载数据库最近写入的 5,000 条调用。统计范围限于已加载记录。</p>
          )}
          {indexed && busy && !calls.length && (!sessions.length || session) ? (
            <section className="empty">正在加载…</section>
          ) : !calls.length && (page !== 1 || !sessions.length) ? (
            <section className="empty">
              当前项目没有工具调用。
              {sessions.length ? "请前往会话记录查看上下文变化。" : "请检查数据源或选择其他项目。"}
            </section>
          ) : page === 0 ? (
            <>
              <Metrics sessionCount={sessions.length} local={local} calls={calls} />
              <Charts local={local} calls={calls} open={(t) => go(2, "", t)} />
              <Timeline
                local={local}
                key={project}
                calls={calls}
                heading="调用记录"
                inspect={inspect}
              />
            </>
          ) : page === 1 && !selected ? (
            <section className="table">
              <div className="between filters">
                <h2>
                  全部会话 <small>{sessions.length}</small>
                </h2>
                <label className="search flex">
                  <Search size={15} />
                  <input
                    placeholder={list ? "搜索已加载的会话或项目" : "搜索会话或项目"}
                    value={keyword}
                    onChange={(e) => setKeyword(e.target.value)}
                  />
                </label>
              </div>
              <div className="scroll">
                <table>
                  <thead>
                    <tr>
                      <th>会话</th>
                      <th>项目</th>
                      <th>助手</th>
                      <th>最近活动</th>
                      <th>调用</th>
                      <th>失败</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {sessions
                      .filter(({ head: c }) =>
                        [title(c), c.project, c.session, agent(c)]
                          .join(" ")
                          .toLowerCase()
                          .includes(keyword.toLowerCase()),
                      )
                      .map(({ head: c, count, failed }) => {
                        return (
                          <tr key={sessionKey(c)} onClick={() => openSession(sessionKey(c))}>
                            <td>
                              <button>{title(c)}</button>
                            </td>
                            <td>{label(projectKey(c))}</td>
                            <td>{agent(c)}</td>
                            <td>
                              {date(c.at)} {time(c.at)}
                            </td>
                            <td>{count}</td>
                            <td>{failed}</td>
                            <td>
                              <ChevronRight size={15} />
                            </td>
                          </tr>
                        );
                      })}
                  </tbody>
                </table>
              </div>
              {list?.nextCursor && (
                <button className="more" disabled={busy} onClick={more}>加载更多</button>
              )}
            </section>
          ) : page === 2 && !tool ? (
            <section className="table">
              <div className="scroll">
                <table>
                  <thead>
                    <tr>
                      <th>工具</th>
                      <th>调用</th>
                      <th>失败</th>
                      <th>{local ? "日志输出" : "原始输出"}</th>
                      <th>{local ? "未完成" : "返回大小"}</th>
                      <th>最大输出</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {tools(calls).map((g) => (
                      <tr key={g[0].tool} onClick={() => go(2, "", g[0].tool)}>
                        <td>
                          <button>
                            <Tool name={g[0].tool} />
                          </button>
                        </td>
                        <td>{g.length}</td>
                        <td>{failures(g)}</td>
                        <td>
                          {local && g.every((c) => c.outputBytes == null)
                            ? "—"
                            : size(sum(g, "raw"))}
                        </td>
                        <td>
                          {local ? g.filter((c) => c.pending).length : size(sum(g, "returned"))}
                        </td>
                        <td>
                          {local && g.every((c) => c.outputBytes == null)
                            ? "—"
                            : size(g.reduce((n, c) => Math.max(n, bytes(c)), 0))}
                        </td>
                        <td>
                          <ChevronRight size={15} />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </section>
          ) : (
            <>
              {selected && (
                <div className="meta">
                  {label(projectKey(selected.head))}　/　{agent(selected.head)}　/　{selected.head.session}
                </div>
              )}
              {local && selected && (
                <div className="review" key={session}>
                  <TraceContext.Provider
                    value={{ indexReady: indexed, sessionKey: session, projectId: projectKey(selected.head) }}
                  >
                    <UsageReview points={selected.points} snapshot={data} />
                  </TraceContext.Provider>
                  <FileReview calls={data.edits ?? selected.calls} />
                </div>
              )}
              <Timeline
                local={local}
                key={session + tool}
                calls={active}
                heading={selected ? "会话时间线" : "工具调用"}
                snapshot={indexed && selected ? data : undefined}
                ascending={!!selected && !indexed}
                inspect={inspect}
              />
            </>
          )}
        </div>
      </main>}
      {info && (
        <Dialog heading="数据来源" close={() => setInfo(false)}>
          <p>
            {local
              ? "只读解析 Codex 的会话 JSONL，按调用 ID 关联工具与结果。点击刷新可加载新增记录。会话详情提供补丁摘要和输入 Token 变化。"
              : data.demo
                ? "当前展示由 Context Mode 处理的合成会话。示例命令没有实际执行，也没有扫描你的本地会话。"
                : "当前只读查询 Context Mode 的 events 表。操作摘要仅显示事件类型。点击刷新可以重新查询。"}
          </p>
          {local ? (
            <p>
              日志输出只统计已记录的文本字节。耗时优先使用宿主记录，否则取调用与结果的时间差。未完成表示没有匹配的结束记录，未知表示无法确认成功或失败。
            </p>
          ) : (
            <p>
              输出节省率按会话、助手及子助手分别统计。原始输出减去返回字节后，负值记为零，再汇总除以总原始输出。该比例不代表
              Token 或费用节省。
            </p>
          )}
          {data.demo && (
            <>
              <p>接入已有数据库时，可在项目根目录另开端口运行</p>
              <code>./bin/agent-trace -db /path/to/context.db -port 9528</code>
            </>
          )}
        </Dialog>
      )}
      {current && (
        <Dialog heading="调用详情" close={() => inspect(undefined)}>
          <h3>{summary(current)}</h3>
          <dl>
            {Object.entries({
              工具: current.tool,
              会话: title(current),
              项目: label(projectKey(current)),
              助手: [agent(current), current.subagent].filter(Boolean).join(" / "),
              时间: date(current.at) + " " + time(current.at),
              轮次: current.turn || "未记录",
              状态: status(current),
              退出码: current.exit ?? "未记录",
              ...(local
                ? {
                    日志输出: current.outputBytes == null ? "—" : size(current.outputBytes),
                    耗时: duration(current.durationMs),
                  }
                : { 原始输出: size(current.raw), 返回内容: size(current.returned) }),
              事件序号: current.id,
            }).map(([k, v]) => (
              <div className="between" key={k}>
                <dt>{k}</dt>
                <dd>{v}</dd>
              </div>
            ))}
          </dl>
          {local && current.kind === "edit" ? (
            <Files calls={[current]} />
          ) : (
            !data.demo && <p>已隐藏原始命令及输出内容。</p>
          )}
          <button className="primary" onClick={() => openSession(sessionKey(current))}>
            查看会话时间线 <ChevronRight size={15} />
          </button>
        </Dialog>
      )}
    </>
  );
}

function App() {
  const dashboard = useDashboard();
  if (dashboard.data) return <Board dashboard={dashboard} />;
  return dashboard.error ? (
    <div className="empty" role="alert">
      {dashboard.error}
      <button className="more" onClick={dashboard.refresh}>重试</button>
    </div>
  ) : (
    <div className="empty">正在读取会话，首次扫描可能需要一些时间…</div>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
