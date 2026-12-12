import { useEffect, useState } from "react";
import type { Mesh, PlacedNode } from "../../core/models";
import { notify } from "../../core/state";
import { getSubnetLabel, setSubnetLabel } from "../../topology/SubnetLabelStore";
import { subnetZones, type SubnetZone } from "../../topology/SubnetGroups";
import { useSubnetZoneDrag } from "./useSubnetZoneDrag";

export function SubnetZones({ mesh, placed }: { mesh: Mesh; placed: PlacedNode[] }) {
  const zones = subnetZones(mesh, placed);
  const drag = useSubnetZoneDrag();
  if (!zones) return null;
  return (
    <g className="subnet-zones">
      {zones.map((z) => (
        <SubnetZoneItem key={z.prefix} zone={z} drag={drag} />
      ))}
    </g>
  );
}

function SubnetZoneItem({
  zone,
  drag,
}: {
  zone: SubnetZone;
  drag: ReturnType<typeof useSubnetZoneDrag>;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const label = getSubnetLabel(zone.prefix);
  const w = zone.maxX - zone.minX;
  const h = zone.maxY - zone.minY;
  const labelW = Math.min(220, Math.max(120, w - 16));

  useEffect(() => {
    if (!editing) setDraft(label);
  }, [label, editing]);

  const commit = () => {
    setSubnetLabel(zone.prefix, draft);
    setEditing(false);
    notify();
  };

  return (
    <g
      className="subnet-zone"
      data-prefix={zone.prefix}
      style={{ cursor: "grab" }}
      onPointerDown={(e) => drag.onPointerDown(e, zone)}
      onPointerMove={drag.onPointerMove}
      onPointerUp={drag.onPointerUp}
      onPointerCancel={drag.onPointerUp}
      onContextMenu={(e) => e.preventDefault()}
    >
      <rect x={zone.minX} y={zone.minY} width={w} height={h} rx={16} />
      <foreignObject x={zone.minX + 8} y={zone.minY + 6} width={labelW} height={editing ? 36 : 28}>
        <div
          className={`subnet-zone-label-box${editing ? " editing" : ""}`}
          onPointerDown={editing ? (e) => e.stopPropagation() : undefined}
        >
          {editing ? (
            <input
              className="subnet-zone-input"
              autoFocus
              value={draft}
              placeholder={zone.prefix}
              maxLength={64}
              aria-label="网络组名称"
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                e.stopPropagation();
                if (e.key === "Enter") commit();
                if (e.key === "Escape") {
                  setDraft(label);
                  setEditing(false);
                }
              }}
              onBlur={commit}
            />
          ) : (
            <button
              type="button"
              className="subnet-zone-label-hit"
              title="拖动整组 · 双击重命名"
              onDoubleClick={(e) => {
                e.stopPropagation();
                e.preventDefault();
                setDraft(label);
                setEditing(true);
              }}
            >
              <span className="subnet-zone-name">{label || zone.prefix}</span>
              {label ? <span className="subnet-zone-prefix">{zone.prefix}</span> : null}
            </button>
          )}
        </div>
      </foreignObject>
    </g>
  );
}
