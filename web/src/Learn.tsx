import { useMemo, useRef, useState } from "react";
import {
  CalendarDays,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock3,
  Globe2,
  ListChecks,
  Search,
  ShieldCheck,
  XCircle,
} from "lucide-react";
import {
  buildLearningSelection,
  emptySelection,
  sessionPickState,
  summarizeSelection,
  toggleSession,
  toggleSnippet,
} from "./learnSelection";
import { parsePreviewPayload, previewMatchesRequest, type PreviewPayload } from "./learnPreview";
import { credentialFromPreview, credentialState, PREVIEW_TARGET } from "./learnConsent";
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

const roleLabels: Record<string, string> = { user: "用户", assistant: "助手" };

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
  const [selected, setSelected] = useState<string[]>(emptySelection);
  const [expanded, setExpanded] = useState<string[]>([]);
  const [ready, setReady] = useState<{ sessions: number; snippets: number } | null>(null);
  const [preview, setPreview] = useState<PreviewPayload | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewError, setPreviewError] = useState<{ kind: "stale" | "error"; message: string } | null>(null);
  const [consent, setConsent] = useState<"pending" | "confirmed">("pending");
  const [withdrawFailed, setWithdrawFailed] = useState<string[]>([]);
  const [withdrawRetrying, setWithdrawRetrying] = useState(false);
  const requestSeq = useRef(0);
  const inFlight = useRef<AbortController | null>(null);
  const previewSeq = useRef(0);
  const previewInFlight = useRef<AbortController | null>(null);
  const previewRef = useRef<PreviewPayload | null>(null);
  const previewScope = useRef<{ selectionDigest: string; target: string } | null>(null);
  const result = useMemo(() => resolveRange(state.choice, now), [state.choice, now]);
  const zone = useMemo(() => timezoneLabel(now), [now]);
  const summary = useMemo(() => summarizeSelection(selected, items), [selected, items]);

  // Any change of the material on screen (new range, other project, refresh or
  // error) starts from an empty selection: old picks and expanded rows belong
  // to the previous list and must never carry over.
  // A preview belongs to one exact selection: any change to the material or
  // picks withdraws it and stops a pending preview request. A cancelled or
  // superseded response must never repaint the panel.
  function applyPreview(next: PreviewPayload | null) {
    previewRef.current = next;
    previewScope.current = next ? { selectionDigest: next.selectionDigest, target: PREVIEW_TARGET } : null;
    setPreview(next);
  }

  // The previewId is dropped on the server too, so a cancelled or superseded
  // credential cannot be confirmed later. It lives in memory only: nothing is
  // written to browser storage and no report request is sent from here.
  async function revokePreview(previewId: string): Promise<boolean> {
    try {
      const response = await fetch(`/api/learning/preview/${encodeURIComponent(previewId)}`, {
        method: "DELETE",
        cache: "no-store",
        keepalive: true,
      });
      return response.ok;
    } catch {
      return false;
    }
  }

  // The panel closes immediately, but a failed withdrawal keeps the id so the
  // user can retry: the old credential may still be accepted by the server.
  function withdrawPreview(previewId: string) {
    void revokePreview(previewId).then((ok) => {
      setWithdrawFailed((list) =>
        ok ? list.filter((id) => id !== previewId) : list.includes(previewId) ? list : [...list, previewId],
      );
    });
  }

  async function retryWithdraw() {
    if (withdrawRetrying || withdrawFailed.length === 0) return;
    const pending = [...withdrawFailed];
    setWithdrawRetrying(true);
    const results = await Promise.all(pending.map((id) => revokePreview(id)));
    setWithdrawFailed((list) => {
      const remaining = list.filter((id) => !pending.includes(id));
      for (let i = 0; i < pending.length; i++) {
        if (!results[i] && !remaining.includes(pending[i])) remaining.push(pending[i]);
      }
      return remaining;
    });
    setWithdrawRetrying(false);
  }

  function resetPreview() {
    previewSeq.current += 1;
    previewInFlight.current?.abort();
    previewInFlight.current = null;
    const current = previewRef.current;
    if (current) withdrawPreview(current.previewId);
    applyPreview(null);
    setPreviewLoading(false);
    setPreviewError(null);
    setConsent("pending");
  }

  function resetSelection() {
    resetPreview();
    setSelected(emptySelection());
    setExpanded([]);
    setReady(null);
  }

  function clearCandidates() {
    requestSeq.current += 1;
    inFlight.current?.abort();
    inFlight.current = null;
    setItems([]);
    setTotalSnippets(0);
    setLoadError(null);
    setLoading(false);
    resetSelection();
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
    resetSelection();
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

  function pickSession(sessionKey: string, select: boolean) {
    const item = items.find((candidate) => candidate.sessionKey === sessionKey);
    if (!item) return;
    resetPreview();
    setSelected((current) => toggleSession(current, item, select));
    setReady(null);
  }

  function pickSnippet(snippetId: string, select: boolean) {
    resetPreview();
    setSelected((current) => toggleSnippet(current, snippetId, select));
    setReady(null);
  }

  function toggleExpanded(sessionKey: string) {
    setExpanded((current) =>
      current.includes(sessionKey) ? current.filter((key) => key !== sessionKey) : [...current, sessionKey],
    );
  }

  function clearSelection() {
    resetPreview();
    setSelected(emptySelection());
    setExpanded([]);
    setReady(null);
  }

  function cancelPreview() {
    resetPreview();
    setReady(null);
  }

  // The next step asks the server to re-read only the picked snippets and
  // return redacted text for a short-lived preview. The selection is narrowed
  // to the rows still listed for the confirmed window and project first.
  async function proceed() {
    if (!confirmed) return;
    const payload = buildLearningSelection(selected, items, {
      from: confirmed.range.from,
      to: confirmed.range.to,
    });
    if (payload.items.length === 0) return;
    // A new preview supersedes the previous credential: withdraw it first so
    // an older previewId can never be confirmed afterwards.
    resetPreview();
    const controller = new AbortController();
    previewInFlight.current = controller;
    const seq = ++previewSeq.current;
    const request = { from: payload.from, to: payload.to, target: PREVIEW_TARGET, items: payload.items };
    setReady(null);
    setPreviewLoading(true);
    try {
      const response = await fetch("/api/learning/preview", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ...payload, target: PREVIEW_TARGET }),
        signal: controller.signal,
        cache: "no-store",
      });
      let body: unknown = null;
      try {
        body = await response.json();
      } catch {
        body = null;
      }
      if (seq !== previewSeq.current) {
        // A late success still created a server-side previewId: withdraw it.
        const late = response.ok ? parsePreviewPayload(body) : null;
        if (late) withdrawPreview(late.previewId);
        return;
      }
      if (response.status === 409) {
        // The sources moved on since the list was built: drop the stale picks
        // so the next attempt starts from a fresh selection.
        setSelected(emptySelection());
        setExpanded([]);
        setReady(null);
        applyPreview(null);
        setPreviewLoading(false);
        setPreviewError({ kind: "stale", message: "来源已变化，请重新选择片段。" });
        return;
      }
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const parsed = parsePreviewPayload(body);
      if (!parsed) throw new Error("invalid preview payload");
      if (!previewMatchesRequest(request, parsed)) {
        withdrawPreview(parsed.previewId);
        applyPreview(null);
        setConsent("pending");
        setPreviewLoading(false);
        setPreviewError({ kind: "stale", message: "预览响应与当前选择不一致，请重新预览。" });
        return;
      }
      applyPreview(parsed);
      setReady({ sessions: parsed.sessions.length, snippets: parsed.snippets.length });
      setPreviewLoading(false);
    } catch (error) {
      if (seq !== previewSeq.current) return;
      if (error instanceof DOMException && error.name === "AbortError") return;
      applyPreview(null);
      setPreviewLoading(false);
      setPreviewError({ kind: "error", message: "无法生成预览，请稍后重试。" });
    }
  }

  // Confirming checks the credential against the selection, the offline-mock
  // target and the clock before accepting it. An expired or foreign-target
  // credential is withdrawn and the page asks for a fresh preview instead.
  function confirmPreview() {
    const current = previewRef.current;
    const scope = previewScope.current;
    if (!current || !scope) return;
    const state = credentialState(credentialFromPreview(current), {
      selectionDigest: scope.selectionDigest,
      target: scope.target,
      now: Date.now(),
    });
    if (state === "ok") {
      setConsent("confirmed");
      return;
    }
    resetPreview();
    setPreviewError({
      kind: "stale",
      message: state === "expired" ? "预览已过期，请重新预览。" : "预览凭证已失效，请重新预览。",
    });
  }

  // Removing one snippet narrows the selection: the shown credential is
  // withdrawn and the panel closes so the next preview only carries the
  // remaining picks.
  function removePreviewSnippet(snippetId: string) {
    resetPreview();
    setSelected((current) => toggleSnippet(current, snippetId, false));
    setReady(null);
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
          {withdrawFailed.length > 0 && (
            <p role="alert" className="learn-preview-error learn-withdraw-error">
              <XCircle size={15} />
              预览已关闭，但旧凭证撤销失败，服务端仍可能接受它。
              <button
                type="button"
                className="learn-withdraw-retry"
                disabled={withdrawRetrying}
                onClick={retryWithdraw}
              >
                {withdrawRetrying ? "正在重试撤销" : "重试撤销"}
              </button>
            </p>
          )}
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
                  <div className="learn-selection-bar">
                    <p role="status" className="learn-hint learn-selection-summary">
                      <ListChecks size={14} />
                      已选 {summary.sessions} 个会话 · {summary.snippets} 个片段
                    </p>
                    <div className="learn-selection-actions">
                      <button
                        type="button"
                        className="learn-clear"
                        disabled={summary.snippets === 0}
                        onClick={clearSelection}
                      >
                        清空选择
                      </button>
                      <button
                        type="button"
                        className="primary learn-continue"
                        disabled={summary.snippets === 0}
                        onClick={proceed}
                      >
                        下一步：预览所选片段
                      </button>
                    </div>
                  </div>
                  {summary.snippets === 0 && (
                    <p className="learn-hint learn-selection-empty">至少勾选一个片段后才能继续到预览。</p>
                  )}
                  {previewLoading && (
                    <div role="status" className="learn-preview-loading">
                      <span>正在回读所选片段并移除敏感内容…</span>
                      <button type="button" className="learn-preview-cancel" onClick={cancelPreview}>
                        取消加载
                      </button>
                    </div>
                  )}
                  {previewError && (
                    <p
                      role="alert"
                      className={`learn-preview-error ${previewError.kind === "stale" ? "learn-preview-stale" : ""}`.trim()}
                    >
                      <XCircle size={15} />
                      {previewError.message}
                    </p>
                  )}
                  {ready && (
                    <p role="status" className="learn-selection-ready">
                      <CheckCircle2 size={15} />
                      选区已就绪：{ready.sessions} 个会话 · {ready.snippets} 个片段。
                    </p>
                  )}
                  {preview && (
                    <section className="learn-preview" aria-label="脱敏预览">
                      <div className="between learn-preview-head">
                        <div>
                          <h3>脱敏预览</h3>
                          <p className="learn-preview-target">
                            <ShieldCheck size={14} />
                            目标：离线模拟器（offline-mock） · 模型调用 {preview.modelCalls} 次
                          </p>
                        </div>
                        <div className="learn-preview-actions">
                          <button type="button" className="learn-preview-repreview" onClick={proceed}>
                            重新预览
                          </button>
                          <button
                            type="button"
                            className="primary learn-preview-confirm"
                            disabled={consent === "confirmed"}
                            onClick={confirmPreview}
                          >
                            {consent === "confirmed" ? "已确认" : "确认预览"}
                          </button>
                          <button type="button" className="learn-preview-cancel" onClick={cancelPreview}>
                            取消预览
                          </button>
                        </div>
                      </div>
                      {consent === "confirmed" && (
                        <p role="status" className="learn-preview-confirmed">
                          <CheckCircle2 size={15} />
                          已确认预览：将按离线模拟器（offline-mock）处理这 {preview.snippets.length} 个片段。
                        </p>
                      )}
                      <p className="learn-hint">
                        所选时间：{formatLocalDateTime(preview.from)} → {formatLocalDateTime(preview.to)} ·{" "}
                        {preview.sessions.length} 个会话 · {preview.snippets.length} 个片段
                      </p>
                      <ol className="learn-preview-list">
                        {preview.snippets.map((snippet) => (
                          <li
                            key={snippet.snippetId}
                            className="learn-preview-snippet"
                            data-snippet-id={snippet.snippetId}
                          >
                            <div className="between learn-preview-snippet-head">
                              <div className="learn-preview-meta">
                                <span className="learn-preview-time">{formatLocalDateTime(snippet.at)}</span>
                                <span>
                                  {snippet.projectName} · 第 {snippet.turn} 轮 ·{" "}
                                  {roleLabels[snippet.role] ?? snippet.role}
                                </span>
                                {snippet.redacted && <span className="learn-preview-badge">已脱敏</span>}
                                {snippet.truncated && <span className="learn-preview-badge">已截断</span>}
                              </div>
                              <button
                                type="button"
                                className="learn-preview-remove"
                                onClick={() => removePreviewSnippet(snippet.snippetId)}
                              >
                                移除片段
                              </button>
                            </div>
                            <p className="learn-preview-text">{snippet.text}</p>
                          </li>
                        ))}
                      </ol>
                    </section>
                  )}
                  <ul className="learn-candidate-list">
                    {items.map((item) => {
                      const picked = sessionPickState(selected, item);
                      const open = expanded.includes(item.sessionKey);
                      const pickedIds = new Set(selected);
                      return (
                        <li
                          key={item.sessionKey}
                          className="learn-candidate"
                          data-project-id={item.projectId}
                          data-session-key={item.sessionKey}
                        >
                          <div className="learn-candidate-row">
                            <input
                              type="checkbox"
                              className="learn-session-check"
                              aria-label={`选择会话 ${item.projectName}，${formatLocalDateTime(item.firstAt)} 起的 ${item.snippetCount} 个片段`}
                              checked={picked === "all"}
                              ref={(el) => {
                                if (el) el.indeterminate = picked === "some";
                              }}
                              onChange={(e) => pickSession(item.sessionKey, e.target.checked)}
                            />
                            <span className="learn-candidate-project">{item.projectName}</span>
                            <span className="learn-candidate-time">
                              {formatLocalDateTime(item.firstAt)} → {formatLocalDateTime(item.lastAt)}
                            </span>
                            <span className="learn-candidate-count">{item.snippetCount} 个片段</span>
                            <button
                              type="button"
                              className="learn-expand"
                              aria-expanded={open}
                              onClick={() => toggleExpanded(item.sessionKey)}
                            >
                              {open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                              {open ? "收起片段" : "展开片段"}
                            </button>
                          </div>
                          {open && (
                            <ul className="learn-snippet-list" aria-label={`${item.projectName} 的片段`}>
                              {item.snippets.map((snippet) => (
                                <li key={snippet.id} className="learn-snippet" data-snippet-id={snippet.id}>
                                  <input
                                    type="checkbox"
                                    className="learn-snippet-check"
                                    aria-label={`${formatLocalDateTime(snippet.at)} 第 ${snippet.turn} 轮 ${roleLabels[snippet.role] ?? snippet.role}`}
                                    checked={pickedIds.has(snippet.id)}
                                    onChange={(e) => pickSnippet(snippet.id, e.target.checked)}
                                  />
                                  <span className="learn-snippet-time">{formatLocalDateTime(snippet.at)}</span>
                                  <span className="learn-snippet-meta">
                                    第 {snippet.turn} 轮 · {roleLabels[snippet.role] ?? snippet.role}
                                  </span>
                                </li>
                              ))}
                            </ul>
                          )}
                        </li>
                      );
                    })}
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
