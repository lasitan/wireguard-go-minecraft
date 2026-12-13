import { useEffect, useState } from "react";
import type { IpConflictMap, Node, PlacedNode } from "../../core/models";
import { patchNode } from "../../app/NodeActions";
import { notify, state } from "../../core/state";
import { hostOf } from "../../utils/hostOf";
import { isOnline } from "../../utils/isOnline";
import { shortName } from "../../utils/shortName";
import { isMother } from "../../topology/MagnetStacks";
import { useAgentDrag } from "./useAgentDrag";

function jitterDelay(id: string): number {
  let h = 0;
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) | 0;
  return Math.abs(h % 2800) / 1000;
}

export function AgentNodes({
  placed,
  conflicts,
}: {
  placed: PlacedNode[];
  conflicts: IpConflictMap;
}) {
  const drag = useAgentDrag();

  return (
    <>
      {placed.map((p, i) => {
        const online = isOnline(p.node);
        const selected = state.selectedId === p.node.id;
        const conflict = conflicts.has(p.node.id);
        const disabled = !!p.node.disabled;
        const delay = jitterDelay(p.node.id);
        const mother = isMother(p.node);
        const attached = state.stacks.parentOf.has(p.node.id);
        const inStack = attached || state.stacks.childrenOf.has(p.node.id) || !!p.node.cluster;
        const standbyId = state.mesh?.standby?.[p.node.id];
        const standbyNode = standbyId ? placed.find((q) => q.node.id === standbyId)?.node : undefined;
        const standbyBy = standbyNode ? shortName(standbyNode) : "";
        const wrapClass = [
          "node-wrap",
          inStack ? "" : "is-jitter",
          selected ? "is-selected" : "",
          conflict ? "is-conflict" : "",
          mother ? "is-mother" : "",
          attached ? "is-attached" : "",
          state.magnetTarget === p.node.id || state.clusterTarget?.id === p.node.id ? "magnet-hot" : "",
          p.node.cluster ? "is-clustered" : "",
        ]
          .filter(Boolean)
          .join(" ");
        const cardClass = [
          "node-card",
          online ? "online" : "offline",
          selected ? "selected" : "",
          conflict && !disabled ? "conflict" : "",
          disabled ? "disabled" : "",
        ]
          .filter(Boolean)
          .join(" ");

        return (
          <g
            key={p.node.id}
            className={wrapClass}
            data-id={p.node.id}
            data-jitter={(i % 5) + 1}
            transform={`translate(${p.x}, ${p.y})`}
            style={{ ["--jitter-delay" as string]: `${delay}s`, cursor: "grab" }}
            onPointerDown={(e) => drag.onPointerDown(e, p.node.id, p.x, p.y)}
            onPointerMove={drag.onPointerMove}
            onPointerUp={drag.onPointerUp}
            onPointerCancel={drag.onPointerUp}
            onContextMenu={(e) => e.preventDefault()}
          >
            <foreignObject x={-78} y={-34} width={156} height={58}>
              <div className={cardClass}>
                {mother ? <span className="mother-badge">母卡 :{p.node.listenPort}</span> : null}
                {p.node.cluster ? (
                  <span
                    className={`cluster-badge${standbyBy ? " down" : ""}`}
                    title={standbyBy ? `离线，转发已由 ${standbyBy} 接管` : "集群成员"}
                  >
                    {standbyBy ? `${standbyBy} 接管` : "集群"}
                  </span>
                ) : null}
                <span className="dot" />
                <div className="node-text">
                  <NodeNameEditor node={p.node} />
                  <div className="node-ip">
                    {hostOf(p.node.address)}
                    {disabled ? (
                      <span className="disabled-tag"> 已停用</span>
                    ) : conflict ? (
                      <span className="conflict-tag"> IP冲突</span>
                    ) : null}
                  </div>
                </div>
              </div>
            </foreignObject>
          </g>
        );
      })}
    </>
  );
}

/** Double-click the card title to rename; drag still owns single-click / move. */
function NodeNameEditor({ node }: { node: Node }) {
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
    );
  }

  return (
    <div
      className="node-name"
      title="双击重命名"
      onDoubleClick={(e) => {
        e.stopPropagation();
        e.preventDefault();
        setDraft(node.name || "");
        setEditing(true);
      }}
    >
      {shortName(node)}
    </div>
  );
}
