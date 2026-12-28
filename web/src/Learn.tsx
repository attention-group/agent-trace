import { useMemo, useState } from "react";
import { CalendarDays, CheckCircle2, Clock3, Globe2, Search } from "lucide-react";
import {
  formatLocalDateTime,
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

export function Learn() {
  const [now] = useState(() => new Date());
  const [state, setState] = useState<LearnState>({ choice: { mode: "today" }, picked: [] });
  const [confirmed, setConfirmed] = useState<{ range: LearnRange; spanMs: number } | null>(null);
  const result = useMemo(() => resolveRange(state.choice, now), [state.choice, now]);
  const zone = useMemo(() => timezoneLabel(now), [now]);

  // Any range change starts a new query context: the previous confirmation and
  // any future picked items belong to the old window and are cleared together.
  function change(choice: RangeChoice) {
    setState((current) => withRange(current, choice));
    setConfirmed(null);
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
              onClick={() => result.ok && setConfirmed({ range: result.range, spanMs: result.spanMs })}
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
                候选查询接口接入后使用此窗口。
              </span>
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
