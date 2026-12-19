import { fingerprintScopedKey, migrateLegacyKey, readJson, scopedKey, writeJson } from "../core/ScopedStorage";

const BASE = "lasitan_subnet_labels";

/** Per browser id + per Master origin. */
function storageKey(): string {
  return scopedKey(BASE, { origin: true });
}

function legacyKey(): string {
  return `${BASE}:${window.location.origin}`;
}

function fpKey(): string {
  return fingerprintScopedKey(BASE, { origin: true });
}

/** Display names for VPN subnet zones, keyed by prefix (e.g. "10.20.0.0/24"). */
export type SubnetLabelMap = Record<string, string>;

function readRaw(): SubnetLabelMap {
  migrateLegacyKey(legacyKey(), storageKey());
  migrateLegacyKey(fpKey(), storageKey());
  const parsed = readJson<Record<string, unknown>>(storageKey());
  if (!parsed || typeof parsed !== "object") return {};
  const out: SubnetLabelMap = {};
  for (const [k, v] of Object.entries(parsed)) {
    if (typeof v === "string" && v.trim()) out[k] = v.trim();
  }
  return out;
}

let cache: SubnetLabelMap | null = null;

export function getSubnetLabels(): SubnetLabelMap {
  if (!cache) cache = readRaw();
  return cache;
}

export function getSubnetLabel(prefix: string): string {
  return getSubnetLabels()[prefix] || "";
}

/** Empty name clears the custom label (zone falls back to the prefix). */
export function setSubnetLabel(prefix: string, name: string) {
  const labels = { ...getSubnetLabels() };
  const trimmed = name.trim();
  if (!trimmed) delete labels[prefix];
  else labels[prefix] = trimmed.slice(0, 64);
  cache = labels;
  writeJson(storageKey(), labels);
}
