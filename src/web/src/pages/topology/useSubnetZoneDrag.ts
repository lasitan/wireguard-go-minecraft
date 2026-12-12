import { useRef, type PointerEvent as ReactPointerEvent } from "react";
import { dragClickPx } from "../../core/constants";
import { clientToSvg } from "../../camera/SvgCoords";
import { notify, state } from "../../core/state";
import { setNodePosition } from "../../topology/SyncPlacedNodes";
import { zoneRootIds, type SubnetZone } from "../../topology/SubnetGroups";

type DragState = {
  prefix: string;
  pointerId: number;
  startClientX: number;
  startClientY: number;
  lastSvgX: number;
  lastSvgY: number;
  moved: boolean;
  threshold: number;
  roots: string[];
  el: SVGGElement;
};

/**
 * Drag a subnet zone box: moves every free/mother card in that prefix by the
 * same delta. Attached children stay slotted under their mothers.
 */
export function useSubnetZoneDrag() {
  const drag = useRef<DragState | null>(null);

  function onPointerDown(e: ReactPointerEvent<SVGGElement>, zone: SubnetZone) {
    if (e.button !== 0) return;
    const t = e.target as Element | null;
    if (t?.closest?.("input, .subnet-zone-input")) return;
    e.stopPropagation();
    e.preventDefault();
    if (drag.current || state.draggingId) return;
    const svg = e.currentTarget.ownerSVGElement;
    if (!svg) return;
    const pt = clientToSvg(svg, e.clientX, e.clientY);
    drag.current = {
      prefix: zone.prefix,
      pointerId: e.pointerId,
      startClientX: e.clientX,
      startClientY: e.clientY,
      lastSvgX: pt.x,
      lastSvgY: pt.y,
      moved: false,
      threshold: dragClickPx(e.pointerType),
      roots: zoneRootIds(zone),
      el: e.currentTarget,
    };
    e.currentTarget.setPointerCapture(e.pointerId);
  }

  function onPointerMove(e: ReactPointerEvent<SVGGElement>) {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    e.stopPropagation();
    const dist = Math.hypot(e.clientX - d.startClientX, e.clientY - d.startClientY);
    if (!d.moved && dist >= d.threshold) {
      d.moved = true;
      state.draggingZone = d.prefix;
      d.el.classList.add("is-dragging");
      notify();
    }
    if (!d.moved) return;

    const svg = e.currentTarget.ownerSVGElement;
    if (!svg) return;
    const pt = clientToSvg(svg, e.clientX, e.clientY);
    const dx = pt.x - d.lastSvgX;
    const dy = pt.y - d.lastSvgY;
    d.lastSvgX = pt.x;
    d.lastSvgY = pt.y;
    if (dx === 0 && dy === 0) return;

    for (const id of d.roots) {
      const p = state.nodePositions[id];
      if (!p) continue;
      setNodePosition(id, p.x + dx, p.y + dy);
    }
    notify();
  }

  function onPointerUp(e: ReactPointerEvent<SVGGElement>) {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    e.stopPropagation();
    drag.current = null;
    d.el.classList.remove("is-dragging");
    try {
      e.currentTarget.releasePointerCapture(e.pointerId);
    } catch {
      /* ignore */
    }
    if (d.moved) {
      state.draggingZone = null;
      notify();
    }
  }

  return { onPointerDown, onPointerMove, onPointerUp };
}
