import { browserFingerprint, browserId } from "./BrowserFingerprint";

/**
 * Every piece of per-browser UI state lives under a key that carries the
 * browser's durable id, so a second admin — or a second browser on the same
 * machine — gets its own layout instead of overwriting the first one's, and the
 * layout survives a User-Agent or GPU change that would move the fingerprint.
 *
 * `origin` is added for topology state, which only makes sense per Master.
 */
export function scopedKey(base: string, opts: { origin?: boolean } = {}): string {
  const id = browserId();
  if (!opts.origin || typeof window === "undefined") return `${base}:${id}`;
  return `${base}:${id}:${window.location.origin}`;
}

/**
 * Pre-browser-id key (fingerprint scoped). Only used to move existing layouts
 * onto the durable id once; nothing writes here any more.
 */
export function fingerprintScopedKey(base: string, opts: { origin?: boolean } = {}): string {
  const fp = browserFingerprint();
  if (!opts.origin || typeof window === "undefined") return `${base}:${fp}`;
  return `${base}:${fp}:${window.location.origin}`;
}

export function readJson<T>(key: string): T | null {
  try {
    const raw = localStorage.getItem(key);
    if (!raw) return null;
    return JSON.parse(raw) as T;
  } catch {
    return null;
  }
}

export function writeJson(key: string, value: unknown): void {
  try {
    localStorage.setItem(key, JSON.stringify(value));
  } catch {
    /* quota / private mode */
  }
}

export function removeKey(key: string): void {
  try {
    localStorage.removeItem(key);
  } catch {
    /* ignore */
  }
}

/**
 * Move a pre-fingerprint key onto its scoped successor exactly once. If the
 * scoped key already holds data, the legacy copy is dropped rather than
 * clobbering it.
 */
export function migrateLegacyKey(legacyKey: string, nextKey: string): void {
  if (legacyKey === nextKey) return;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(legacyKey);
  } catch {
    return;
  }
  if (raw == null) return;
  let hasNext = false;
  try {
    hasNext = localStorage.getItem(nextKey) != null;
  } catch {
    /* ignore */
  }
  if (!hasNext) {
    try {
      localStorage.setItem(nextKey, raw);
    } catch {
      return;
    }
  }
  removeKey(legacyKey);
}
