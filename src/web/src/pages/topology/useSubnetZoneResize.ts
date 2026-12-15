import { useRef, type PointerEvent as ReactPointerEvent } from "react";
import { clientToSvg } from "../../camera/SvgCoords";
import { notify, state } from "../../core/state";
import {
  flushZoneRects,
  getZoneRect,
  setZoneRect,
  ZONE_MIN_H,
  ZONE_MIN_W,
  type ZoneRect,
} from "../../topology/ZoneLayoutStore";
import type { SubnetZone } from "../../topology/SubnetGroups";

export type ZoneEdge = "n" | "s" | "e" | "w" | "ne" | "nw" | "se" | "sw";

type ResizeState = {
  prefix: string;
  edge: ZoneEdge;
  pointerId: number;
  startX: number;
  startY: number;
  rect: ZoneRect;
  zone: SVGGElement | null;
};

/**
 * Window-style resize for a subnet zone: 4 edges + 4 corners, 1:1 with the
 * pointer, clamped to ZONE_MIN_* so a zone can never collapse or invert.
 *
 * The rect written here is a *user* rect; `subnetZones()` unions it with the
 * card bounds, so shrinking never clips a card.
 */
export function useSubnetZoneResize() {
  const drag = useRef<ResizeState | null>(null);

  function onPointerDown(e: ReactPointerEvent<SVGRectElement>, zone: SubnetZone, edge: ZoneEdge) {
    if (e.button !== 0) return;
    e.stopPropagation();
    e.preventDefault();
    if (drag.current || state.draggingId || state.draggingZone) return;
    const svg = e.currentTarget.ownerSVGElement;
    if (!svg) return;
    const pt = clientToSvg(svg, e.clientX, e.clientY);
    const stored = getZoneRect(zone.prefix);
    const rect: ZoneRect = stored
      ? { ...stored }
      : { x: zone.minX, y: zone.minY, w: zone.maxX - zone.minX, h: zone.maxY - zone.minY };
    drag.current = {
      prefix: zone.prefix,
      edge,
      pointerId: e.pointerId,
      startX: pt.x,
      startY: pt.y,
      rect,
      zone: e.currentTarget.closest(".subnet-zone") as SVGGElement | null,
    };
    state.draggingZone = zone.prefix;
    drag.current.zone?.classList.add("is-resizing");
    e.currentTarget.setPointerCapture(e.pointerId);
  }

  function onPointerMove(e: ReactPointerEvent<SVGRectElement>) {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    e.stopPropagation();
    const svg = e.currentTarget.ownerSVGElement;
    if (!svg) return;
    const pt = clientToSvg(svg, e.clientX, e.clientY);
    const dx = pt.x - d.startX;
    const dy = pt.y - d.startY;
    const r = d.rect;
    let x = r.x;
    let y = r.y;
    let w = r.w;
    let h = r.h;

    if (d.edge.includes("e")) w = r.w + dx;
    if (d.edge.includes("w")) {
      x = r.x + dx;
      w = r.w - dx;
    }
    if (d.edge.includes("s")) h = r.h + dy;
    if (d.edge.includes("n")) {
      y = r.y + dy;
      h = r.h - dy;
    }

    // Clamp against the *dragged* edge so the opposite edge stays put.
    if (w < ZONE_MIN_W) {
      if (d.edge.includes("w")) x = r.x + r.w - ZONE_MIN_W;
      w = ZONE_MIN_W;
    }
    if (h < ZONE_MIN_H) {
      if (d.edge.includes("n")) y = r.y + r.h - ZONE_MIN_H;
      h = ZONE_MIN_H;
    }

    setZoneRect(d.prefix, { x, y, w, h });
    notify();
  }

  function onPointerUp(e: ReactPointerEvent<SVGRectElement>) {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    e.stopPropagation();
    drag.current = null;
    d.zone?.classList.remove("is-resizing");
    try {
      e.currentTarget.releasePointerCapture(e.pointerId);
    } catch {
      /* ignore */
    }
    flushZoneRects();
    state.draggingZone = null;
    notify();
  }

  return { onPointerDown, onPointerMove, onPointerUp };
}
