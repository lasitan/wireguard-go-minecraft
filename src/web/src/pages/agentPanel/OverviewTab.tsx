import { useEffect, useState } from "react";
import type { Node, NodeStats } from "../../core/models";
import { notify, state } from "../../core/state";
import { patchNode } from "../../app/NodeActions";
import { removeNode } from "../../app/Session";
import { countryFlag } from "../../utils/countryFlag";
import { formatDateTime, formatRelativeTime } from "../../utils/formatRelativeTime";
import { formatRate } from "../../utils/formatRate";
import { isNewerVersion } from "../../utils/compareVersion";
import { isOnline } from "../../utils/isOnline";
import { validateNodeAddress } from "../../utils/validateCidr";
import { dialEndpoint } from "../../utils/dialEndpoint";
import { validateEndpoint, validateListenPort } from "../../utils/validateMagnet";
import { isUpgrading } from "../../app/UpgradeActions";
import { UpgradeButton } from "../upgrade/UpgradeButton";
import { UpgradeStatusText } from "../upgrade/UpgradeStatusText";
import { AnimatedNumber } from "./AnimatedNumber";
import { InlineField } from "./InlineField";
import { Toggle } from "./Toggle";
import { MotherTransportSection } from "./MotherTransportSection";
import { isMother } from "../../topology/MagnetStacks";

export function OverviewTab({
  node,
  stats,
  conflict,
  onError,
}: {
  node: Node;
  stats: NodeStats | null;
  conflict: boolean;
  onError: (msg: string) => void;
}) {
  const [busy, setBusy] = useState(false);
  const online = isOnline(node);
  const status = node.disabled ? "已停用" : conflict ? "IP 冲突" : online ? "在线" : "离线";
  const statusClass = node.disabled ? "muted" : conflict ? "warn" : online ? "ok" : "muted";

  const run = async (fn: () => Promise<void>) => {
    setBusy(true);
    try {
      await fn();
    } catch (e) {
      onError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const lastSeen = stats?.lastSeen || node.lastSeen;
  const geoCode = stats?.geoCountryCode || node.geoCountryCode;
  const geoName = stats?.geoCountry || node.geoCountry;
  const v4 = stats?.publicV4 || node.publicV4;
  const v6 = stats?.publicV6 || node.publicV6;

  return (
    <>
      <div className="ov-row">
        <span className="ov-label">状态</span>
        <b className={`status-text ${statusClass}`}>{status}</b>
      </div>
      <div className="ov-row">
        <span className="ov-label">启用</span>
        <div className="ov-inline">
          <Toggle
            label="启用节点"
            checked={!node.disabled}
            disabled={busy}
            onChange={(next) => void run(() => patchNode(node.id, { enabled: next }))}
          />
        </div>
      </div>
      <InlineField
        label="名称"
        value={node.name || ""}
        display={<b>{node.name || "未命名"}</b>}
        placeholder="节点名称"
        busy={busy}
        validate={(draft) => (draft.trim().length > 64 ? "名称最长 64 字符" : "")}
        onSave={(draft) => run(() => patchNode(node.id, { name: draft }))}
      />
      <AddressEditor node={node} busy={busy} run={run} />
      <InlineField
        label="监听端口"
        value={node.listenPort ? String(node.listenPort) : ""}
        display={node.listenPort ? <b>{node.listenPort}</b> : <b className="muted">未设置</b>}
        placeholder="端口"
        busy={busy}
        validate={validateListenPort}
        onSave={(draft) => run(() => patchNode(node.id, { listenPort: draft ? Number(draft) : 0 }))}
      />
      <InlineField
        label="连接地址"
        value={node.endpoint || ""}
        display={<b className={dialEndpoint(node) ? "" : "muted"}>{dialEndpoint(node) || "—"}</b>}
        placeholder="host 或 host:端口"
        busy={busy}
        validate={validateEndpoint}
        onSave={(draft) => run(() => patchNode(node.id, { endpoint: draft }))}
      />
      {isMother(node) ? <MotherTransportSection node={node} busy={busy} run={run} /> : null}

      <div className="speed-grid">
        <div className="speed-card up">
          <span className="speed-label">↑ 上行</span>
          <b>
            <AnimatedNumber value={stats?.txRate ?? 0} format={formatRate} />
          </b>
        </div>
        <div className="speed-card down">
          <span className="speed-label">↓ 下行</span>
          <b>
            <AnimatedNumber value={stats?.rxRate ?? 0} format={formatRate} />
          </b>
        </div>
      </div>

      <div className="ov-row">
        <span className="ov-label">最后活跃</span>
        <div>
          <b>{formatRelativeTime(lastSeen)}</b>
          <div className="tiny muted">{formatDateTime(lastSeen)}</div>
        </div>
      </div>
      <div className="ov-row">
        <span className="ov-label">边缘位置</span>
        <div>
          {geoCode ? (
            <b className="geo">
              {countryFlag(geoCode) ? (
                <span className="geo-flag" aria-hidden>
                  {countryFlag(geoCode)}
                </span>
              ) : null}
              {geoName || geoCode}
              <span className="geo-code">{geoCode}</span>
            </b>
          ) : (
            <b className="muted">未知</b>
          )}
          <div className="tiny muted">IPv4 {v4 || "—"}</div>
          <div className="tiny muted">IPv6 {v6 || "—"}</div>
        </div>
      </div>
      <div className="ov-row">
        <span className="ov-label">控制链路</span>
        <div>
          <b>
            {stats?.link === "grpc"
              ? "gRPC 长连接"
              : stats?.link === "ws"
                ? "WebSocket 长连接"
                : stats?.link === "http"
                  ? "HTTP 轮询"
                  : "未连接"}
          </b>
          {stats?.connectedAt ? <div className="tiny muted">连接于 {formatDateTime(stats.connectedAt)}</div> : null}
        </div>
      </div>
      <AgentVersionRow nodeId={node.id} stats={stats} />
      <div className="ov-row">
        <span className="ov-label">UUID</span>
        <code className="tiny">{node.id}</code>
      </div>
      <div className="ov-row">
        <span className="ov-label">Token</span>
        <code className="tiny">{node.token || ""}</code>
      </div>
      {conflict && !node.disabled ? <p className="warn-note">IP 冲突</p> : null}
      <button
        type="button"
        className="danger"
        onClick={() => {
          removeNode(node.id).catch((e) => {
            state.err = e.message;
            notify();
          });
        }}
      >
        删除节点
      </button>
    </>
  );
}

function AgentVersionRow({ nodeId, stats }: { nodeId: string; stats: NodeStats | null }) {
  const latest = state.version?.latest;
  const ver = stats?.agentVersion;
  const connected = stats?.link === "grpc" || stats?.link === "ws" || stats?.link === "http";
  const outdated = connected && (!ver || isNewerVersion(latest, ver));
  const upgrade = state.upgrades[nodeId];
  return (
    <div className="ov-row">
      <span className="ov-label">版本</span>
      <div>
        <div className="ov-inline">
          <b className={connected ? "" : "muted"}>{ver ? `v${ver}` : connected ? "旧版本" : "—"}</b>
          <span className={`ver-tag${outdated ? " show" : ""}`}>可升级{latest ? ` → v${latest}` : ""}</span>
          {(outdated && (stats?.link === "grpc" || stats?.link === "ws")) || isUpgrading(nodeId) ? (
            <UpgradeButton
              label="升级"
              req={{ nodeIds: [nodeId] }}
              keys={[nodeId]}
              knownVersions={{ [nodeId]: ver || "" }}
              ghost
            />
          ) : null}
        </div>
        <UpgradeStatusText status={upgrade} />
      </div>
    </div>
  );
}

function AddressEditor({
  node,
  busy,
  run,
}: {
  node: Node;
  busy: boolean;
  run: (fn: () => Promise<void>) => Promise<void>;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(node.address);
  const err = editing ? validateNodeAddress(draft) : "";

  useEffect(() => {
    setEditing(false);
    setDraft(node.address);
  }, [node.id, node.address]);

  const save = () => {
    if (err) return;
    if (draft.trim() === node.address) {
      setEditing(false);
      return;
    }
    void run(async () => {
      await patchNode(node.id, { address: draft.trim() });
      setEditing(false);
    });
  };

  return (
    <div className="ov-row">
      <span className="ov-label">VPN 地址</span>
      <div className={`inline-edit${editing ? " editing" : ""}`}>
        {editing ? (
          <>
            <input
              autoFocus
              value={draft}
              aria-invalid={!!err}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") save();
                if (e.key === "Escape") {
                  setEditing(false);
                  setDraft(node.address);
                }
              }}
            />
            <div className="inline-actions">
              <button type="button" className="mini" disabled={busy || !!err} onClick={save}>
                保存
              </button>
              <button
                type="button"
                className="mini ghost"
                onClick={() => {
                  setEditing(false);
                  setDraft(node.address);
                }}
              >
                取消
              </button>
            </div>
            <div className={`field-err${err ? " show" : ""}`}>{err || " "}</div>
          </>
        ) : (
          <button type="button" className="inline-value" onClick={() => setEditing(true)} title="点击编辑">
            <b>{node.address || "—"}</b>
            <span className="edit-hint">编辑</span>
          </button>
        )}
      </div>
    </div>
  );
}
