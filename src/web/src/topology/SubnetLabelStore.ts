const KEY_PREFIX = "lasitan_subnet_labels:";

function storageKey(): string {
  return KEY_PREFIX + window.location.origin;
}

/** Display names for VPN subnet zones, keyed by prefix (e.g. "10.20.0.0/24"). */
export type SubnetLabelMap = Record<string, string>;

function readRaw(): SubnetLabelMap {
  try {
    const raw = localStorage.getItem(storageKey());
    if (!raw) return {};
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object") return {};
    const out: SubnetLabelMap = {};
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof v === "string" && v.trim()) out[k] = v.trim();
    }
    return out;
  } catch {
    return {};
  }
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
  try {
    localStorage.setItem(storageKey(), JSON.stringify(labels));
  } catch {
    /* quota / private mode */
  }
}
