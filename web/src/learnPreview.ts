// Preview payload helpers. The preview endpoint returns temporarily stored,
// already redacted snippets bound to the confirmed window; the page validates
// the shape before rendering so a truncated body never shows partial text.

export type PreviewSnippet = {
  projectId: string;
  projectName: string;
  sessionKey: string;
  snippetId: string;
  at: number;
  turn: number;
  role: string;
  text: string;
  redacted: boolean;
  truncated: boolean;
};

export type PreviewPayload = {
  previewId: string;
  from: number;
  to: number;
  target: string;
  selectionDigest: string;
  sessions: string[];
  snippets: PreviewSnippet[];
  modelCalls: number;
  expiresAt: number;
};

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function parsePreviewPayload(value: unknown): PreviewPayload | null {
  if (!isRecord(value)) return null;
  const { previewId, from, to, target, selectionDigest, sessions, snippets, modelCalls, expiresAt } = value;
  if (typeof previewId !== "string" || previewId === "") return null;
  if (typeof from !== "number" || typeof to !== "number") return null;
  if (typeof target !== "string" || typeof selectionDigest !== "string") return null;
  if (!Array.isArray(sessions) || sessions.some((key) => typeof key !== "string")) return null;
  if (typeof modelCalls !== "number" || !Number.isFinite(modelCalls)) return null;
  if (typeof expiresAt !== "number" || !Number.isFinite(expiresAt)) return null;
  if (!Array.isArray(snippets)) return null;
  for (const snippet of snippets) {
    if (
      !isRecord(snippet) ||
      typeof snippet.projectId !== "string" ||
      typeof snippet.projectName !== "string" ||
      typeof snippet.sessionKey !== "string" ||
      typeof snippet.snippetId !== "string" ||
      typeof snippet.at !== "number" ||
      typeof snippet.turn !== "number" ||
      typeof snippet.role !== "string" ||
      typeof snippet.text !== "string" ||
      typeof snippet.redacted !== "boolean" ||
      typeof snippet.truncated !== "boolean"
    ) {
      return null;
    }
  }
  return { previewId, from, to, target, selectionDigest, sessions, snippets, modelCalls, expiresAt };
}

export type PreviewRequest = {
  from: number;
  to: number;
  target: string;
  items: { projectId: string; sessionKey: string; snippetId: string }[];
};

/**
 * Confirms a preview response belongs to the request the page just sent: the
 * target, window and the exact set of snippet identities must match. The
 * response's own selectionDigest cannot be its only check, otherwise a stale
 * or replayed response could confirm itself.
 */
export function previewMatchesRequest(request: PreviewRequest, preview: PreviewPayload): boolean {
  if (preview.target !== request.target) return false;
  if (preview.from !== request.from || preview.to !== request.to) return false;
  if (preview.snippets.length !== request.items.length) return false;
  const want = new Set(request.items.map((item) => `${item.projectId}\n${item.sessionKey}\n${item.snippetId}`));
  if (want.size !== request.items.length) return false;
  const seen = new Set<string>();
  const sessions = new Set<string>();
  for (const snippet of preview.snippets) {
    const key = `${snippet.projectId}\n${snippet.sessionKey}\n${snippet.snippetId}`;
    if (!want.has(key) || seen.has(key)) return false;
    seen.add(key);
    sessions.add(snippet.sessionKey);
  }
  if (preview.sessions.length !== sessions.size) return false;
  return preview.sessions.every((key) => sessions.has(key));
}
