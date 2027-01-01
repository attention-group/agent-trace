export type Progress = {
  seq: number;
  committedAt: number;
  lastSuccess: number;
  committed: number;
  partial: number;
  skipped: number;
  retryable: boolean;
};

export type Feed = { latest: Progress; seen: number };

// Only a successful refresh consumes pending updates. A lower sequence on a
// fresh status snapshot signals an index reset. Ignore late event replays.
export function mergeProgress(previous: Feed | undefined, next: Progress, source: "poll" | "refresh" | "event"): Feed {
  if (source === "event" && previous && next.seq <= previous.latest.seq) return previous;
  if (!previous || next.seq < previous.latest.seq || (source === "refresh" && !next.retryable)) {
    return { latest: next, seen: next.seq };
  }
  return { latest: next, seen: previous.seen };
}
