import { useEffect, useState } from "react";
import type { Mesh, PlacedNode } from "../../core/models";
import { notify } from "../../core/state";
import { getSubnetLabel, setSubnetLabel } from "../../topology/SubnetLabelStore";
import { getZoneRect, resetZoneRect } from "../../topology/ZoneLayoutStore";
import { subnetZones, type SubnetZone } from "../../topology/SubnetGroups";
import { useSubnetZoneDrag } from "./useSubnetZoneDrag";
import { useSubnetZoneResize, type ZoneEdge } from "./useSubnetZoneResize";
import { useCoarsePointer } from "../../ui/useCoarsePointer";

const BAR_H = 28;
const BAR_INSET = 10;
/** Finger-sized drag band around the 28px bar (invisible, never changes the look). */
const BAR_TOUCH_H = 48;
const HANDLE_EDGE = 8;
const HANDLE_CORNER = 14;
const HANDLE_EDGE_TOUCH = 22;
const HANDLE_CORNER_TOUCH = 30;
const ZONE_RADIUS = 14;

const EDGES: ZoneEdge[] = ["n", "s", "e", "w", "ne", "nw", "se", "sw"];

type Box = { minX: number; minY: number; maxX: number; maxY: number };

function handleBox(edge: ZoneEdge, b: Box, edgePx = HANDLE_EDGE, cornerPx = HANDLE_CORNER): Box {
  const { minX, minY, maxX, maxY } = b;
  const halfE = edgePx / 2;
  const halfC = cornerPx / 2;
  switch (edge) {
    case "n":
      return { minX: minX + cornerPx, minY: minY - halfE, maxX: maxX - cornerPx, maxY: minY + halfE };
    case "s":
      return { minX: minX + cornerPx, minY: maxY - halfE, maxX: maxX - cornerPx, maxY: maxY + halfE };
    case "w":
      return { minX: minX - halfE, minY: minY + cornerPx, maxX: minX + halfE, maxY: maxY - cornerPx };
    case "e":
      return { minX: maxX - halfE, minY: minY + cornerPx, maxX: maxX + halfE, maxY: maxY - cornerPx };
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
  const coarse = useCoarsePointer();
  const label = getSubnetLabel(zone.prefix);
  const box: Box = { minX: zone.minX, minY: zone.minY, maxX: zone.maxX, maxY: zone.maxY };
  const w = box.maxX - box.minX;
  const h = box.maxY - box.minY;
  const barW = Math.max(150, Math.min(w - BAR_INSET * 2, 340));
  const barX = box.minX + BAR_INSET;
  const barY = box.minY + 8;
  const barTouchY = barY + BAR_H / 2 - BAR_TOUCH_H / 2;
  const hasCustomSize = !!getZoneRect(zone.prefix);

  const startRename = () => {
    setDraft(label);
    setEditing(true);
  };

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
        onPointerDown={(e) => drag.onPointerDown(e, zone, startRename)}
        onPointerMove={drag.onPointerMove}
        onPointerUp={drag.onPointerUp}
        onPointerCancel={drag.onPointerUp}
      >
        {/* Fingers only: a 48px drag band around the 28px bar. */}
        <rect
          className="subnet-zone-bar-hit"
          x={barX}
          y={barTouchY}
          width={barW}
          height={BAR_TOUCH_H}
          rx={12}
        />
        <rect className="subnet-zone-bar-bg" x={barX} y={barY} width={barW} height={BAR_H} rx={9} />
        {editing ? null : (
          <>
            <text
              className="subnet-zone-title"
              x={barX + 12}
              y={barY + BAR_H / 2 + 4}
              onDoubleClick={(e) => {
                e.stopPropagation();
                startRename();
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
        const hb = handleBox(
          edge,
          box,
          coarse ? HANDLE_EDGE_TOUCH : HANDLE_EDGE,
          coarse ? HANDLE_CORNER_TOUCH : HANDLE_CORNER,
        );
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
