// Learning selection helpers. A selection is the plain list of snippet IDs the
// user picked, in the order they were picked: a session checkbox selects or
// drops every snippet of that session, expanding a session lets a single
// snippet be excluded again, and the summary only counts IDs that are still on
// screen under the current project and confirmed window.

export type SelectableSnippet = { id: string };

export type SelectableSession = {
  projectId: string;
  sessionKey: string;
  snippets: readonly SelectableSnippet[];
};

export type SelectionSummary = { sessions: number; snippets: number };

export type LearningSelectionItem = { projectId: string; sessionKey: string; snippetId: string };

export type LearningSelectionPayload = {
  from: number;
  to: number;
  items: LearningSelectionItem[];
};

export type SelectionScope = { from: number; to: number };

/** A fresh selection; changing the range or project starts from this. */
export function emptySelection(): string[] {
  return [];
}

/** Selects every snippet of a session, or drops all of them; never duplicates. */
export function toggleSession(
  selected: readonly string[],
  session: SelectableSession,
  select: boolean,
): string[] {
  const ids = session.snippets.map((snippet) => snippet.id);
  if (!select) {
    const dropped = new Set(ids);
    return selected.filter((id) => !dropped.has(id));
  }
  const have = new Set(selected);
  return [...selected, ...ids.filter((id) => !have.has(id))];
}

/** Selects or excludes one snippet; excluding the last one unselects its session. */
export function toggleSnippet(selected: readonly string[], snippetId: string, select: boolean): string[] {
  const have = selected.includes(snippetId);
  if (select) return have ? [...selected] : [...selected, snippetId];
  return selected.filter((id) => id !== snippetId);
}

/** How many sessions and snippets are picked, counting only listed snippets. */
export function summarizeSelection(
  selected: readonly string[],
  sessions: readonly SelectableSession[],
): SelectionSummary {
  const picked = new Set(selected);
  let sessionCount = 0;
  let snippetCount = 0;
  for (const session of sessions) {
    const count = session.snippets.filter((snippet) => picked.has(snippet.id)).length;
    if (count > 0) sessionCount += 1;
    snippetCount += count;
  }
  return { sessions: sessionCount, snippets: snippetCount };
}

/**
 * Narrows the picked IDs to the snippets currently listed and builds the
 * payload the preview request validates: the confirmed window plus one entry
 * per picked snippet carrying its own project and session. IDs from an earlier
 * range or project can never travel with the request, even if a stale state
 * update left them behind.
 */
export function buildLearningSelection(
  selected: readonly string[],
  sessions: readonly SelectableSession[],
  scope: SelectionScope,
): LearningSelectionPayload {
  const picked = new Set(selected);
  const items: LearningSelectionItem[] = [];
  for (const session of sessions) {
    for (const snippet of session.snippets) {
      if (picked.has(snippet.id)) {
        items.push({ projectId: session.projectId, sessionKey: session.sessionKey, snippetId: snippet.id });
      }
    }
  }
  return { from: scope.from, to: scope.to, items };
}

/** Whether a listed session has every snippet picked, some, or none. */
export function sessionPickState(
  selected: readonly string[],
  session: SelectableSession,
): "none" | "some" | "all" {
  const picked = new Set(selected);
  const count = session.snippets.filter((snippet) => picked.has(snippet.id)).length;
  if (count === 0) return "none";
  return count === session.snippets.length ? "all" : "some";
}
