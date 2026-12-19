import {
  fingerprintScopedKey,
  migrateLegacyKey,
  readJson,
  removeKey,
  scopedKey,
  writeJson,
} from "../core/ScopedStorage";

/**
 * User-chosen rectangle for a subnet zone ("网络组" window). The drawn box is
 * always `userRect ∪ nodeBounds`, so growing a zone never clips its cards and
 * adding a node never throws away the size the user picked.
 */
export type ZoneRect = { x: number; y: number; w: number; h: number };

const BASE = "lasitan_zone_rect";
export const ZONE_MIN_W = 240;
export const ZONE_MIN_H = 160;

type ZoneRectMap = Record<string, ZoneRect>;

let cache: ZoneRectMap | null = null;
let saveTimer: number | null = null;

function storageKey(): string {
  return scopedKey(BASE, { origin: true });
}

function isNum(n: unknown): n is number {
  return typeof n === "number" && Number.isFinite(n);
}

export function clampZoneRect(r: ZoneRect): ZoneRect {
  const w = Math.max(ZONE_MIN_W, Math.round(r.w));
  const h = Math.max(ZONE_MIN_H, Math.round(r.h));
  return { x: Math.round(r.x), y: Math.round(r.y), w, h };
}

function readAll(): ZoneRectMap {
  if (cache) return cache;
  // One-time move from the fingerprint-scoped key onto the durable browser id.
  migrateLegacyKey(fingerprintScopedKey(BASE, { origin: true }), storageKey());
  const raw = readJson<Record<string, unknown>>(storageKey());
  const out: ZoneRectMap = {};
  if (raw && typeof raw === "object") {
    for (const [prefix, v] of Object.entries(raw)) {
      if (!v || typeof v !== "object") continue;
      const o = v as Record<string, unknown>;
      if (!isNum(o.x) || !isNum(o.y) || !isNum(o.w) || !isNum(o.h)) continue;
      out[prefix] = clampZoneRect({ x: o.x, y: o.y, w: o.w, h: o.h });
    }
  }
  cache = out;
  return out;
}

export function getZoneRect(prefix: string): ZoneRect | null {
  return readAll()[prefix] || null;
}

export function getZoneRects(): ZoneRectMap {
  return readAll();
}

function scheduleSave() {
  if (saveTimer != null) window.clearTimeout(saveTimer);
  saveTimer = window.setTimeout(() => {
    saveTimer = null;
    flushZoneRects();
  }, 280);
}

export function flushZoneRects() {
  if (!cache) return;
  writeJson(storageKey(), cache);
}

export function setZoneRect(prefix: string, rect: ZoneRect) {
  const all = readAll();
  all[prefix] = clampZoneRect(rect);
  scheduleSave();
}

export function translateZoneRect(prefix: string, dx: number, dy: number) {
  const cur = getZoneRect(prefix);
  if (!cur) return;
  setZoneRect(prefix, { ...cur, x: cur.x + dx, y: cur.y + dy });
}

export function resetZoneRect(prefix: string) {
  const all = readAll();
  if (!(prefix in all)) return;
  delete all[prefix];
  flushZoneRects();
}

/** Drop overrides whose subnet disappeared from the mesh. */
export function pruneZoneRects(livePrefixes: Set<string>) {
  const all = readAll();
  let changed = false;
  for (const prefix of Object.keys(all)) {
    if (livePrefixes.has(prefix)) continue;
    delete all[prefix];
    changed = true;
  }
  if (changed) flushZoneRects();
}

export function clearZoneRectStorage() {
  cache = {};
  removeKey(storageKey());
}
