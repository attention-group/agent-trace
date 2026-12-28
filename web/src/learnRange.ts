// Local calendar range helpers shared by the Learn view and the comparison
// view. Windows are half-open [from, to) in Unix milliseconds: the start
// instant is included and the end instant is excluded. Every midnight comes
// from local calendar fields (year, month, day + 1), never from adding a fixed
// 24 hours, so DST days keep their real 23 or 25 hour length.

export type LearnRange = { from: number; to: number };

export type RangeChoice =
  | { mode: "today" }
  | { mode: "recent"; days: number }
  | { mode: "custom"; start: string; end: string };

export type LearnState = { choice: RangeChoice; picked: string[] };

export type ResolvedRange =
  | { ok: true; range: LearnRange; startDate: string; endDate: string; spanMs: number }
  | { ok: false; error: string };

const pad = (n: number) => String(n).padStart(2, "0");

/** Local YYYY-MM-DD for a Date's own calendar fields. */
export function localDateString(date: Date): string {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

/** Local 00:00 of the given calendar date. */
export function startOfLocalDay(date: Date): number {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate()).getTime();
}

/** Local 00:00 of the next calendar day; calendar arithmetic, not +86400000. */
export function startOfNextLocalDay(date: Date): number {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate() + 1).getTime();
}

/** Calendar day arithmetic that stays on local midnight across DST and month ends. */
export function addLocalDays(date: Date, days: number): Date {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate() + days);
}

/** Strictly parses YYYY-MM-DD into a local calendar date, or null when impossible. */
export function parseLocalDate(value: string): Date | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const date = new Date(year, month - 1, day);
  if (date.getFullYear() !== year || date.getMonth() !== month - 1 || date.getDate() !== day) {
    return null;
  }
  return date;
}

/** [today 00:00, tomorrow 00:00) in local time. */
export function localDayRange(date: Date): LearnRange {
  return { from: startOfLocalDay(date), to: startOfNextLocalDay(date) };
}

/** The last `days` local calendar days including today, ending at next midnight. */
export function recentLocalRange(days: number, today: Date): LearnRange {
  if (!Number.isInteger(days) || days < 1) throw new RangeError("最近天数必须为正整数");
  return {
    from: startOfLocalDay(addLocalDays(today, -(days - 1))),
    to: startOfNextLocalDay(today),
  };
}

/** Inclusive local dates [start, end] resolved to [start 00:00, day after end 00:00). */
export function customLocalRange(
  start: string,
  end: string,
): { ok: true; range: LearnRange; startDate: string; endDate: string } | { ok: false; error: string } {
  if (!start || !end) return { ok: false, error: "请选择开始日期和结束日期。" };
  const from = parseLocalDate(start);
  const to = parseLocalDate(end);
  if (!from || !to) return { ok: false, error: "日期格式应为 YYYY-MM-DD。" };
  if (to.getTime() < from.getTime()) {
    return { ok: false, error: "结束日期不能早于开始日期，无法查询。" };
  }
  return {
    ok: true,
    range: { from: startOfLocalDay(from), to: startOfNextLocalDay(to) },
    startDate: start,
    endDate: end,
  };
}

/** Resolves a range choice against the current local clock. */
export function resolveRange(choice: RangeChoice, today: Date = new Date()): ResolvedRange {
  if (choice.mode === "today") {
    const range = localDayRange(today);
    const day = localDateString(today);
    return { ok: true, range, startDate: day, endDate: day, spanMs: range.to - range.from };
  }
  if (choice.mode === "recent") {
    if (!Number.isInteger(choice.days) || choice.days < 1) {
      return { ok: false, error: "最近天数必须为正整数。" };
    }
    const range = recentLocalRange(choice.days, today);
    return {
      ok: true,
      range,
      startDate: localDateString(addLocalDays(today, -(choice.days - 1))),
      endDate: localDateString(today),
      spanMs: range.to - range.from,
    };
  }
  const custom = customLocalRange(choice.start, choice.end);
  if (!custom.ok) return custom;
  return { ...custom, spanMs: custom.range.to - custom.range.from };
}

/** Half-open check: at == from counts, at == to does not. */
export function inRange(at: number, range: LearnRange): boolean {
  return at >= range.from && at < range.to;
}

/** Human-readable window length; days shorter than 48 hours stay in hours so 23/25 hour DST days remain visible. */
export function spanLabel(ms: number): string {
  const hours = ms / 3_600_000;
  const fmt = (value: number) => (Number.isInteger(value) ? String(value) : value.toFixed(1));
  if (hours < 48) return `${fmt(hours)} 小时`;
  const days = Math.floor(hours / 24);
  const rest = hours - days * 24;
  if (rest === 0) return `${days} 天`;
  return `${days} 天 ${fmt(rest)} 小时`;
}

/** Local YYYY-MM-DD HH:mm for a Unix millisecond instant. */
export function formatLocalDateTime(at: number): string {
  const d = new Date(at);
  return `${localDateString(d)} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** Browser time zone name plus its current UTC offset. */
export function timezoneLabel(at: number | Date = new Date()): string {
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "未知时区";
  const offset = -new Date(at).getTimezoneOffset();
  const sign = offset >= 0 ? "+" : "-";
  const abs = Math.abs(offset);
  return `${zone}（UTC${sign}${pad(Math.floor(abs / 60))}:${pad(abs % 60)}）`;
}

/**
 * Switching the range always starts from an empty selection; anything picked
 * under the previous window belongs to that window and must not leak into the
 * next query.
 */
export function withRange(_state: LearnState, choice: RangeChoice): LearnState {
  return { choice, picked: [] };
}
