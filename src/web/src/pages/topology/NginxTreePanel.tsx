import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { ReactNode } from "react";
import {
  DeleteNginxCert,
  DeleteNginxNode,
  DownloadNginxCert,
  GetNginx,
  PostNginxSudo,
  PutNginxAcme,
  PutNginxNode,
} from "../../api/nginx";
import type {
  NginxAcmePolicy,
  NginxCert,
  NginxCertGroup,
  NginxCertReport,
  NginxCertSiteRef,
  NginxConfig,
  NginxDNSStatus,
  NginxGRPC,
  NginxHTTP,
  NginxNode,
  NginxSite,
  NginxStatus,
  NginxView,
  NginxWS,
} from "../../core/models";
import { Hint } from "../../ui/Hint";
import { showToast } from "../../ui/toastStore";
import { copyText } from "../../utils/copyText";
import { badServerName } from "../../core/serverName";
import "./nginxTreePanel.css";

/**
 * Nginx drill-down: every card → managed cards (tree) → one card's spec.
 *
 * Ordering rule from the product spec: the card list comes first. Once at
 * least one card is managed, the tree of managed cards is what you land on,
 * and a single card opens the config editor (sites are the main branch).
 * Any card can host nginx now; "mother" is only a topology label.
 *
 * Copy rule: the surface only prints functional names and real values. Every
 * "how this behaves" sentence lives in a <Hint> badge, which opens on hover,
 * tap and keyboard focus.
 */

type Mode = "install" | "tree" | "certs" | "config";

const uid = () => Math.random().toString(36).slice(2, 8);

function emptyWS(): NginxWS {
  return { enabled: false, compression: "off", readTimeout: "", sendTimeout: "" };
}
function emptyGRPC(): NginxGRPC {
  return {
    enabled: false,
    socketKeepalive: false,
    readTimeout: "",
    sendTimeout: "",
    connectTimeout: "",
    bufferSize: "",
  };
}
function emptyHTTP(): NginxHTTP {
  return {
    clientMaxBodySize: "",
    keepaliveTimeout: "",
    sendTimeout: "",
    proxyConnectTimeout: "",
    proxyReadTimeout: "",
    proxySendTimeout: "",
    gzip: false,
    gzipCompLevel: "",
    gzipTypes: "",
    accessLog: true,
  };
}

function newSite(name: string): NginxSite {
  return {
    id: "s" + uid(),
    name,
    enabled: true,
    listens: [{ port: 80 }],
    ws: emptyWS(),
    grpc: emptyGRPC(),
    http: emptyHTTP(),
    locations: [{ id: "l" + uid(), path: "/", kind: "proxy", target: "127.0.0.1:8080" }],
  };
}

function defaultConfig(_m: NginxNode): NginxConfig {
  // No site is invented for the operator: the address is not a domain and a
  // server_name of the card's own IP is a site nobody asked for.
  return { enabled: true, sites: [] };
}

/** First site whose server_name the Master would reject, or "" when all pass. */
function firstBadSite(cfg: NginxConfig | null): string {
  for (const s of cfg?.sites || []) {
    if (badServerName(s.name)) return s.name;
  }
  return "";
}

/** "10.7.0.5/24" → "10.7.0.0/24" so mothers group by subnet. */
function subnetOf(cidr: string): string {
  const [ip, bitsRaw] = String(cidr || "").split("/");
  const bits = Number(bitsRaw || 24);
  const parts = ip.split(".").map(Number);
  if (parts.length !== 4 || parts.some((p) => !Number.isFinite(p)) || !Number.isFinite(bits)) {
    return "未分网段";
  }
  let n = ((parts[0] << 24) >>> 0) + (parts[1] << 16) + (parts[2] << 8) + parts[3];
  const mask = bits === 0 ? 0 : (0xffffffff << (32 - bits)) >>> 0;
  n = (n & mask) >>> 0;
  const net = [(n >>> 24) & 255, (n >>> 16) & 255, (n >>> 8) & 255, n & 255].join(".");
  return `${net}/${bits}`;
}

function siteSummary(s: NginxSite): string {
  const ports = s.listens.map((l) => `${l.port}${l.tls ? "s" : ""}`).join(" · ");
  return ports || "未设端口";
}

function isManaged(m: NginxNode): boolean {
  return Boolean(m.nginx?.enabled);
}

/** Everything the card serves: the project's own sites plus the ones taken over. */
function siteCount(m: NginxNode): number {
  const gone = new Set((m.nginx?.importDeleted ?? []).map((k) => k.trim()));
  const inherited = (m.status?.imported ?? []).filter((f) => !f.source || !gone.has(f.source));
  return (m.nginx?.sites?.length ?? 0) + inherited.length;
}

export function NginxTreePanel({ onClose }: { onClose: () => void }) {
  const [view, setView] = useState<NginxView | null>(null);
  const [mode, setMode] = useState<Mode>("install");
  const [activeId, setActiveId] = useState("");
  const [draft, setDraft] = useState<NginxConfig | null>(null);
  const [picked, setPicked] = useState<Set<string>>(() => new Set());
  const [openSite, setOpenSite] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [note, setNote] = useState("");
  const [password, setPassword] = useState("");
  // Latch so the first load decides where to land, but later refreshes do not
  // yank the operator out of the editor.
  const landed = useRef(false);

  const load = useCallback(async () => {
    setErr("");
    try {
      const v = await GetNginx();
      setView(v);
      if (!landed.current) {
        landed.current = true;
        const managed = v.nodes.filter(isManaged);
        setMode(managed.length ? "tree" : "install");
        setPicked(new Set(v.nodes.filter((m) => !m.nginx).map((m) => m.id)));
      }
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const mothers = view?.nodes ?? [];
  const certs = view?.certs ?? [];
  const acme = view?.acme ?? { enabled: false };
  const groups = view?.certGroups ?? [];
  const managed = useMemo(() => mothers.filter(isManaged), [mothers]);
  const active = useMemo(() => mothers.find((m) => m.id === activeId), [mothers, activeId]);

  // Window title carries the entity name: a mode noun for lists, the card's
  // own name once you are inside one.
  const kicker = mode === "config" ? "Nginx · 配置" : "Nginx";
  const title =
    mode === "install"
      ? "安装"
      : mode === "tree"
        ? "集群"
        : mode === "certs"
          ? "证书"
          : active?.name || active?.id.slice(0, 8) || "配置";

  function openMother(id: string) {
    const m = mothers.find((x) => x.id === id);
    if (!m) return;
    setActiveId(id);
    setDraft(m.nginx ? structuredClone(m.nginx) : defaultConfig(m));
    setOpenSite(m.nginx?.sites?.[0]?.id ?? "");
    setMode("config");
    setErr("");
    setNote("");
  }

  /** Cards whose last status says the agent could not get root. */
  const needRoot = useMemo(
    () => mothers.filter((m) => (m.status?.error || "").includes("需要 root 权限")),
    [mothers],
  );

  async function elevate() {
    if (needRoot.length === 0 || !password) return;
    setBusy(true);
    setErr("");
    try {
      for (const m of needRoot) {
        await PostNginxSudo(m.id, password);
      }
      setPassword("");
      setNote("已提权，正在重试");
      // Installing after elevation takes tens of seconds, and the agent restarts
      // to keep root, so look again a few times instead of once.
      for (const ms of [2000, 6000, 15000, 30000]) {
        window.setTimeout(() => void load(), ms);
      }
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function installPicked() {
    const targets = mothers.filter((m) => picked.has(m.id));
    if (targets.length === 0) return;
    const bad = targets.find((m) => firstBadSite(m.nginx ?? null));
    if (bad) {
      setMode("config");
      setActiveId(bad.id);
      setDraft(bad.nginx ? structuredClone(bad.nginx) : defaultConfig(bad));
      setErr(`站点名称无效 ${firstBadSite(bad.nginx ?? null)}`);
      return;
    }
    setBusy(true);
    setErr("");
    try {
      for (const m of targets) {
        const cfg = m.nginx ? { ...m.nginx, enabled: true } : defaultConfig(m);
        const next = await PutNginxNode(m.id, cfg);
        setView(next);
      }
      setNote("已下发");
      setMode("tree");
      const first = targets[0].id;
      setActiveId(first);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function saveDraft() {
    if (!active || !draft) return;
    const bad = firstBadSite(draft);
    if (bad) {
      setErr(`站点名称无效 ${bad}`);
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const next = await PutNginxNode(active.id, draft);
      setView(next);
      setNote("已保存并下发");
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function stopManaged() {
    if (!active || !draft) return;
    const bad = firstBadSite(draft);
    if (bad) {
      setErr(`站点名称无效 ${bad}`);
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const next = await PutNginxNode(active.id, { ...draft, enabled: false });
      setView(next);
      setNote("已停用");
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function forget() {
    if (!active) return;
    setBusy(true);
    setErr("");
    try {
      const next = await DeleteNginxNode(active.id);
      setView(next);
      setDraft(null);
      setMode("tree");
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  /**
   * Drop one adopted source. It is imported once and belongs to the project
   * afterwards, so the source key is recorded on the card and the agent stops
   * copying it in; the operator's own unsaved edits in the draft are kept.
   */
  async function deleteImported(source: string) {
    if (!active) return;
    const base = active.nginx ?? { enabled: true, sites: [] };
    const keys = (base.importDeleted ?? []).filter((k) => k !== source);
    const cfg: NginxConfig = { ...base, enabled: true, importDeleted: [...keys, source] };
    setBusy(true);
    setErr("");
    try {
      const next = await PutNginxNode(active.id, cfg);
      setView(next);
      setDraft((prev) => (prev ? { ...prev, enabled: true, importDeleted: cfg.importDeleted } : prev));
      setNote("已删除");
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  /**
   * Deploy one certificate group: every site under the domain gets a TLS
   * listen and the automatic certificate, then the card is pushed. Re-pushing
   * also retries an order that failed, because a self-signed placeholder no
   * longer counts as a valid certificate on the card.
   */
  async function deployGroup(g: NginxCertGroup): Promise<NginxView | null> {
    const byNode = new Map<string, NginxCertSiteRef[]>();
    for (const ref of g.sites) {
      const list = byNode.get(ref.nodeId) ?? [];
      list.push(ref);
      byNode.set(ref.nodeId, list);
    }
    let next: NginxView | null = null;
    for (const [nodeId, refs] of byNode) {
      const node = mothers.find((m) => m.id === nodeId);
      if (!node?.nginx) continue;
      const cfg = structuredClone(node.nginx);
      cfg.sites = cfg.sites ?? [];
      for (const ref of refs) {
        const site = cfg.sites.find((s) => s.id === ref.siteId);
        if (!site) continue;
        if (!site.listens.some((l) => l.tls)) {
          site.listens = [...site.listens, { port: 443, tls: true }];
        }
        site.tls = { certId: "", auto: true, protocols: site.tls?.protocols };
        site.enabled = true;
      }
      cfg.enabled = true;
      next = await PutNginxNode(nodeId, cfg);
    }
    return next;
  }

  async function applyGroup(g: NginxCertGroup) {
    if (!acme.enabled) {
      setErr("ACME 未启用");
      return;
    }
    setBusy(true);
    setErr("");
    setNote("");
    try {
      const next = await deployGroup(g);
      if (next) setView(next);
      setNote("已下发");
      for (const ms of [8000, 20000, 45000]) window.setTimeout(() => void load(), ms);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function applyAll() {
    if (!acme.enabled) {
      setErr("ACME 未启用");
      return;
    }
    setBusy(true);
    setErr("");
    setNote("");
    try {
      let next: NginxView | null = null;
      for (const g of groups) {
        const v = await deployGroup(g);
        if (v) next = v;
      }
      if (next) setView(next);
      setNote("已下发");
      for (const ms of [8000, 20000, 45000]) window.setTimeout(() => void load(), ms);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  const togglePick = (id: string) => {    setPicked((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  return (
    <aside className="nginx-panel" aria-label="Nginx">
      <div className="nginx-panel-head">
        <div className="nginx-head-title">
          <div className="nginx-panel-kicker">{kicker}</div>
          <h2 title={title}>{title}</h2>
        </div>
        <div className="nginx-head-actions">
          <button type="button" className="icon-btn" aria-label="刷新" onClick={() => void load()}>
            ⟳
          </button>
          <button type="button" className="icon-btn" aria-label="关闭" onClick={onClose}>
            ✕
          </button>
        </div>
      </div>

      <nav className="nginx-crumbs" aria-label="路径">
        <button
          type="button"
          className={mode === "install" ? "is-current" : ""}
          onClick={() => setMode("install")}
        >
          安装
        </button>
        <span aria-hidden>›</span>
        <button
          type="button"
          className={mode === "tree" ? "is-current" : ""}
          onClick={() => setMode("tree")}
          disabled={managed.length === 0}
        >
          卡片 ({managed.length})
        </button>
        <span aria-hidden>›</span>
        <button
          type="button"
          className={mode === "certs" ? "is-current" : ""}
          onClick={() => setMode("certs")}
        >
          证书 ({groups.length})
        </button>
        {mode === "config" ? (
          <>
            <span aria-hidden>›</span>
            <span className="nginx-crumb-leaf">{active?.name || "配置"}</span>
          </>
        ) : null}
      </nav>

      <div className="nginx-panel-body">
        {loading ? <p className="nginx-hint">读取中…</p> : null}
        {err ? <p className="nginx-error">{err}</p> : null}
        {note ? <p className="nginx-note">{note}</p> : null}

        {needRoot.length > 0 ? (
          <div className="nginx-sudo">
            <input
              type="password"
              value={password}
              placeholder="密码"
              autoComplete="current-password"
              onChange={(e) => setPassword(e.target.value)}
            />
            <button type="button" className="nginx-reload" disabled={busy || !password} onClick={() => void elevate()}>
              提权
            </button>
          </div>
        ) : null}

        <AcmeSettings
          acme={acme}
          dns={view?.dns}
          onSaved={(v) => {
            setView(v);
            setNote("已保存并下发");
          }}
        />

        {mode === "install" ? (
          <InstallView
            mothers={mothers}
            certs={certs}
            acme={acme}
            picked={picked}
            onToggle={togglePick}
            onPickAll={() => setPicked(new Set(mothers.map((m) => m.id)))}
            onPickNone={() => setPicked(new Set())}
            onCertChanged={() => void load()}
            onRefresh={() => void load()}
          />
        ) : null}

        {mode === "tree" ? (
          <TreeView mothers={managed} onOpen={openMother} onInstall={() => setMode("install")} />
        ) : null}

        {mode === "certs" ? (
          <CertApply
            groups={groups}
            nodes={mothers}
            acme={acme}
            busy={busy}
            onApply={(g) => void applyGroup(g)}
            onOpenNode={(id) => openMother(id)}
          />
        ) : null}

        {mode === "config" && draft && active ? (
          <ConfigView
            mother={active}
            draft={draft}
            certs={certs}
            acme={acme}
            openSite={openSite}
            onToggleSite={(id) => setOpenSite((cur) => (cur === id ? "" : id))}
            onChange={setDraft}
            onDeleteImported={(src) => void deleteImported(src)}
            onCertChanged={() => void load()}
          />
        ) : null}
      </div>

      <div className="nginx-panel-foot">
        {mode === "install" ? (
          <>
            <button type="button" className="nginx-apply" disabled={busy || picked.size === 0} onClick={() => void installPicked()}>
              {busy ? "下发中…" : `安装 Nginx ${picked.size}`}
            </button>
            <button type="button" className="nginx-reload" onClick={() => void load()}>
              刷新
            </button>
          </>
        ) : null}
        {mode === "tree" ? (
          <>
            <button type="button" className="nginx-apply" onClick={() => setMode("install")}>
              管理安装
            </button>
            <button type="button" className="nginx-reload" onClick={() => void load()}>
              刷新
            </button>
          </>
        ) : null}
        {mode === "certs" ? (
          <>
            <button
              type="button"
              className="nginx-apply"
              disabled={busy || !acme.enabled || groups.length === 0}
              onClick={() => void applyAll()}
            >
              {busy ? "下发中…" : `全部申请 ${groups.length}`}
            </button>
            <button type="button" className="nginx-reload" onClick={() => void load()}>
              刷新
            </button>
          </>
        ) : null}
        {mode === "config" ? (
          <>
            <button type="button" className="nginx-apply" disabled={busy} onClick={() => void saveDraft()}>
              {busy ? "保存中…" : "保存并下发"}
            </button>
            <button type="button" className="nginx-reload" disabled={busy} onClick={() => void stopManaged()}>
              停用
            </button>
            <button type="button" className="nginx-danger" disabled={busy} aria-label="移除纳管" onClick={() => void forget()}>
              移除
            </button>
            <Hint
              label="停用与移除的区别"
              text="停用：保留配置，只让卡片停止 Nginx 并移走生成的配置。移除：清空站点、停止纳管。"
            />
          </>
        ) : null}
      </div>
    </aside>
  );
}

/* —— 安装：卡片列表 + 证书库 ————————————————————————————— */

function InstallView({
  mothers,
  certs,
  acme,
  picked,
  onToggle,
  onPickAll,
  onPickNone,
  onCertChanged,
  onRefresh,
}: {
  mothers: NginxNode[];
  certs: NginxCert[];
  acme: NginxAcmePolicy;
  picked: Set<string>;
  onToggle: (id: string) => void;
  onPickAll: () => void;
  onPickNone: () => void;
  onCertChanged: () => void;
  onRefresh: () => void;
}) {
  return (
    <>
      <div className="nginx-section-head">
        <span className="nginx-section-title">
          卡片
          <Hint
            label="安装说明"
            text="勾选后由该卡片安装 Nginx 并纳入纳管；机器上原有的 Nginx 会被接管，原有站点并入本项目的网站列表并继续对外服务，只是进程改由本面板启动。已纳管的卡片再勾选一次等于重新下发。"
          />
        </span>
        <span className="nginx-section-actions">
          <button type="button" onClick={onPickAll}>
            全选
          </button>
          <button type="button" onClick={onPickNone}>
            清空
          </button>
        </span>
      </div>
      <ul className="nginx-picklist">
        {mothers.map((m) => (
          <li key={m.id}>
            <label className="nginx-pick">
              <input type="checkbox" checked={picked.has(m.id)} onChange={() => onToggle(m.id)} />
              <span className="nginx-pick-name">{m.name || m.id.slice(0, 8)}</span>
              <span className="nginx-pick-addr">{m.address}</span>
              {m.mother ? <span className="nginx-badge">母卡</span> : null}
              {m.status?.foreignFrom ? (
                <span className="nginx-badge-with-hint">
                  <span className="nginx-badge is-idle">已有</span>
                  <Hint label="已有 Nginx" text={`这台机器已自带 Nginx：${m.status.foreignFrom}。勾选安装会接管它，原有站点全部并入本项目的网站列表，系统服务停止后由本面板启动。`} />
                </span>
              ) : null}
              <StatusBadge mother={m} />
            </label>
          </li>
        ))}
        {mothers.length === 0 ? <li className="nginx-hint">没有卡片</li> : null}
      </ul>
      <CertLibrary certs={certs} acme={acme} onChanged={onCertChanged} onRefresh={onRefresh} />
    </>
  );
}

/* —— 树杈：子网/集群 → 卡片 ——————————————————————————————— */

function TreeView({
  mothers,
  onOpen,
  onInstall,
}: {
  mothers: NginxNode[];
  onOpen: (id: string) => void;
  onInstall: () => void;
}) {
  const groups = useMemo(() => {
    const map = new Map<string, NginxNode[]>();
    for (const m of mothers) {
      const key = m.cluster ? `集群 ${m.cluster}` : subnetOf(m.address);
      const list = map.get(key) ?? [];
      list.push(m);
      map.set(key, list);
    }
    return [...map.entries()].sort((a, b) => a[0].localeCompare(b[0]));
  }, [mothers]);

  if (mothers.length === 0) {
    return (
      <div className="nginx-empty">
        <p className="nginx-hint">没有纳管的卡片</p>
        <button type="button" className="nginx-reload" onClick={onInstall}>
          去安装
        </button>
      </div>
    );
  }

  return (
    <div className="nginx-tree" role="tree" aria-label="已纳管卡片">
      {groups.map(([key, list]) => (
        <div className="nginx-branch" key={key} role="group">
          <div className="nginx-group">
            <span className="nginx-glyph" aria-hidden>
              ▾
            </span>
            <span className="nginx-group-label">{key}</span>
            <span className="nginx-group-count">{list.length}</span>
          </div>
          <div className="nginx-children">
            {list.map((m) => (
              <button
                type="button"
                key={m.id}
                role="treeitem"
                className={`nginx-row ${m.mother ? "kind-mother" : "kind-client"}`}
                onClick={() => onOpen(m.id)}
              >
                <span className="nginx-twist" aria-hidden>
                  ·
                </span>
                <span className="nginx-glyph" aria-hidden>
                  ◈
                </span>
                <span className="nginx-label">
                  {m.name || m.id.slice(0, 8)}
                  <em className="nginx-row-meta">
                    {m.address} · {siteCount(m)} 站点
                  </em>
                </span>
                <StatusBadge mother={m} />
              </button>
            ))}
          </div>
        </div>
      ))}
    </div>
  );
}

/* —— 证书：按根域名申请与部署 ————————————————————— */

/** Best report for one group: a CA-signed certificate wins over the card's own
 *  placeholder, and a row with neither still comes back so its error is shown. */
function groupReport(g: NginxCertGroup, nodes: NginxNode[]): NginxCertReport | null {
  let best: NginxCertReport | null = null;
  let placeholder: NginxCertReport | null = null;
  for (const ref of g.sites) {
    const list = nodes.find((m) => m.id === ref.nodeId)?.status?.certs ?? [];
    const rep = list.find((r) => (r.domains?.[0] || "").toLowerCase() === g.base);
    if (!rep) continue;
    if (!rep.selfSigned && rep.notAfter) {
      // The earliest expiry among trusted certificates is the one that needs
      // attention first.
      if (!best || (rep.notAfter || "") < (best.notAfter || "")) best = rep;
      continue;
    }
    if (!placeholder) placeholder = rep;
  }
  return best ?? placeholder;
}

function CertApply({
  groups,
  nodes,
  acme,
  busy,
  onApply,
  onOpenNode,
}: {
  groups: NginxCertGroup[];
  nodes: NginxNode[];
  acme: NginxAcmePolicy;
  busy: boolean;
  onApply: (g: NginxCertGroup) => void;
  onOpenNode: (id: string) => void;
}) {
  return (
    <>
      <div className="nginx-section-head">
        <span className="nginx-section-title">
          证书
          <Hint
            label="证书申请说明"
            text={
              "每个根域名一张证书，覆盖根域名与泛域名；申请时该根域名下的所有站点自动开 443 与自动证书并下发到所在卡片。" +
              (acme.wildcard ? "当前策略包含泛域名，需要 DNS-01 委派。" : "当前策略只按站点名申请，可在 ACME 打开泛域名。")
            }
          />
        </span>
        {acme.enabled ? null : <span className="nginx-badge is-error">ACME 未启用</span>}
      </div>

      {groups.length === 0 ? <p className="nginx-hint">没有可申请的域名</p> : null}

      <ul className="nginx-cert-groups">
        {groups.map((g) => {
          const rep = groupReport(g, nodes);
          const notAfter = rep?.notAfter;
          const days = notAfter ? Math.round((new Date(notAfter).getTime() - Date.now()) / 86400000) : null;
          const selfSigned = !!rep?.selfSigned;
          const trusted = !!notAfter && !selfSigned;
          const state = trusted ? "is-ok" : selfSigned ? "is-idle" : rep?.error ? "is-error" : "is-idle";
          const label = trusted ? rep?.issuer || "可信" : selfSigned ? "自签" : rep?.error ? "失败" : "未申请";
          return (
            <li className="nginx-cert-group" key={g.base}>
              <div className="nginx-cert-group-row">
                <span className="nginx-cert-group-name">{g.base}</span>
                <span className={`nginx-badge ${state}`}>{label}</span>
                <span className="nginx-row-meta">
                  {trusted ? `${notAfter.slice(0, 10)} 到期 · ${days} 天` : ""}
                </span>
                <button
                  type="button"
                  className="nginx-linkbtn"
                  disabled={busy || !acme.enabled}
                  onClick={() => onApply(g)}
                >
                  申请
                </button>
              </div>
              <div className="nginx-cert-group-row">
                <span className="nginx-cert-group-domains">{g.domains.join(" ")}</span>
              </div>
              {g.cname && g.cnameTarget ? (
                <div className="nginx-cert-group-row">
                  <span className="nginx-cert-cname">
                    <span className="nginx-cert-cname-owner">{g.cname}</span>
                    <CopyButton value={g.cname} />
                    <span className="nginx-cert-cname-kind">CNAME</span>
                    <span className="nginx-cert-cname-owner">{g.cnameTarget}</span>
                    <CopyButton value={g.cnameTarget} />
                  </span>
                </div>
              ) : null}
              {g.sites.map((ref) => (
                <div className="nginx-cert-group-row" key={ref.nodeId + ref.siteId}>
                  <button
                    type="button"
                    className="nginx-cert-group-site"
                    onClick={() => onOpenNode(ref.nodeId)}
                  >
                    {ref.nodeName || ref.nodeId.slice(0, 8)}
                    <em className="nginx-row-meta">{ref.name}</em>
                  </button>
                  <span className="nginx-row-meta">
                    {ref.tls ? "443 已开" : "仅 HTTP"} · {ref.auto ? "自动证书" : "未开自动证书"}
                  </span>
                </div>
              ))}
              {rep?.error ? <p className="nginx-error">{rep.error}</p> : null}
            </li>
          );
        })}
      </ul>
    </>
  );
}

/* —— 单个卡片配置 ———————————————————————————————— */

function ConfigView({
  mother,
  draft,
  certs,
  acme,
  openSite,
  onToggleSite,
  onChange,
  onDeleteImported,
  onCertChanged,
}: {
  mother: NginxNode;
  draft: NginxConfig;
  certs: NginxCert[];
  acme: NginxAcmePolicy;
  openSite: string;
  onToggleSite: (id: string) => void;
  onChange: (next: NginxConfig) => void;
  onDeleteImported: (source: string) => void;
  onCertChanged: () => void;
}) {
  const sites = draft.sites ?? [];
  const reports = mother.status?.certs ?? [];
  // Sites taken over from the machine's own nginx are listed as project sites, so
  // there is one list to look at and one place to delete from. The card's wire
  // status lags one reconcile behind a deletion, so the deleted keys are filtered
  // here too: a row must disappear as soon as it is removed.
  const gone = new Set((draft.importDeleted ?? []).map((k) => k.trim()));
  const inherited = (mother.status?.imported ?? []).filter((f) => !f.source || !gone.has(f.source));

  const patchSite = (id: string, fn: (s: NginxSite) => NginxSite) => {
    onChange({ ...draft, sites: sites.map((s) => (s.id === id ? fn(s) : s)) });
  };

  const addSite = () => {
    // Empty name: the operator types the domain. Reusing the card address would
    // create an IP site nobody asked for.
    const s = newSite("");
    onChange({ ...draft, sites: [...sites, s], enabled: true });
    onToggleSite(s.id);
  };

  return (
    <>
      <div className="nginx-mother-head">
        <div>
          <strong>{mother.name || mother.id.slice(0, 8)}</strong>
          <span className="nginx-row-meta">
            {mother.address} · 端口 {mother.listenPort} · {mother.mother ? "母卡" : "子卡"}
          </span>
        </div>
        <span className="nginx-mother-flags">
          <StatusBadge mother={mother} />
          {!mother.online ? <span className="nginx-badge is-idle">离线</span> : null}
          {mother.status && !mother.status.running && !mother.status.error ? (
            <Hint label="未运行" text="卡片已安装 Nginx，但当前没有运行；保存配置后会尝试启动。" />
          ) : null}
          {!mother.online ? (
            <Hint label="离线" text="卡片离线，保存后会排队等它上线再应用。" />
          ) : null}
        </span>
      </div>
      {mother.status?.error ? <p className="nginx-error">{mother.status.error}</p> : null}
      {mother.status?.siteError ? <p className="nginx-error">{mother.status.siteError}</p> : null}

      {mother.status?.importError ? <p className="nginx-error">{mother.status.importError}</p> : null}

      <div className="nginx-section-head">
        <span className="nginx-section-title">
          网站列表
          <Hint
            label="网站列表"
            text="一个网站对应一个 nginx server 块：站点名称即 server_name，端口、证书、WS、gRPC、HTTP 与路由都挂在它下面。保存时整体下发到该卡片。"
          />
        </span>
        <span className="nginx-section-actions">
          <button type="button" onClick={addSite}>
            ＋ 网站
          </button>
        </span>
      </div>

      {sites.length === 0 && inherited.length === 0 ? <p className="nginx-hint">没有网站</p> : null}

      <ul className="nginx-sites">
        {sites.map((s) => {
          const open = openSite === s.id;
          return (
            <li key={s.id} className={`nginx-site${open ? " is-open" : ""}`}>
              <div className="nginx-site-row">
                <button type="button" className="nginx-site-main" onClick={() => onToggleSite(s.id)}>
                  <span className="nginx-twist" aria-hidden>
                    {open ? "▾" : "▸"}
                  </span>
                  <span className="nginx-site-name">{s.name || "未命名"}</span>
                  <span className="nginx-site-ports">{siteSummary(s)}</span>
                </button>
                <label className="nginx-switch" aria-label="启用该网站">
                  <input
                    type="checkbox"
                    checked={s.enabled}
                    onChange={(e) => patchSite(s.id, (x) => ({ ...x, enabled: e.target.checked }))}
                  />
                </label>
                <button
                  type="button"
                  className="nginx-icon-danger"
                  aria-label="删除网站"
                  onClick={() => onChange({ ...draft, sites: sites.filter((x) => x.id !== s.id) })}
                >
                  ✕
                </button>
              </div>
              {open ? (
                <SiteEditor site={s} certs={certs} acme={acme} reports={reports} patch={(fn) => patchSite(s.id, fn)} />
              ) : null}
            </li>
          );
        })}
        {inherited.map((f) => (
          <li
            key={f.source || f.name}
            className={`nginx-site is-imported${f.rejected ? " is-rejected" : ""}`}
          >
            <div className="nginx-site-row">
              <span className="nginx-imported-name">{f.servers?.join(" ") || f.name}</span>
              <span className="nginx-imported-meta">
                {(f.ports ?? []).map((p) => `${p}${f.tls ? "s" : ""}`).join(" · ") || "无端口"}
                {f.targets?.length ? ` → ${f.targets.join(" · ")}` : ""}
              </span>
              {f.rejected ? (
                <span className="nginx-badge-with-hint">
                  <span className="nginx-badge is-error">未加载</span>
                  <Hint label="未加载原因" text={f.rejected} />
                </span>
              ) : null}
              <button
                type="button"
                className="nginx-icon-danger"
                aria-label="删除网站"
                disabled={!f.source}
                onClick={() => f.source && onDeleteImported(f.source)}
              >
                ✕
              </button>
            </div>
          </li>
        ))}
      </ul>

      <CertLibrary certs={certs} acme={acme} reports={reports} onChanged={onCertChanged} onRefresh={onCertChanged} />
    </>
  );
}

function SiteEditor({
  site,
  certs,
  acme,
  reports,
  patch,
}: {
  site: NginxSite;
  certs: NginxCert[];
  acme: NginxAcmePolicy;
  reports: NginxCertReport[];
  patch: (fn: (s: NginxSite) => NginxSite) => void;
}) {
  const tlsOn = site.listens.some((l) => l.tls);
  const auto = Boolean(site.tls?.auto);
  const primary = (site.name.trim().split(/\s+/)[0] || "").toLowerCase();
  // The certificate is named after the registrable domain, so a site on a
  // subdomain finds its report through the suffix, not by an exact match.
  const report =
    reports.find((r) => {
      const base = (r.domains?.[0] || "").toLowerCase();
      return base !== "" && (base === primary || primary.endsWith("." + base));
    }) ?? reports.find((r) => (r.domains ?? []).some((d) => d.toLowerCase() === primary));

  // Switching to automatic keeps the TLS block but drops the library id: the
  // card issues the certificate itself, so there is nothing to select.
  const setAuto = (on: boolean) =>
    patch((s) => ({
      ...s,
      tls: on ? { certId: "", auto: true, protocols: s.tls?.protocols } : { certId: "", protocols: s.tls?.protocols },
    }));

  return (
    <div className="nginx-site-body">
      <Field label="站点名称" hint="server_name，可写多个空格分隔，如 a.com www.a.com">
        <input
          className="nginx-input"
          value={site.name}
          onChange={(e) => patch((s) => ({ ...s, name: e.target.value }))}
        />
        {badServerName(site.name) ? <span className="nginx-error is-inline">站点名称无效</span> : null}
      </Field>

      <SubHead hint="监听端口；TLS 端口才需要证书，HTTP/2 需要先勾 TLS。">监听端口</SubHead>
      <div className="nginx-listen-list">
        {site.listens.map((l, i) => (
          <div className="nginx-listen" key={i}>
            <input
              className="nginx-input is-port"
              inputMode="numeric"
              value={String(l.port)}
              onChange={(e) => {
                const port = Number(e.target.value.replace(/[^0-9]/g, "")) || 0;
                patch((s) => ({
                  ...s,
                  listens: s.listens.map((x, j) => (j === i ? { ...x, port } : x)),
                }));
              }}
            />
            <label className="nginx-check">
              <input
                type="checkbox"
                checked={Boolean(l.tls)}
                onChange={(e) => {
                  const tls = e.target.checked;
                  patch((s) => ({
                    ...s,
                    listens: s.listens.map((x, j) => (j === i ? { ...x, tls } : x)),
                    // 去掉最后一个 TLS 端口时一并清掉证书，避免生成非法配置
                    tls: tls ? s.tls : undefined,
                  }));
                }}
              />
              TLS
            </label>
            <label className="nginx-check">
              <input
                type="checkbox"
                checked={Boolean(l.http2)}
                disabled={!l.tls}
                onChange={(e) => {
                  const http2 = e.target.checked;
                  patch((s) => ({
                    ...s,
                    listens: s.listens.map((x, j) => (j === i ? { ...x, http2 } : x)),
                  }));
                }}
              />
              HTTP/2
            </label>
            <button
              type="button"
              className="nginx-icon-danger"
              aria-label="删除端口"
              onClick={() =>
                patch((s) => {
                  const listens = s.listens.filter((_, j) => j !== i);
                  return {
                    ...s,
                    listens,
                    tls: listens.some((x) => x.tls) ? s.tls : undefined,
                  };
                })
              }
            >
              ✕
            </button>
          </div>
        ))}
        <button
          type="button"
          className="nginx-linkbtn"
          onClick={() => patch((s) => ({ ...s, listens: [...s.listens, { port: 443, tls: true }] }))}
        >
          ＋ 端口
        </button>
      </div>

      <SubHead hint="只有勾了 TLS 的端口才需要证书；仅 80 端口时这里不出现证书配置。证书全部来自证书库，只读镜像。">
        证书
      </SubHead>
      {tlsOn ? (
        <>
          <Field
            label="自动申请并续期"
            hint={
              acme.enabled
                ? `由所在卡片自行申请并保存证书，到期前 ${acme.renewBeforeDays || 30} 天自动续期，证书库只做镜像。${
                    acme.wildcard ? "证书覆盖根域名与泛域名。" : ""
                  }`
                : "ACME 未启用，自动证书不可用，可在面板顶部打开"
            }
          >
            <Switch checked={auto} disabled={!acme.enabled} onChange={setAuto} />
          </Field>
          {auto ? null : (
            <Field label="证书" hint="来自证书库，只读，保存时随配置下发到卡片">
              <select
                className="nginx-input"
                value={site.tls?.certId ?? ""}
                onChange={(e) =>
                  patch((s) => ({
                    ...s,
                    tls: e.target.value ? { certId: e.target.value, protocols: s.tls?.protocols } : undefined,
                  }))
                }
              >
                <option value="">选择证书…</option>
                {certs.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                    {c.notAfter ? ` ${c.notAfter.slice(0, 10)} 到期` : ""}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {auto && report?.error ? <p className="nginx-error">{report.error}</p> : null}
          {auto && report?.selfSigned ? <p className="nginx-hint">证书 自签</p> : null}
          {auto && report && !report.selfSigned && report.notAfter ? (
            <p className="nginx-hint">
              证书 {report.issuer ? `${report.issuer} ` : ""}
              {report.notAfter.slice(0, 10)} 到期
            </p>
          ) : null}
        </>
      ) : null}
      {tlsOn ? (
        <Field label="TLS 版本" hint="留空默认 TLSv1.2 TLSv1.3">
          <input
            className="nginx-input"
            value={site.tls?.protocols ?? ""}
            placeholder="TLSv1.2 TLSv1.3"
            onChange={(e) =>
              patch((s) => ({
                ...s,
                tls: { certId: s.tls?.certId ?? "", auto: s.tls?.auto, protocols: e.target.value },
              }))
            }
          />
        </Field>
      ) : null}

      <SubHead hint="WebSocket：转发 Upgrade/Connection 头；压缩只透传客户端的扩展协商，nginx 本身不能压缩 ws 载荷。">
        WebSocket
        <Switch
          checked={site.ws.enabled}
          onChange={(v) => patch((s) => ({ ...s, ws: { ...s.ws, enabled: v } }))}
        />
      </SubHead>
      {site.ws.enabled ? (
        <div className="nginx-grid">
          <Field label="压缩" hint="nginx 不能压缩 ws 载荷；on = 透传客户端的扩展协商">
            <select
              className="nginx-input"
              value={site.ws.compression ?? "off"}
              onChange={(e) =>
                patch((s) => ({ ...s, ws: { ...s.ws, compression: e.target.value as "" | "on" | "off" } }))
              }
            >
              <option value="off">off</option>
              <option value="on">on</option>
            </select>
          </Field>
          <Field label="读超时">
            <input
              className="nginx-input"
              placeholder="60s"
              value={site.ws.readTimeout ?? ""}
              onChange={(e) => patch((s) => ({ ...s, ws: { ...s.ws, readTimeout: e.target.value } }))}
            />
          </Field>
          <Field label="写超时">
            <input
              className="nginx-input"
              placeholder="60s"
              value={site.ws.sendTimeout ?? ""}
              onChange={(e) => patch((s) => ({ ...s, ws: { ...s.ws, sendTimeout: e.target.value } }))}
            />
          </Field>
        </div>
      ) : null}

      <SubHead hint="gRPC：生成 grpc_pass 路由并放开 HTTP/2 与长连接；缓冲大小默认 4k。">
        gRPC
        <Switch
          checked={site.grpc.enabled}
          onChange={(v) => patch((s) => ({ ...s, grpc: { ...s.grpc, enabled: v } }))}
        />
      </SubHead>
      {site.grpc.enabled ? (
        <div className="nginx-grid">
          <Field label="读超时">
            <input
              className="nginx-input"
              placeholder="60s"
              value={site.grpc.readTimeout ?? ""}
              onChange={(e) => patch((s) => ({ ...s, grpc: { ...s.grpc, readTimeout: e.target.value } }))}
            />
          </Field>
          <Field label="写超时">
            <input
              className="nginx-input"
              placeholder="60s"
              value={site.grpc.sendTimeout ?? ""}
              onChange={(e) => patch((s) => ({ ...s, grpc: { ...s.grpc, sendTimeout: e.target.value } }))}
            />
          </Field>
          <Field label="连接超时">
            <input
              className="nginx-input"
              placeholder="5s"
              value={site.grpc.connectTimeout ?? ""}
              onChange={(e) => patch((s) => ({ ...s, grpc: { ...s.grpc, connectTimeout: e.target.value } }))}
            />
          </Field>
          <Field label="缓冲大小">
            <input
              className="nginx-input"
              placeholder="4k"
              value={site.grpc.bufferSize ?? ""}
              onChange={(e) => patch((s) => ({ ...s, grpc: { ...s.grpc, bufferSize: e.target.value } }))}
            />
          </Field>
          <label className="nginx-check is-wide">
            <input
              type="checkbox"
              checked={Boolean(site.grpc.socketKeepalive)}
              onChange={(e) =>
                patch((s) => ({ ...s, grpc: { ...s.grpc, socketKeepalive: e.target.checked } }))
              }
            />
            socket keepalive
          </label>
        </div>
      ) : null}

      <SubHead hint="server 级 http 参数：请求体上限、keepalive、发送超时与 proxy 三件套超时；gzip 打开后可填级别与类型。">
        HTTP
      </SubHead>
      <div className="nginx-grid">
        <Field label="最大请求体">
          <input
            className="nginx-input"
            placeholder="32m"
            value={site.http.clientMaxBodySize ?? ""}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, clientMaxBodySize: e.target.value } }))}
          />
        </Field>
        <Field label="keepalive">
          <input
            className="nginx-input"
            placeholder="65s"
            value={site.http.keepaliveTimeout ?? ""}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, keepaliveTimeout: e.target.value } }))}
          />
        </Field>
        <Field label="发送超时">
          <input
            className="nginx-input"
            placeholder="60s"
            value={site.http.sendTimeout ?? ""}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, sendTimeout: e.target.value } }))}
          />
        </Field>
        <Field label="代理连接超时">
          <input
            className="nginx-input"
            placeholder="5s"
            value={site.http.proxyConnectTimeout ?? ""}
            onChange={(e) =>
              patch((s) => ({ ...s, http: { ...s.http, proxyConnectTimeout: e.target.value } }))
            }
          />
        </Field>
        <Field label="代理读超时">
          <input
            className="nginx-input"
            placeholder="60s"
            value={site.http.proxyReadTimeout ?? ""}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, proxyReadTimeout: e.target.value } }))}
          />
        </Field>
        <Field label="代理写超时">
          <input
            className="nginx-input"
            placeholder="60s"
            value={site.http.proxySendTimeout ?? ""}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, proxySendTimeout: e.target.value } }))}
          />
        </Field>
      </div>
      <div className="nginx-checks">
        <label className="nginx-check">
          <input
            type="checkbox"
            checked={Boolean(site.http.gzip)}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, gzip: e.target.checked } }))}
          />
          gzip
        </label>
        <label className="nginx-check">
          <input
            type="checkbox"
            checked={site.http.accessLog !== false}
            onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, accessLog: e.target.checked } }))}
          />
          access log
        </label>
      </div>
      {site.http.gzip ? (
        <div className="nginx-grid">
          <Field label="压缩级别" hint="1–9">
            <input
              className="nginx-input"
              placeholder="5"
              value={site.http.gzipCompLevel ?? ""}
              onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, gzipCompLevel: e.target.value } }))}
            />
          </Field>
          <Field label="压缩类型" hint="空格分隔">
            <input
              className="nginx-input"
              placeholder="text/css application/json"
              value={site.http.gzipTypes ?? ""}
              onChange={(e) => patch((s) => ({ ...s, http: { ...s.http, gzipTypes: e.target.value } }))}
            />
          </Field>
        </div>
      ) : null}

      <SubHead hint="location：path 加类型 proxy 反代、grpc 转发、static 静态目录，再加目标地址或本地根目录，按顺序生成。">
        路由
      </SubHead>
      <div className="nginx-locations">
        {(site.locations ?? []).map((loc, i) => (
          <div className="nginx-location" key={loc.id}>
            <input
              className="nginx-input is-path"
              value={loc.path}
              onChange={(e) =>
                patch((s) => ({
                  ...s,
                  locations: (s.locations ?? []).map((x, j) => (j === i ? { ...x, path: e.target.value } : x)),
                }))
              }
            />
            <select
              className="nginx-input is-kind"
              value={loc.kind}
              onChange={(e) =>
                patch((s) => ({
                  ...s,
                  locations: (s.locations ?? []).map((x, j) =>
                    j === i ? { ...x, kind: e.target.value as "proxy" | "grpc" | "static" } : x,
                  ),
                }))
              }
            >
              <option value="proxy">proxy</option>
              <option value="grpc">grpc</option>
              <option value="static">static</option>
            </select>
            <input
              className="nginx-input"
              placeholder={loc.kind === "static" ? "/var/www/站点" : "127.0.0.1:8080"}
              value={(loc.kind === "static" ? loc.root : loc.target) ?? ""}
              onChange={(e) =>
                patch((s) => ({
                  ...s,
                  locations: (s.locations ?? []).map((x, j) =>
                    j === i
                      ? loc.kind === "static"
                        ? { ...x, root: e.target.value }
                        : { ...x, target: e.target.value }
                      : x,
                  ),
                }))
              }
            />
            <button
              type="button"
              className="nginx-icon-danger"
              aria-label="删除路由"
              onClick={() =>
                patch((s) => ({ ...s, locations: (s.locations ?? []).filter((_, j) => j !== i) }))
              }
            >
              ✕
            </button>
          </div>
        ))}
        <button
          type="button"
          className="nginx-linkbtn"
          onClick={() =>
            patch((s) => ({
              ...s,
              locations: [
                ...(s.locations ?? []),
                { id: "l" + uid(), path: "/", kind: "proxy", target: "127.0.0.1:8080" },
              ],
            }))
          }
        >
          ＋ 路由
        </button>
      </div>
    </div>
  );
}

/* —— 证书库（只读：下载 / 删除）—————————————— */

function CertLibrary({
  certs,
  acme,
  reports = [],
  onChanged,
  onRefresh,
}: {
  certs: NginxCert[];
  acme: NginxAcmePolicy;
  reports?: NginxCertReport[];
  onChanged: () => void;
  onRefresh: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState("");

  async function download(c: NginxCert) {
    setBusy(c.id);
    setErr("");
    try {
      await DownloadNginxCert(c.id, c.name);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy("");
    }
  }

  async function remove(c: NginxCert) {
    setErr("");
    if (!window.confirm(`删除证书「${c.name}」？删除后不会再自动续期。`)) return;
    try {
      await DeleteNginxCert(c.id);
      onChanged();
      onRefresh();
    } catch (e) {
      setErr((e as Error).message);
    }
  }

  const failures = reports.filter((r) => r.error);

  return (
    <section className="nginx-certs">
      <div className="nginx-certs-head">
        <button type="button" className="nginx-certs-toggle" onClick={() => setOpen((v) => !v)}>
          <span>{open ? "▾" : "▸"} 证书库</span>
          <span className="nginx-group-count">{certs.length}</span>
        </button>
        <Hint
          label="证书库说明"
          text={
            "证书由卡片上的内置 ACME 客户端签发和续期，这里只允许下载与删除。" +
            (acme.enabled ? `续期在到期前 ${acme.renewBeforeDays || 30} 天开始。` : "ACME 未启用，在面板顶部打开。")
          }
        />
      </div>
      {open ? (
        <div className="nginx-certs-body">
          {certs.map((c) => {
            const days = c.notAfter ? Math.round((new Date(c.notAfter).getTime() - Date.now()) / 86400000) : null;
            return (
              <div className="nginx-cert-row" key={c.id}>
                <span className="nginx-cert-name">{c.name}</span>
                <span className={`nginx-badge${c.source === "acme" ? " is-ok" : " is-idle"}`}>
                  {c.source === "acme" ? "自动" : "手动"}
                </span>
                <span className="nginx-row-meta">
                  {c.notAfter ? `${c.notAfter.slice(0, 10)} 到期` : "无到期信息"}
                  {days !== null ? ` · ${days} 天` : ""}
                </span>
                <button
                  type="button"
                  className="nginx-linkbtn"
                  aria-label="下载证书 zip：证书链与私钥"
                  title="下载 zip 证书链与私钥"
                  disabled={busy === c.id}
                  onClick={() => void download(c)}
                >
                  {busy === c.id ? "…" : "下载"}
                </button>
                <button
                  type="button"
                  className="nginx-icon-danger"
                  aria-label="删除证书"
                  onClick={() => void remove(c)}
                >
                  ✕
                </button>
              </div>
            );
          })}
          {certs.length === 0 ? <p className="nginx-hint">没有证书</p> : null}
          {failures.map((r) => (
            <p className="nginx-error" key={r.domains.join(",")}>
              {r.domains[0]}: {r.error}
            </p>
          ))}
          {err ? <p className="nginx-error">{err}</p> : null}
        </div>
      ) : null}
    </section>
  );
}

/* —— ACME：全局自动证书策略 ————————————————————————————— */

/**
 * The automatic-certificate policy lives right in the panel instead of its own
 * page: it is one global switch with three fields, so a separate screen would
 * only add clicks. Saved policy is persisted by master and pushed to the cards.
 */
function AcmeSettings({
  acme,
  dns,
  onSaved,
}: {
  acme: NginxAcmePolicy;
  dns?: NginxDNSStatus;
  onSaved: (v: NginxView) => void;
}) {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<NginxAcmePolicy>(acme);
  const [token, setToken] = useState("");
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  // A refresh must not overwrite what is being typed, but it has to land once
  // the operator is not editing anymore. The token never comes back from the
  // server, so it is kept out of the synced draft.
  useEffect(() => {
    if (dirty) return;
    setDraft({
      enabled: acme.enabled,
      email: acme.email,
      directoryUrl: acme.directoryUrl,
      renewBeforeDays: acme.renewBeforeDays,
      challenge: acme.challenge,
      dnsZone: acme.dnsZone,
      dnsProvider: acme.dnsProvider,
      dnsListen: acme.dnsListen,
      dnsNs: acme.dnsNs,
      dnsNsIp: acme.dnsNsIp,
      wildcard: acme.wildcard,
    });
  }, [
    acme.enabled,
    acme.email,
    acme.directoryUrl,
    acme.renewBeforeDays,
    acme.challenge,
    acme.dnsZone,
    acme.dnsProvider,
    acme.dnsListen,
    acme.dnsNs,
    acme.dnsNsIp,
    acme.wildcard,
    dirty,
  ]);

  const dnsOn = (draft.challenge ?? "http") === "dns";
  const local = dnsOn && (draft.dnsProvider ?? "") === "master";

  function edit(patch: Partial<NginxAcmePolicy>) {
    setDraft((d) => ({ ...d, ...patch }));
    setDirty(true);
    setErr("");
  }

  async function save() {
    setBusy(true);
    setErr("");
    try {
      const next = await PutNginxAcme({
        enabled: draft.enabled,
        email: (draft.email ?? "").trim(),
        directoryUrl: (draft.directoryUrl ?? "").trim(),
        renewBeforeDays: Number(draft.renewBeforeDays) || 0,
        challenge: draft.challenge ?? "http",
        dnsZone: (draft.dnsZone ?? "").trim(),
        dnsProvider: local ? "master" : "cloudflare",
        dnsListen: local ? (draft.dnsListen ?? "").trim() : "",
        dnsNs: local ? (draft.dnsNs ?? "").trim() : "",
        dnsNsIp: local ? (draft.dnsNsIp ?? "").trim() : "",
        dnsToken: local ? "" : token.trim(),
        wildcard: dnsOn ? Boolean(draft.wildcard) : false,
      });
      setDirty(false);
      setToken("");
      onSaved(next);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="nginx-certs nginx-acme">
      <div className="nginx-certs-head">
        <button type="button" className="nginx-certs-toggle" onClick={() => setOpen((v) => !v)}>
          <span>{open ? "▾" : "▸"} ACME</span>
          <span className={`nginx-badge${acme.enabled ? " is-ok" : " is-idle"}`}>
            {acme.enabled ? "已启用" : "未启用"}
          </span>
        </button>
        <Hint
          label="ACME 说明"
          text="全局策略，所有卡片按它申请和续期证书。邮箱可留空，目录地址留空走 Let’s Encrypt 默认。"
        />
      </div>
      {open ? (
        <div className="nginx-certs-body nginx-acme-body">
          <div className="nginx-grid">
            <Field label="启用" hint="关闭后站点不能再用自动证书，已签发的证书不再续期。">
              <Switch checked={draft.enabled} onChange={(v) => edit({ enabled: v })} />
            </Field>
            <Field label="提前续期天数" hint="到期前多少天开始续期，可填 1 到 90，留空按 30 处理。">
              <input
                className="nginx-input is-port"
                inputMode="numeric"
                value={draft.renewBeforeDays ? String(draft.renewBeforeDays) : ""}
                onChange={(e) => edit({ renewBeforeDays: Number(e.target.value.replace(/[^0-9]/g, "")) || 0 })}
              />
            </Field>
            <Field label="邮箱" hint="ACME 账户联系邮箱，用于接收到期提醒，可留空。">
              <input
                className="nginx-input"
                value={draft.email ?? ""}
                onChange={(e) => edit({ email: e.target.value })}
              />
            </Field>
            <Field label="目录地址" hint="ACME 目录地址，留空用 Let’s Encrypt，测试可填 staging 地址。">
              <input
                className="nginx-input"
                value={draft.directoryUrl ?? ""}
                onChange={(e) => edit({ directoryUrl: e.target.value })}
              />
            </Field>
            <Field label="验证方式" hint="DNS-01 委派：站点只放一条 CNAME 到委派区，TXT 全写进委派区，站点不用开 80 端口。">
              <select
                className="nginx-input"
                value={draft.challenge ?? "http"}
                onChange={(e) =>
                  edit(
                    e.target.value === "dns"
                      ? { challenge: "dns", wildcard: draft.wildcard ?? true }
                      : { challenge: "http", wildcard: false },
                  )
                }
              >
                <option value="http">HTTP-01</option>
                <option value="dns">DNS-01 委派</option>
              </select>
            </Field>
            <Field
              label="泛域名"
              hint="开启后每张证书覆盖根域名与 *.根域名，同根域名的所有站点共用一张证书；泛域名只能走 DNS-01。"
            >
              <Switch
                checked={Boolean(draft.wildcard) && dnsOn}
                disabled={!dnsOn}
                onChange={(v) => edit({ wildcard: v })}
              />
            </Field>
            {dnsOn ? (
              <>
                <Field
                  label="委派区"
                  hint="TXT 落在「域名.委派区」；站点侧配 _acme-challenge 的 CNAME 指向这条名字。一个委派区可服务任意多个域名。"
                >
                  <input
                    className="nginx-input"
                    value={draft.dnsZone ?? ""}
                    onChange={(e) => edit({ dnsZone: e.target.value })}
                  />
                </Field>
                <Field label="验证服务" hint="本机 DNS 由 master 自己应答委派区的校验记录，不需要第三方账号。">
                  <select
                    className="nginx-input"
                    value={local ? "master" : "cloudflare"}
                    onChange={(e) => edit({ dnsProvider: e.target.value })}
                  >
                    <option value="cloudflare">运营商 API</option>
                    <option value="master">本机 DNS</option>
                  </select>
                </Field>
                {local ? (
                  <>
                    <Field label="监听地址" hint="master 内置 DNS 的监听地址，缺省 :53，需要 UDP 与 TCP 都放行。">
                      <input
                        className="nginx-input"
                        placeholder=":53"
                        value={draft.dnsListen ?? ""}
                        onChange={(e) => edit({ dnsListen: e.target.value })}
                      />
                    </Field>
                    <Field label="NS 名称" hint="委派区在上级域委派给的 NS 名字，需与 master 公网地址对应。">
                      <input
                        className="nginx-input"
                        value={draft.dnsNs ?? ""}
                        onChange={(e) => edit({ dnsNs: e.target.value })}
                      />
                    </Field>
                    <Field label="NS 地址" hint="NS 名称对应的 A 记录地址，即 master 的公网 IP。">
                      <input
                        className="nginx-input"
                        value={draft.dnsNsIp ?? ""}
                        onChange={(e) => edit({ dnsNsIp: e.target.value })}
                      />
                    </Field>
                  </>
                ) : (
                  <Field
                    label="API Token"
                    hint="Cloudflare API Token，权限只需 Zone.DNS 编辑该委派区。留空保存则沿用已存 Token。"
                  >
                    <input
                      className="nginx-input"
                      type="password"
                      autoComplete="off"
                      placeholder={acme.dnsReady ? "已保存" : ""}
                      value={token}
                      onChange={(e) => {
                        setToken(e.target.value);
                        setDirty(true);
                        setErr("");
                      }}
                    />
                  </Field>
                )}
              </>
            ) : null}
          </div>
          {local ? (
            <div className="nginx-dns-status">
              <span className={`nginx-badge${dns?.running ? " is-ok" : " is-idle"}`}>
                {dns?.running ? "运行中" : "未运行"}
              </span>
              <span className="nginx-row-meta">{dns?.listen || "—"}</span>
              <span className="nginx-row-meta">
                {dns?.ns ? `${dns.ns} ${dns.nsIp ?? ""}` : "—"}
              </span>
              <span className="nginx-row-meta">{`记录 ${dns?.records?.length ?? 0}`}</span>
            </div>
          ) : null}
          {local && dns?.error ? <p className="nginx-error">{dns.error}</p> : null}
          <div className="nginx-acme-actions">
            <button type="button" className="nginx-apply" disabled={busy || !dirty} onClick={() => void save()}>
              {busy ? "保存中…" : "保存"}
            </button>
          </div>
          {err ? <p className="nginx-error">{err}</p> : null}
        </div>
      ) : null}
    </section>
  );
}

/* —— 基础件 ————————————————————————————————— */

function StatusBadge({ mother }: { mother: NginxNode }) {
  const st = mother.status;
  if (!mother.nginx) return <span className="nginx-badge">未纳管</span>;
  if (!mother.nginx.enabled) return <span className="nginx-badge">已停用</span>;
  if (!st) return <span className="nginx-badge is-idle">等待回传</span>;
  if (st.error) {
    return (
      <span className="nginx-badge-with-hint">
        <span className="nginx-badge is-error">错误</span>
        <Hint label="Nginx 错误" text={st.error} />
      </span>
    );
  }
  if (st.running) return <span className="nginx-badge is-ok">{st.version ? `v${st.version}` : "运行中"}</span>;
  return <span className="nginx-badge is-idle">未运行</span>;
}

// CopyButton puts one DNS value on the clipboard, so the record can be pasted
// into the DNS console without selecting monospace text by hand.
function CopyButton({ value }: { value: string }) {
  return (
    <button
      type="button"
      className="nginx-cert-copy"
      aria-label={`复制 ${value}`}
      onClick={async () => {
        const ok = await copyText(value);
        showToast(ok ? "已复制" : "复制失败", ok ? "success" : "error", 2000);
      }}
    >
      复制
    </button>
  );
}

function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return (
    <label className="nginx-field">
      <span className="nginx-field-label">
        {label}
        {hint ? <Hint text={hint} /> : null}
      </span>
      {children}
    </label>
  );
}

function SubHead({ children, hint }: { children: ReactNode; hint?: string }) {
  return (
    <div className="nginx-subhead">
      {children}
      {hint ? <Hint text={hint} /> : null}
    </div>
  );
}

function Switch({
  checked,
  onChange,
  disabled,
}: {
  checked: boolean;
  onChange: (v: boolean) => void;
  disabled?: boolean;
}) {
  return (
    <label className="nginx-switch" onClick={(e) => e.stopPropagation()}>
      <input
        type="checkbox"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
      />
    </label>
  );
}
