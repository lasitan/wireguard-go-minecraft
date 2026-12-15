/**
 * Stable per-browser id, used to namespace layout state (card positions, zone
 * rectangles, drawer size) so two admins on the same Master never overwrite
 * each other's arrangement.
 *
 * Not an identity: it is spoofable and drifts. Anything that must survive a
 * device switch has to be keyed by (account, fingerprint), not the fingerprint
 * alone.
 */

const SALT_KEY = "lasitan_fp_salt";

function readSalt(): string {
  try {
    const raw = localStorage.getItem(SALT_KEY);
    if (raw && raw.length >= 8) return raw;
  } catch {
    /* private mode / quota */
  }
  const bytes = new Uint8Array(8);
  try {
    crypto.getRandomValues(bytes);
  } catch {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
  }
  const salt = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  try {
    localStorage.setItem(SALT_KEY, salt);
  } catch {
    /* ignore */
  }
  return salt;
}

function canvasHash(): string {
  try {
    const c = document.createElement("canvas");
    c.width = 64;
    c.height = 32;
    const ctx = c.getContext("2d");
    if (!ctx) return "";
    ctx.textBaseline = "top";
    ctx.font = "11px system-ui, sans-serif";
    ctx.fillStyle = "#f38020";
    ctx.fillRect(0, 0, 64, 32);
    ctx.fillStyle = "#ffffff";
    ctx.fillText("lasitan-fp", 2, 4);
    return c.toDataURL().slice(-96);
  } catch {
    return "";
  }
}

function gpuInfo(): string {
  try {
    const c = document.createElement("canvas");
    const gl = c.getContext("webgl") as WebGLRenderingContext | null;
    if (!gl) return "";
    const ext = gl.getExtension("WEBGL_debug_renderer_info");
    if (!ext) return "";
    return String(gl.getParameter(ext.UNMASKED_RENDERER_WEBGL) || "");
  } catch {
    return "";
  }
}

/** Two independent FNV-1a-ish passes → 16 hex chars. Fast, sync, non-crypto. */
function hash(input: string): string {
  let a = 0x811c9dc5;
  let b = 0x01000193;
  for (let i = 0; i < input.length; i++) {
    const c = input.charCodeAt(i);
    a = Math.imul(a ^ c, 0x01000193) >>> 0;
    b = Math.imul(b + c, 0x85ebca6b) >>> 0;
  }
  return a.toString(16).padStart(8, "0") + b.toString(16).padStart(8, "0");
}

let cached: string | null = null;

export function browserFingerprint(): string {
  if (cached) return cached;
  if (typeof window === "undefined") {
    cached = "server";
    return cached;
  }
  const nav = window.navigator;
  const parts = [
    nav.userAgent || "",
    nav.platform || "",
    nav.language || "",
    (nav.languages || []).join(","),
    String(new Date().getTimezoneOffset()),
    `${window.screen.width}x${window.screen.height}x${window.devicePixelRatio || 1}`,
    String(window.screen.colorDepth || 0),
    String(nav.hardwareConcurrency || 0),
    canvasHash(),
    gpuInfo(),
    readSalt(),
  ];
  cached = hash(parts.join("|"));
  return cached;
}
