// Preview consent helpers. A preview credential is the short-lived previewId
// returned by POST /api/learning/preview together with the selection digest,
// the offline-mock target and its expiry. The page keeps it in memory only:
// changing the selection or target, cancelling or confirming after expiry
// withdraws it, and a credential that no longer matches fails the check so the
// user has to preview again.

import type { PreviewPayload } from "./learnPreview";

export const PREVIEW_TARGET = "offline-mock";

export type PreviewCredential = {
  previewId: string;
  selectionDigest: string;
  target: string;
  expiresAt: number;
};

export type CredentialExpectation = {
  selectionDigest: string;
  target: string;
  now: number;
};

export type CredentialState = "ok" | "target" | "selection" | "expired";

export function credentialFromPreview(payload: PreviewPayload): PreviewCredential {
  return {
    previewId: payload.previewId,
    selectionDigest: payload.selectionDigest,
    target: payload.target,
    expiresAt: payload.expiresAt,
  };
}

/**
 * Checks a credential against the selection, target and clock the page holds
 * now. The target is checked first: a preview issued for anything else than
 * the offline mock can never be confirmed, even if it is still fresh.
 */
export function credentialState(
  credential: PreviewCredential,
  expected: CredentialExpectation,
): CredentialState {
  if (credential.target !== PREVIEW_TARGET || credential.target !== expected.target) return "target";
  if (credential.selectionDigest !== expected.selectionDigest) return "selection";
  if (!Number.isFinite(credential.expiresAt) || expected.now >= credential.expiresAt) return "expired";
  return "ok";
}
