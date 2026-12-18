import { UpgradeTargets } from "../api/UpgradeTargets";
import { demoUpgrade } from "../core/demoVersion";
import type { UpgradeReport, UpgradeRequest, UpgradeResult, UpgradeStatus } from "../core/models";
import { notify, state } from "../core/state";
import { isLive } from "./LiveSocket";
import { loadVersion } from "./VersionCheck";

export const MASTER_KEY = "master";

const WATCH_MS = 4000;
const GIVE_UP_MS = 15 * 60_000;
const RELOAD_DELAY_MS = 1800;
/** Remembers which completion already reloaded this tab. */
const RELOADED_KEY = "lasitan_upgrade_reloaded";
let watchTimer: number | null = null;
let reloadTimer: number | null = null;

export function isUpgrading(key: string): boolean {
  const p = state.upgrades[key]?.phase;
  return p === "sending" || p === "running";
}

function setStatus(key: string, patch: Partial<UpgradeStatus>) {
  const base: UpgradeStatus = state.upgrades[key] ?? { phase: "sending", message: "", from: "", at: Date.now() };
  state.upgrades = { ...state.upgrades, [key]: { ...base, ...patch } };
  notify();
}

function versionOf(key: string): string {
  if (key === MASTER_KEY) return state.version?.current || "";
  return state.version?.outdatedAgents.find((a) => a.nodeId === key)?.version || "";
}

function targetKeys(req: UpgradeRequest): string[] {
  const keys = new Set<string>(req.nodeIds || []);
  if (req.outdated) (state.version?.outdatedAgents || []).forEach((a) => keys.add(a.nodeId));
  if (req.master) keys.add(MASTER_KEY);
  return [...keys].filter((k) => !isUpgrading(k));
}

function applyResult(key: string, r: UpgradeResult | undefined) {
  if (!r) return setStatus(key, { phase: "failed", message: "Master 未返回结果" });
  setStatus(key, r.ok ? { phase: "running", message: r.message || "升级进程已启动" } : { phase: "failed", message: r.message });
}

/** Asks the Master to start updaters, then follows the pushed report. */
export async function startUpgrade(req: UpgradeRequest, knownVersions: Record<string, string> = {}) {
  const keys = targetKeys(req);
  if (!keys.length) return;
  const now = Date.now();
  keys.forEach((k) =>
    setStatus(k, { phase: "sending", message: "正在下发升级指令…", from: knownVersions[k] ?? versionOf(k), at: now }),
  );

  if (state.demo) {
    await new Promise((r) => setTimeout(r, 700));
    keys.forEach((k) => setStatus(k, { phase: "running", message: "升级进程已启动（演示）" }));
    window.setTimeout(() => {
      keys.forEach((k) => {
        demoUpgrade(k);
        setStatus(k, { phase: "done", message: "已升级到最新版本（演示）" });
      });
      void loadVersion();
    }, 3500);
    return;
  }

  const nodeIds = keys.filter((k) => k !== MASTER_KEY);
  try {
    const res = await UpgradeTargets({ master: keys.includes(MASTER_KEY), nodeIds, force: req.force });
    nodeIds.forEach((id) => applyResult(id, res.agents.find((a) => a.nodeId === id)));
    if (keys.includes(MASTER_KEY)) applyResult(MASTER_KEY, res.master);
    applyUpgradeReport(res.upgrade);
  } catch (e) {
    keys.forEach((k) => setStatus(k, { phase: "failed", message: (e as Error).message }));
  }
  ensureWatch();
}

/**
 * Folds the Master's report into local state. The Master is the authority on
 * every upgrade it started, so a pushed "running/done/failed" always wins over
 * the optimistic state set by the click.
 */
export function applyUpgradeReport(r: UpgradeReport | null | undefined) {
  if (!r?.targets?.length) return;
  let changed = false;
  let masterDone = 0;
  const next = { ...state.upgrades };
  for (const t of r.targets) {
    const cur = next[t.key];
    if (!cur || cur.phase !== t.phase || cur.message !== t.message || cur.at !== t.atMs) {
      next[t.key] = { phase: t.phase, message: t.message, from: t.from || cur?.from || "", at: t.atMs };
      changed = true;
    }
    // Only a transition this page actually watched may reload it: the Master
    // keeps a finished report for ten minutes, so a freshly opened tab that
    // treats a stale "done" as "just finished" would reload in a loop.
    if (t.key === MASTER_KEY && t.phase === "done" && (cur?.phase === "running" || cur?.phase === "sending")) {
      masterDone = t.atMs;
    }
  }
  if (!changed) return;
  state.upgrades = next;
  notify();
  if (masterDone > 0) reloadSoon(masterDone);
}

/**
 * The Master came back with a new version: reload onto the new UI build.
 *
 * `atMs` identifies one completion; a tab reloads at most once for it, even
 * across the reload itself (sessionStorage survives, module state does not).
 */
function reloadSoon(atMs: number) {
  if (reloadTimer != null || state.demo) return;
  const stamp = String(atMs);
  let handled = "";
  try {
    handled = sessionStorage.getItem(RELOADED_KEY) || "";
  } catch {
    handled = "";
  }
  if (handled === stamp) return;
  try {
    sessionStorage.setItem(RELOADED_KEY, stamp);
  } catch {
    // Private mode without storage: the in-page transition guard still holds.
  }
  reloadTimer = window.setTimeout(() => location.reload(), RELOAD_DELAY_MS);
}

function ensureWatch() {
  if (watchTimer != null) return;
  watchTimer = window.setInterval(() => void watchTick(), WATCH_MS);
}

/**
 * Local safety net: a target whose upgrade never reports back fails after
 * GIVE_UP_MS. While the socket is up progress arrives by push, so nothing is
 * polled; with the socket down /api/version carries the same report.
 */
async function watchTick() {
  const running = Object.entries(state.upgrades).filter(([, s]) => s.phase === "running" || s.phase === "sending");
  if (!running.length) {
    if (watchTimer != null) clearInterval(watchTimer);
    watchTimer = null;
    return;
  }
  running.forEach(([key, s]) => {
    if (Date.now() - s.at > GIVE_UP_MS) setStatus(key, { phase: "failed", message: `等待超时：请到该机器查看升级日志（${s.message}）` });
  });
  if (isLive()) return;
  await pollFallback();
}

async function pollFallback() {
  try {
    await loadVersion();
  } catch {
    if (state.upgrades[MASTER_KEY]?.phase === "running") setStatus(MASTER_KEY, { message: "Master 重启中…" });
    return;
  }
  applyUpgradeReport(state.version?.upgrades);
  // Belt and braces when the Master predates the report: version comparison.
  const master = state.upgrades[MASTER_KEY];
  if (master?.phase === "running" && state.version?.current && state.version.current !== master.from) {
    const at = Date.now();
    setStatus(MASTER_KEY, { phase: "done", message: `已升级到 v${state.version.current}，即将刷新页面`, at });
    reloadSoon(at);
  }
}
