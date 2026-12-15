import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { ReactNode } from "react";
import {
  DeleteNginxCert,
  DeleteNginxNode,
  GetNginx,
  PostNginxCert,
  PutNginxNode,
} from "../../api/nginx";
import type {
  NginxCert,
  NginxConfig,
  NginxGRPC,
  NginxHTTP,
  NginxNode,
  NginxSite,
  NginxView,
  NginxWS,
} from "../../core/models";
import "./nginxTreePanel.css";

/**
 * Nginx drill-down: mothers → managed mothers (tree) → one mother's spec.
 *
 * Ordering rule from the product spec: the mother list comes first. Once at
 * least one mother is managed, the tree of managed mothers is what you land on,
 * and a single mother opens the config editor (sites are the main branch).
 */

type Mode = "install" | "tree" | "config";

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

function defaultConfig(m: NginxNode): NginxConfig {
  return { enabled: true, sites: [newSite(m.name || m.address)] };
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
  const managed = useMemo(() => mothers.filter(isManaged), [mothers]);
  const active = useMemo(() => mothers.find((m) => m.id === activeId), [mothers, activeId]);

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

  async function installPicked() {
    const targets = mothers.filter((m) => picked.has(m.id));
    if (targets.length === 0) return;
    setBusy(true);
    setErr("");
    try {
      for (const m of targets) {
        const cfg = m.nginx ? { ...m.nginx, enabled: true } : defaultConfig(m);
        const next = await PutNginxNode(m.id, cfg);
        setView(next);
      }
      setNote("已下发，母卡安装完成后会在这里显示版本");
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
    setBusy(true);
    setErr("");
    try {
      const next = await PutNginxNode(active.id, { ...draft, enabled: false });
      setView(next);
      setNote("已停用：母卡会停止 Nginx 并移走生成的配置");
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

  const togglePick = (id: string) => {
    setPicked((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  return (
    <aside className="nginx-panel" aria-label="Nginx">
      <div className="nginx-panel-head">
        <div>
          <div className="nginx-panel-kicker">反向代理 · 母卡</div>
          <h2>Nginx</h2>
        </div>
        <div className="nginx-head-actions">
          <button type="button" className="icon-btn" title="刷新" onClick={() => void load()}>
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
          母卡 ({managed.length})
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

        {mode === "install" ? (
          <InstallView
            mothers={mothers}
            certs={certs}
            picked={picked}
            onToggle={togglePick}
            onPickAll={() => setPicked(new Set(mothers.filter((m) => !isManaged(m)).map((m) => m.id)))}
            onPickNone={() => setPicked(new Set())}
            onCertChanged={() => void load()}
            onRefresh={() => void load()}
          />
        ) : null}

        {mode === "tree" ? (
          <TreeView mothers={managed} onOpen={openMother} onInstall={() => setMode("install")} />
        ) : null}

        {mode === "config" && draft && active ? (
          <ConfigView
            mother={active}
            draft={draft}
            certs={certs}
            openSite={openSite}
            onToggleSite={(id) => setOpenSite((cur) => (cur === id ? "" : id))}
            onChange={setDraft}
            onCertChanged={() => void load()}
          />
        ) : null}
      </div>

      <div className="nginx-panel-foot">
        {mode === "install" ? (
          <>
            <button type="button" className="nginx-apply" disabled={busy || picked.size === 0} onClick={() => void installPicked()}>
              {busy ? "下发中…" : `安装 Nginx（${picked.size}）`}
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
        {mode === "config" ? (
          <>
            <button type="button" className="nginx-apply" disabled={busy} onClick={() => void saveDraft()}>
              {busy ? "保存中…" : "保存并下发"}
            </button>
            <button type="button" className="nginx-reload" disabled={busy} onClick={() => void stopManaged()}>
              停用
            </button>
            <button type="button" className="nginx-danger" disabled={busy} title="清空站点并停用" onClick={() => void forget()}>
              移除
            </button>
          </>
        ) : null}
      </div>
    </aside>
  );
}

/* —— 安装：母卡列表 + 证书库 ————————————————————————————— */

function InstallView({
  mothers,
  certs,
  picked,
  onToggle,
  onPickAll,
  onPickNone,
  onCertChanged,
  onRefresh,
}: {
  mothers: NginxNode[];
  certs: NginxCert[];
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
        <span>母卡</span>
        <span className="nginx-section-actions">
          <button type="button" onClick={onPickAll}>
            全选未装
          </button>
          <button type="button" onClick={onPickNone}>
            清空
          </button>
        </span>
      </div>
      <p className="nginx-hint">
        勾选后由母卡自行安装 Nginx 并纳入纳管；未勾选的母卡保持原样，不会安装任何东西。
      </p>
      <ul className="nginx-picklist">
        {mothers.map((m) => (
          <li key={m.id}>
            <label className="nginx-pick">
              <input
                type="checkbox"
                checked={picked.has(m.id)}
                onChange={() => onToggle(m.id)}
                disabled={isManaged(m)}
              />
              <span className="nginx-pick-name">{m.name || m.id.slice(0, 8)}</span>
              <span className="nginx-pick-addr">{m.address}</span>
              <StatusBadge mother={m} />
            </label>
          </li>
        ))}
        {mothers.length === 0 ? <li className="nginx-hint">还没有母卡（需要 listenPort &gt; 0 的节点）。</li> : null}
      </ul>
      <CertLibrary certs={certs} onChanged={onCertChanged} onRefresh={onRefresh} />
    </>
  );
}

/* —— 树杈：子网 → 母卡 ——————————————————————————————— */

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
        <p className="nginx-hint">还没有母卡安装 Nginx。</p>
        <button type="button" className="nginx-reload" onClick={onInstall}>
          去安装
        </button>
      </div>
    );
  }

  return (
    <div className="nginx-tree" role="tree" aria-label="已纳管母卡">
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
                className="nginx-row kind-mother"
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
                    {m.address} · {m.nginx?.sites?.length ?? 0} 站点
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

/* —— 单个母卡配置 ———————————————————————————————— */

function ConfigView({
  mother,
  draft,
  certs,
  openSite,
  onToggleSite,
  onChange,
  onCertChanged,
}: {
  mother: NginxNode;
  draft: NginxConfig;
  certs: NginxCert[];
  openSite: string;
  onToggleSite: (id: string) => void;
  onChange: (next: NginxConfig) => void;
  onCertChanged: () => void;
}) {
  const sites = draft.sites ?? [];

  const patchSite = (id: string, fn: (s: NginxSite) => NginxSite) => {
    onChange({ ...draft, sites: sites.map((s) => (s.id === id ? fn(s) : s)) });
  };

  const addSite = () => {
    const s = newSite(mother.name || mother.address);
    onChange({ ...draft, sites: [...sites, s], enabled: true });
    onToggleSite(s.id);
  };

  return (
    <>
      <div className="nginx-mother-head">
        <div>
          <strong>{mother.name || mother.id.slice(0, 8)}</strong>
          <span className="nginx-row-meta">
            {mother.address} · 端口 {mother.listenPort}
          </span>
        </div>
        <StatusBadge mother={mother} />
      </div>
      {mother.status?.error ? <p className="nginx-error">{mother.status.error}</p> : null}
      {mother.status && !mother.status.running && !mother.status.error ? (
        <p className="nginx-hint">母卡已安装 Nginx，但当前没有运行（保存配置后会尝试启动）。</p>
      ) : null}
      {!mother.online ? <p className="nginx-hint">母卡离线，保存后会排队等它上线再应用。</p> : null}

      <div className="nginx-section-head">
        <span>网站列表</span>
        <span className="nginx-section-actions">
          <button type="button" onClick={addSite}>
            ＋ 网站
          </button>
        </span>
      </div>

      {sites.length === 0 ? <p className="nginx-hint">还没有网站，先添加一个 server。</p> : null}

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
                  <span className="nginx-site-name">{s.name || "（未命名）"}</span>
                  <span className="nginx-site-ports">{siteSummary(s)}</span>
                </button>
                <label className="nginx-switch" title="启用该网站">
                  <input
                    type="checkbox"
                    checked={s.enabled}
                    onChange={(e) => patchSite(s.id, (x) => ({ ...x, enabled: e.target.checked }))}
                  />
                </label>
                <button
                  type="button"
                  className="nginx-icon-danger"
                  title="删除网站"
                  onClick={() => onChange({ ...draft, sites: sites.filter((x) => x.id !== s.id) })}
                >
                  ✕
                </button>
              </div>
              {open ? <SiteEditor site={s} certs={certs} patch={(fn) => patchSite(s.id, fn)} /> : null}
            </li>
          );
        })}
      </ul>

      <CertLibrary certs={certs} onChanged={onCertChanged} onRefresh={onCertChanged} />
    </>
  );
}

function SiteEditor({
  site,
  certs,
  patch,
}: {
  site: NginxSite;
  certs: NginxCert[];
  patch: (fn: (s: NginxSite) => NginxSite) => void;
}) {
  const tlsOn = site.listens.some((l) => l.tls);

  return (
    <div className="nginx-site-body">
      <Field label="站点名称" hint="server_name，可写多个空格分隔，如 a.com www.a.com">
        <input
          className="nginx-input"
          value={site.name}
          onChange={(e) => patch((s) => ({ ...s, name: e.target.value }))}
        />
      </Field>

      <SubHead>监听端口</SubHead>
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
              title="删除端口"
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

      <SubHead>证书</SubHead>
      {tlsOn ? (
        <Field label="证书" hint="来自 Master 证书库，保存时随配置下发到母卡">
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
                {c.notAfter ? `（${c.notAfter.slice(0, 10)} 到期）` : ""}
              </option>
            ))}
          </select>
        </Field>
      ) : (
        <p className="nginx-hint">仅 80 端口时不配置证书（先给某个端口勾上 TLS）。</p>
      )}
      {tlsOn ? (
        <Field label="TLS 版本" hint="留空默认 TLSv1.2 TLSv1.3">
          <input
            className="nginx-input"
            value={site.tls?.protocols ?? ""}
            placeholder="TLSv1.2 TLSv1.3"
            onChange={(e) =>
              patch((s) => ({
                ...s,
                tls: { certId: s.tls?.certId ?? "", protocols: e.target.value },
              }))
            }
          />
        </Field>
      ) : null}

      <SubHead>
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

      <SubHead>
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

      <SubHead>HTTP</SubHead>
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

      <SubHead>路由（location）</SubHead>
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
              title="删除路由"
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

/* —— 证书库 ————————————————————————————————— */

function CertLibrary({
  certs,
  onChanged,
  onRefresh,
}: {
  certs: NginxCert[];
  onChanged: () => void;
  onRefresh: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [certPem, setCertPem] = useState("");
  const [keyPem, setKeyPem] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);

  async function add() {
    setBusy(true);
    setErr("");
    try {
      await PostNginxCert(name, certPem, keyPem);
      setCertPem("");
      setKeyPem("");
      onChanged();
      onRefresh();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function remove(id: string) {
    setErr("");
    try {
      await DeleteNginxCert(id);
      onChanged();
      onRefresh();
    } catch (e) {
      setErr((e as Error).message);
    }
  }

  return (
    <section className="nginx-certs">
      <button type="button" className="nginx-certs-toggle" onClick={() => setOpen((v) => !v)}>
        <span>{open ? "▾" : "▸"} 证书库</span>
        <span className="nginx-group-count">{certs.length}</span>
      </button>
      {open ? (
        <div className="nginx-certs-body">
          {certs.map((c) => (
            <div className="nginx-cert-row" key={c.id}>
              <span className="nginx-cert-name">{c.name}</span>
              <span className="nginx-row-meta">{c.notAfter ? `${c.notAfter.slice(0, 10)} 到期` : ""}</span>
              <button type="button" className="nginx-icon-danger" title="删除证书" onClick={() => void remove(c.id)}>
                ✕
              </button>
            </div>
          ))}
          {certs.length === 0 ? <p className="nginx-hint">还没有证书。</p> : null}
          <textarea
            className="nginx-input nginx-textarea"
            placeholder="证书名称（可留空取 CN）"
            rows={1}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <textarea
            className="nginx-input nginx-textarea"
            placeholder="-----BEGIN CERTIFICATE-----"
            rows={3}
            value={certPem}
            onChange={(e) => setCertPem(e.target.value)}
          />
          <textarea
            className="nginx-input nginx-textarea"
            placeholder="-----BEGIN PRIVATE KEY-----"
            rows={3}
            value={keyPem}
            onChange={(e) => setKeyPem(e.target.value)}
          />
          {err ? <p className="nginx-error">{err}</p> : null}
          <button
            type="button"
            className="nginx-reload"
            disabled={busy || !certPem || !keyPem}
            onClick={() => void add()}
          >
            {busy ? "校验中…" : "添加证书"}
          </button>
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
      <span className="nginx-badge is-error" title={st.error}>
        错误
      </span>
    );
  }
  if (st.running) return <span className="nginx-badge is-ok">{st.version ? `v${st.version}` : "运行中"}</span>;
  return <span className="nginx-badge is-idle">未运行</span>;
}

function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return (
    <label className="nginx-field">
      <span className="nginx-field-label">{label}</span>
      {children}
      {hint ? <span className="nginx-field-hint">{hint}</span> : null}
    </label>
  );
}

function SubHead({ children }: { children: ReactNode }) {
  return <div className="nginx-subhead">{children}</div>;
}

function Switch({ checked, onChange }: { checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <label className="nginx-switch" onClick={(e) => e.stopPropagation()}>
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
    </label>
  );
}
