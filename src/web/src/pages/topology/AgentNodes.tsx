import { useEffect, useState } from "react";
import type { IpConflictMap, Node, PlacedNode } from "../../core/models";
import { patchNode } from "../../app/NodeActions";
import { notify, state } from "../../core/state";
import { hostOf } from "../../utils/hostOf";
import { isOnline } from "../../utils/isOnline";
import { shortName } from "../../utils/shortName";
import { isMother } from "../../topology/MagnetStacks";
import { useAgentDrag } from "./useAgentDrag";

/** Card box in SVG user units; keep in sync with MagnetLayout constants. */
const CARD_W = 156;
const CARD_H = 58;
const CARD_TOP = -34;
const CARD_LEFT = -CARD_W / 2;

function jitterDelay(id: string): number {
  let h = 0;
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) | 0;
  return Math.abs(h % 2800) / 1000;
}

/** SVG text has no ellipsis, so trim here — CJK and ASCII differ in width. */
function fitText(s: string, max: number): string {
  if (s.length <= max) return s;
  return `${s.slice(0, Math.max(1, max - 1))}…`;
}

export function AgentNodes({ placed, conflicts }: { placed: PlacedNode[]; conflicts: IpConflictMap }) {
  const drag = useAgentDrag();

  return (
    <>
      {placed.map((p, i) => {
        const standbyId = state.mesh?.standby?.[p.node.id];
        const standbyNode = standbyId ? placed.find((q) => q.node.id === standbyId)?.node : undefined;
        return (
          <AgentCard
            key={p.node.id}
            p={p}
            index={i}
            conflict={conflicts.has(p.node.id)}
            drag={drag}
            standbyBy={standbyNode ? shortName(standbyNode) : ""}
          />
        );
      })}
    </>
  );
}

function AgentCard({
  p,
  index,
  conflict,
  drag,
  standbyBy,
}: {
  p: PlacedNode;
  index: number;
  conflict: boolean;
  drag: ReturnType<typeof useAgentDrag>;
  standbyBy: string;
}) {
  const online = isOnline(p.node);
  const selected = state.selectedId === p.node.id;
  const disabled = !!p.node.disabled;
  const mother = isMother(p.node);
  const attached = state.stacks.parentOf.has(p.node.id);
  const inStack = attached || state.stacks.childrenOf.has(p.node.id) || !!p.node.cluster;
  const hot = state.magnetTarget === p.node.id || state.clusterTarget?.id === p.node.id;

  const wrapClass = [
    "node-wrap",
    inStack ? "" : "is-jitter",
    selected ? "is-selected" : "",
    conflict ? "is-conflict" : "",
    online ? "is-online" : "is-offline",
    disabled ? "is-disabled" : "",
    mother ? "is-mother" : "",
    attached ? "is-attached" : "",
    hot ? "magnet-hot" : "",
    p.node.cluster ? "is-clustered" : "",
  ]
    .filter(Boolean)
    .join(" ");

  const name = fitText(shortName(p.node), mother || p.node.cluster ? 11 : 15);
  const ip = fitText(hostOf(p.node.address), 20);
  const meta = disabled ? "已停用" : conflict ? "IP 冲突" : "";
  const badge = mother
    ? `母卡 :${p.node.listenPort}`
    : p.node.cluster
      ? standbyBy
        ? `${standbyBy} 接管`
        : "集群"
      : "";

  return (
    <g
      className={wrapClass}
      data-id={p.node.id}
      data-jitter={(index % 5) + 1}
      transform={`translate(${p.x}, ${p.y})`}
      style={{ ["--jitter-delay" as string]: `${jitterDelay(p.node.id)}s`, cursor: "grab" }}
      onPointerDown={(e) => drag.onPointerDown(e, p.node.id, p.x, p.y)}
      onPointerMove={drag.onPointerMove}
      onPointerUp={drag.onPointerUp}
      onPointerCancel={drag.onPointerUp}
      onContextMenu={(e) => e.preventDefault()}
    >
      {selected ? (
        <rect
          className="node-card-ring"
          x={CARD_LEFT - 6}
          y={CARD_TOP - 6}
          width={CARD_W + 12}
          height={CARD_H + 12}
          rx={16}
        />
      ) : null}
      <rect
        className="node-card-bg"
        x={CARD_LEFT}
        y={CARD_TOP}
        width={CARD_W}
        height={CARD_H}
        rx={10}
      />
      <circle className="node-card-dot" cx={CARD_LEFT + 20} cy={CARD_TOP + 22} r={4} />
      <NodeNameEditor node={p.node} name={name} />
      <text className="node-card-meta" x={CARD_LEFT + 32} y={CARD_TOP + 38}>
        {ip}
      </text>
      {meta ? (
        <text className="node-card-tag" x={CARD_LEFT + 32} y={CARD_TOP + 50}>
          {meta}
        </text>
      ) : null}
      {badge ? (
        <text className="node-card-badge" x={CARD_W / 2 - 10} y={CARD_TOP + 50} textAnchor="end">
          {badge}
        </text>
      ) : null}
    </g>
  );
}

/** Double-click the title to rename; the input is the only transient foreignObject. */
function NodeNameEditor({ node, name }: { node: Node; name: string }) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(node.name || "");

  useEffect(() => {
    setEditing(false);
    setDraft(node.name || "");
  }, [node.id, node.name]);

  const commit = () => {
    const next = draft.trim().slice(0, 64);
    setEditing(false);
    if (next === (node.name || "").trim()) return;
    void patchNode(node.id, { name: next }).catch((e: Error) => {
      state.err = e.message;
      notify();
    });
  };

  if (editing) {
    return (
      <foreignObject x={CARD_LEFT + 28} y={CARD_TOP + 8} width={CARD_W - 40} height={22}>
        <input
          className="node-name-input"
          autoFocus
          value={draft}
          maxLength={64}
          aria-label="节点名称"
          onPointerDown={(e) => e.stopPropagation()}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            e.stopPropagation();
            if (e.key === "Enter") commit();
            if (e.key === "Escape") {
              setDraft(node.name || "");
              setEditing(false);
            }
          }}
          onBlur={commit}
        />
      </foreignObject>
    );
  }

  return (
    <text
      className="node-card-name"
      x={CARD_LEFT + 32}
      y={CARD_TOP + 22}
      onDoubleClick={(e) => {
        e.stopPropagation();
        e.preventDefault();
        setDraft(node.name || "");
        setEditing(true);
      }}
    >
      {name}
    </text>
  );
}
