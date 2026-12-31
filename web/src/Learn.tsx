import { useMemo, useRef, useState } from "react";
import { CalendarDays, CheckCircle2, Clock3, Globe2, Search } from "lucide-react";
import {
  formatLocalDateTime,
  localDateString,
  resolveRange,
  spanLabel,
  timezoneLabel,
  withRange,
  type LearnRange,
  type LearnState,
  type RangeChoice,
} from "./learnRange";
import "./learn.css";

const presets: { label: string; choice: RangeChoice }[] = [
  { label: "今天", choice: { mode: "today" } },
  { label: "最近 7 天", choice: { mode: "recent", days: 7 } },
  { label: "最近 30 天", choice: { mode: "recent", days: 30 } },
  { label: "自定义", choice: { mode: "custom", start: "", end: "" } },
];

function isActive(current: RangeChoice, option: RangeChoice): boolean {
  if (option.mode !== current.mode) return false;
  if (option.mode === "recent" && current.mode === "recent") return option.days === current.days;
  return true;
}

type CandidateSnippet = { id: string; at: number; turn: number; role: string };

type CandidateItem = {
  projectId: string;
  projectName: string;
  sessionKey: string;
  firstAt: number;
  lastAt: number;
  snippetCount: number;
  snippets: CandidateSnippet[];
};

type ProjectOption = { projectId: string; name: string };

type CandidatesPayload = {
  projects: ProjectOption[];
  items: CandidateItem[];
  snippets: number;
};

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

// A truncated or otherwise malformed body must surface as a load error, never
// as an empty result: validate the arrays and counters the view relies on.
function parseCandidatesPayload(value: unknown): CandidatesPayload | null {
  if (!isRecord(value)) return null;
  const { projects, items, snippets } = value;
  if (!Array.isArray(projects) || !Array.isArray(items)) return null;
  if (typeof snippets !== "number" || !Number.isFinite(snippets) || snippets < 0) return null;
  for (const project of projects) {
    if (!isRecord(project) || typeof project.projectId !== "string" || typeof project.name !== "string") return null;
  }
  for (const item of items) {
    if (
      !isRecord(item) ||
      typeof item.projectId !== "string" ||
      typeof item.projectName !== "string" ||
      typeof item.sessionKey !== "string" ||
      typeof item.firstAt !== "number" ||
      typeof item.lastAt !== "number" ||
      typeof item.snippetCount !== "number" ||
      !Array.isArray(item.snippets)
    ) {
      return null;
    }
    for (const snippet of item.snippets) {
      if (
        !isRecord(snippet) ||
        typeof snippet.id !== "string" ||
        typeof snippet.at !== "number" ||
        typeof snippet.turn !== "number" ||
        typeof snippet.role !== "string"
      ) {
        return null;
      }
    }
  }
  return { projects, items, snippets };
}

export function Learn() {
  const [now, setNow] = useState(() => new Date());
  const [state, setState] = useState<LearnState>({ choice: { mode: "today" }, picked: [] });
  const [confirmed, setConfirmed] = useState<{ range: LearnRange; spanMs: number } | null>(null);
  const [projects, setProjects] = useState<ProjectOption[]>([]);
  const [items, setItems] = useState<CandidateItem[]>([]);
  const [totalSnippets, setTotalSnippets] = useState(0);
  const [selectedProject, setSelectedProject] = useState("");
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const requestSeq = useRef(0);
  const inFlight = useRef<AbortController | null>(null);
  const result = useMemo(() => resolveRange(state.choice, now), [state.choice, now]);
  const zone = useMemo(() => timezoneLabel(now), [now]);

  function clearCandidates() {
    requestSeq.current += 1;
    inFlight.current?.abort();
    inFlight.current = null;
    setItems([]);
    setTotalSnippets(0);
    setLoadError(null);
    setLoading(false);
  }

  // Only a confirmed range asks the server for candidates. Each request owns
  // an AbortController and a sequence number: a slower response from a
  // previous range or project is discarded and can never repaint the list.
  async function loadCandidates(range: LearnRange, projectId: string) {
    inFlight.current?.abort();
    const controller = new AbortController();
    inFlight.current = controller;
    const seq = ++requestSeq.current;
    setItems([]);
    setTotalSnippets(0);
    setLoadError(null);
    setLoading(true);
    const query = new URLSearchParams({ from: String(range.from), to: String(range.to) });
    if (projectId) query.set("projectId", projectId);
    try {
      const response = await fetch(`/api/learning/candidates?${query.toString()}`, {
        signal: controller.signal,
        cache: "no-store",
      });
      let body: unknown = null;
      try {
        body = await response.json();
      } catch {
        body = null;
      }
      if (seq !== requestSeq.current) return;
      if (!response.ok) {
        const message = isRecord(body) && typeof body.error === "string" ? body.error : `HTTP ${response.status}`;
        throw new Error(message);
      }
      const payload = parseCandidatesPayload(body);
      if (!payload) throw new Error("invalid candidates payload");
      setProjects(payload.projects);
      setItems(payload.items);
      setTotalSnippets(payload.snippets);
      setLoading(false);
    } catch (error) {
      if (seq !== requestSeq.current) return;
      if (error instanceof DOMException && error.name === "AbortError") return;
      setItems([]);
      setTotalSnippets(0);
      setLoading(false);
      setLoadError("无法读取学习候选，请稍后重试。");
    }
  }

  // Re-read the local clock instead of trusting the value captured at mount.
  // When the local calendar day has moved on, relative ranges must resolve
  // against the new day, and anything confirmed or picked under the old day
  // becomes stale; custom dates are kept as typed.
  function refreshNow(): { at: Date; dayChanged: boolean } {
    const current = new Date();
    if (localDateString(current) === localDateString(now)) return { at: current, dayChanged: false };
    setNow(current);
    setConfirmed(null);
    setSelectedProject("");
    clearCandidates();
    setState((previous) =>
      previous.choice.mode === "custom"
        ? { choice: previous.choice, picked: [] }
        : withRange(previous, previous.choice),
    );
    return { at: current, dayChanged: true };
  }

  // Any range change starts a new query context: the previous confirmation and
  // any future picked items belong to the old window and are cleared together.
  function change(choice: RangeChoice) {
    refreshNow();
    setState((current) => withRange(current, choice));
    setConfirmed(null);
    setSelectedProject("");
    clearCandidates();
  }

  function pick(option: RangeChoice) {
    if (option.mode === "custom" && state.choice.mode === "custom") return;
    change(option);
  }

  function editCustom(patch: Partial<{ start: string; end: string }>) {
    const base: RangeChoice =
      state.choice.mode === "custom" ? state.choice : { mode: "custom", start: "", end: "" };
    change({ ...base, ...patch });
  }

  // Confirming reads the clock again: the window may have crossed midnight
  // while the page stayed open, so the confirmed range is resolved from the
  // current local date rather than from the last rendered summary.
  function confirm() {
    const at = refreshNow().at;
    const fresh = resolveRange(state.choice, at);
    if (!fresh.ok) return;
    setConfirmed({ range: fresh.range, spanMs: fresh.spanMs });
    setSelectedProject("");
    loadCandidates(fresh.range, "");
  }

  // Switching projects and retrying both reuse the confirmed window, so both
  // re-read the clock first. Once the local day has moved on a relative range
  // resolves to a new window (or to nothing, on an invalid custom pair): the
  // old confirmation and any in-flight response are dropped and the range has
  // to be confirmed again. Custom dates resolve identically across days and
  // stay queryable without re-confirming.
  function reusableRange(): LearnRange | null {
    if (!confirmed) return null;
    const { at, dayChanged } = refreshNow();
    const fresh = resolveRange(state.choice, at);
    if (!fresh.ok) return null;
    if (fresh.range.from !== confirmed.range.from || fresh.range.to !== confirmed.range.to) return null;
    if (dayChanged) {
      // Custom dates resolve identically across days; keep the selected project
      // too so the dropdown matches the rows that are still on screen.
      setConfirmed({ range: fresh.range, spanMs: fresh.spanMs });
      setSelectedProject(selectedProject);
    }
    return fresh.range;
  }

  function switchProject(projectId: string) {
    if (projectId === selectedProject) return;
    const range = reusableRange();
    if (!range) return;
    setSelectedProject(projectId);
    // Drop the visible rows before the new request starts so the previous
    // project's candidates never stay on screen while the filter changes.
    loadCandidates(range, projectId);
  }

  return (
    <div className="learn-page">
      <header className="between learn-header">
        <div className="flex">
          <span className="learn-mark">
            <CalendarDays size={20} />
          </span>
          <div>
            <h1>个人学习</h1>
            <p>按本地日历选择学习范围，时间统一为 Unix 毫秒，区间左闭右开。</p>
          </div>
        </div>
        <span className="learn-zone flex">
          <Globe2 size={15} />
          时区：{zone}
        </span>
      </header>
      <div className="learn-content">
        <section className="learn-panel">
          <div className="between">
            <h2>学习范围</h2>
            <span className="learn-rule flex">
              <Clock3 size={14} />
              开始时刻计入，结束时刻排除
            </span>
          </div>
          <div className="learn-presets" role="group" aria-label="选择学习范围">
            {presets.map((option) => (
              <button
                key={option.label}
                type="button"
                aria-pressed={isActive(state.choice, option.choice)}
                className={isActive(state.choice, option.choice) ? "active" : ""}
                onClick={() => pick(option.choice)}
              >
                {option.label}
              </button>
            ))}
          </div>
          {state.choice.mode === "custom" && (
            <div className="learn-custom">
              <label>
                <span>开始日期</span>
                <input
                  type="date"
                  aria-label="开始日期"
                  value={state.choice.start}
                  onChange={(e) => editCustom({ start: e.target.value })}
                />
              </label>
              <label>
                <span>结束日期</span>
                <input
                  type="date"
                  aria-label="结束日期"
                  value={state.choice.end}
                  onChange={(e) => editCustom({ end: e.target.value })}
                />
              </label>
            </div>
          )}
          {result.ok ? (
            <dl className="learn-summary">
              <div>
                <dt>开始（含）</dt>
                <dd>{formatLocalDateTime(result.range.from)}</dd>
              </div>
              <div>
                <dt>结束（不含）</dt>
                <dd>{formatLocalDateTime(result.range.to)}</dd>
              </div>
              <div>
                <dt>窗口长度</dt>
                <dd>{spanLabel(result.spanMs)}</dd>
              </div>
            </dl>
          ) : (
            <p role="alert" className="learn-error">
              {result.error}
            </p>
          )}
          <div className="between learn-actions">
            <small>
              按本地日历推算下一日零时；跨夏令时切换的本地日长度由日历决定。
            </small>
            <button
              type="button"
              className="primary learn-query"
              disabled={!result.ok}
              onClick={confirm}
            >
              <Search size={15} />
              查询学习候选
            </button>
          </div>
          {confirmed && (
            <div role="status" className="learn-confirmed">
              <CheckCircle2 size={15} />
              <span>
                已确认查询范围：{formatLocalDateTime(confirmed.range.from)} →{" "}
                {formatLocalDateTime(confirmed.range.to)}（{spanLabel(confirmed.spanMs)}）。
                已按此窗口按需建立临时问答索引。
              </span>
            </div>
          )}
          {confirmed && (
            <section className="learn-candidates" aria-label="学习候选">
              <div className="between learn-candidates-head">
                <h2>候选会话</h2>
                <label className="learn-project">
                  <span>项目</span>
                  <select
                    aria-label="切换项目"
                    value={selectedProject}
                    onChange={(e) => switchProject(e.target.value)}
                  >
                    <option value="">全部项目</option>
                    {projects.map((project) => (
                      <option key={project.projectId} value={project.projectId}>
                        {project.name}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
              {loading && (
                <p role="status" className="learn-hint">
                  正在按需建立临时问答索引…
                </p>
              )}
              {loadError && (
                <p role="alert" className="learn-error learn-candidates-error">
                  {loadError}
                  <button
                    type="button"
                    onClick={() => {
                      const range = reusableRange();
                      if (range) loadCandidates(range, selectedProject);
                    }}
                  >
                    重试
                  </button>
                </p>
              )}
              {!loading && !loadError && items.length === 0 && (
                <p role="status" className="learn-hint">
                  该范围内没有学习候选。
                </p>
              )}
              {!loading && !loadError && items.length > 0 && (
                <>
                  <p className="learn-hint">
                    {items.length} 个会话 · {totalSnippets} 个片段
                  </p>
                  <ul className="learn-candidate-list">
                    {items.map((item) => (
                      <li
                        key={item.sessionKey}
                        className="learn-candidate"
                        data-project-id={item.projectId}
                        data-session-key={item.sessionKey}
                      >
                        <span className="learn-candidate-project">{item.projectName}</span>
                        <span className="learn-candidate-time">
                          {formatLocalDateTime(item.firstAt)} → {formatLocalDateTime(item.lastAt)}
                        </span>
                        <span className="learn-candidate-count">{item.snippetCount} 个片段</span>
                      </li>
                    ))}
                  </ul>
                </>
              )}
            </section>
          )}
        </section>
      </div>
    </div>
  );
}
