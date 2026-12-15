import { useEffect, useState } from "react";
import type { Mesh, PlacedNode } from "../../core/models";
import { notify } from "../../core/state";
import { getSubnetLabel, setSubnetLabel } from "../../topology/SubnetLabelStore";
import { getZoneRect, resetZoneRect } from "../../topology/ZoneLayoutStore";
import { subnetZones, type SubnetZone } from "../../topology/SubnetGroups";
import { useSubnetZoneDrag } from "./useSubnetZoneDrag";
import { useSubnetZoneResize, type ZoneEdge } from "./useSubnetZoneResize";

const BAR_H = 28;
const BAR_INSET = 10;
const HANDLE_EDGE = 8;
const HANDLE_CORNER = 14;
const ZONE_RADIUS = 14;

const EDGES: ZoneEdge[] = ["n", "s", "e", "w", "ne", "nw", "se", "sw"];

type Box = { minX: number; minY: number; maxX: number; maxY: number };

function handleBox(edge: ZoneEdge, b: Box): Box {
  const { minX, minY, maxX, maxY } = b;
  const halfE = HANDLE_EDGE / 2;
  const halfC = HANDLE_CORNER / 2;
  switch (edge) {
    case "n":
      return { minX: minX + HANDLE_CORNER, minY: minY - halfE, maxX: maxX - HANDLE_CORNER, maxY: minY + halfE };
    case "s":
      return { minX: minX + HANDLE_CORNER, minY: maxY - halfE, maxX: maxX - HANDLE_CORNER, maxY: maxY + halfE };
    case "w":
      return { minX: minX - halfE, minY: minY + HANDLE_CORNER, maxX: minX + halfE, maxY: maxY - HANDLE_CORNER };
    case "e":
      return { minX: maxX - halfE, minY: minY + HANDLE_CORNER, maxX: maxX + halfE, maxY: maxY - HANDLE_CORNER };
    case "nw":
      return { minX: minX - halfC, minY: minY - halfC, maxX: minX + halfC, maxY: minY + halfC };
    case "ne":
      return { minX: maxX - halfC, minY: minY - halfC, maxX: maxX + halfC, maxY: minY + halfC };
    case "sw":
      return { minX: minX - halfC, minY: maxY - halfC, maxX: minX + halfC, maxY: maxY + halfC };
    default:
      return { minX: maxX - halfC, minY: maxY - halfC, maxX: maxX + halfC, maxY: maxY + halfC };
  }
}

export function SubnetZones({ mesh, placed }: { mesh: Mesh; placed: PlacedNode[] }) {
  const zones = subnetZones(mesh, placed);
  const drag = useSubnetZoneDrag();
  const resize = useSubnetZoneResize();
  if (!zones) return null;
  return (
    <g className="subnet-zones">
      {zones.map((z) => (
        <SubnetZoneItem key={z.prefix} zone={z} drag={drag} resize={resize} />
      ))}
    </g>
  );
}

function SubnetZoneItem({
  zone,
  drag,
  resize,
}: {
  zone: SubnetZone;
  drag: ReturnType<typeof useSubnetZoneDrag>;
  resize: ReturnType<typeof useSubnetZoneResize>;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const label = getSubnetLabel(zone.prefix);
  const box: Box = { minX: zone.minX, minY: zone.minY, maxX: zone.maxX, maxY: zone.maxY };
  const w = box.maxX - box.minX;
  const h = box.maxY - box.minY;
  const barW = Math.max(150, Math.min(w - BAR_INSET * 2, 340));
  const barX = box.minX + BAR_INSET;
  const barY = box.minY + 8;
  const hasCustomSize = !!getZoneRect(zone.prefix);

  useEffect(() => {
    if (!editing) setDraft(label);
  }, [label, editing]);

  const commit = () => {
    setSubnetLabel(zone.prefix, draft);
    setEditing(false);
    notify();
  };

  return (
    <g className="subnet-zone" data-prefix={zone.prefix} onContextMenu={(e) => e.preventDefault()}>
      <rect className="subnet-zone-card" x={box.minX} y={box.minY} width={w} height={h} rx={ZONE_RADIUS} />

      <g
        className="subnet-zone-bar"
        onPointerDown={(e) => drag.onPointerDown(e, zone)}
        onPointerMove={drag.onPointerMove}
        onPointerUp={drag.onPointerUp}
        onPointerCancel={drag.onPointerUp}
      >
        <rect className="subnet-zone-bar-bg" x={barX} y={barY} width={barW} height={BAR_H} rx={9} />
        {editing ? null : (
          <>
            <text
              className="subnet-zone-title"
              x={barX + 12}
              y={barY + BAR_H / 2 + 4}
              onDoubleClick={(e) => {
                e.stopPropagation();
                setDraft(label);
                setEditing(true);
              }}
            >
              {label || zone.prefix}
            </text>
            {label ? (
              <text
                className="subnet-zone-prefix"
                x={barX + barW - 12}
                y={barY + BAR_H / 2 + 4}
                textAnchor="end"
              >
                {zone.prefix}
              </text>
            ) : null}
          </>
        )}
      </g>

      {editing ? (
        <foreignObject x={barX} y={barY} width={barW} height={BAR_H}>
          <input
            className="subnet-zone-input"
            autoFocus
            value={draft}
            placeholder={zone.prefix}
            maxLength={64}
            aria-label="网络组名称"
            onPointerDown={(e) => e.stopPropagation()}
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
        </foreignObject>
      ) : null}

      {EDGES.map((edge) => {
        const hb = handleBox(edge, box);
        return (
          <rect
            key={edge}
            className={`subnet-zone-handle zh-${edge}`}
            x={hb.minX}
            y={hb.minY}
            width={hb.maxX - hb.minX}
            height={hb.maxY - hb.minY}
            onPointerDown={(e) => resize.onPointerDown(e, zone, edge)}
            onPointerMove={resize.onPointerMove}
            onPointerUp={resize.onPointerUp}
            onPointerCancel={resize.onPointerUp}
            onDoubleClick={(e) => {
              e.stopPropagation();
              if (hasCustomSize) {
                resetZoneRect(zone.prefix);
                notify();
              }
            }}
          >
            <title>{hasCustomSize ? "拖动缩放 · 双击还原" : "拖动缩放"}</title>
          </rect>
        );
      })}
    </g>
  );
}
