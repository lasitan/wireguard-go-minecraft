import { useRef, type PointerEvent as ReactPointerEvent } from "react";
import { dragClickPx, LONG_PRESS_MS } from "../../core/constants";
import { clientToSvg } from "../../camera/SvgCoords";
import { notify, state } from "../../core/state";
import { setNodePosition } from "../../topology/SyncPlacedNodes";
import { flushZoneRects, translateZoneRect } from "../../topology/ZoneLayoutStore";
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
  pressTimer: number | null;
  /** Long press already turned this gesture into a rename; ignore the drag. */
  renamed: boolean;
};

function clearPress(d: DragState) {
  if (d.pressTimer != null) window.clearTimeout(d.pressTimer);
  d.pressTimer = null;
}

/**
 * Move a subnet zone by its title bar only (macOS window semantics): every
 * free/mother card in the prefix follows the same delta, attached children
 * stay slotted under their mother, and a stored window rect moves with them.
 *
 * The zone body deliberately has no drag handler — dragging empty space inside
 * a zone still pans the canvas. Double-click renames on a mouse; a finger has
 * no second button and no double-click, so holding the bar still for
 * LONG_PRESS_MS renames instead.
 */
export function useSubnetZoneDrag() {
  const drag = useRef<DragState | null>(null);

  function onPointerDown(
    e: ReactPointerEvent<SVGGElement>,
    zone: SubnetZone,
    onLongPress?: () => void,
  ) {
    if (e.button !== 0) return;
    const t = e.target as Element | null;
    if (t?.closest?.("input, .subnet-zone-input")) return;
    e.stopPropagation();
    e.preventDefault();
    if (drag.current || state.draggingId) return;
    const svg = e.currentTarget.ownerSVGElement;
    if (!svg) return;
    const pt = clientToSvg(svg, e.clientX, e.clientY);
    const d: DragState = {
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
      pressTimer: null,
      renamed: false,
    };
    if (e.pointerType === "touch" && onLongPress) {
      d.pressTimer = window.setTimeout(() => {
        d.pressTimer = null;
        if (d.moved || drag.current !== d) return;
        d.renamed = true;
        navigator.vibrate?.(15);
        drag.current = null;
        try {
          d.el.releasePointerCapture(d.pointerId);
        } catch {
          /* capture may already be gone */
        }
        onLongPress();
      }, LONG_PRESS_MS);
    }
    drag.current = d;
    e.currentTarget.setPointerCapture(e.pointerId);
  }

  function onPointerMove(e: ReactPointerEvent<SVGGElement>) {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId || d.renamed) return;
    e.stopPropagation();
    const dist = Math.hypot(e.clientX - d.startClientX, e.clientY - d.startClientY);
    if (!d.moved && dist >= d.threshold) {
      d.moved = true;
      clearPress(d);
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
    translateZoneRect(d.prefix, dx, dy);
    notify();
  }

  function onPointerUp(e: ReactPointerEvent<SVGGElement>) {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    e.stopPropagation();
    clearPress(d);
    drag.current = null;
    d.el.classList.remove("is-dragging");
    try {
      e.currentTarget.releasePointerCapture(e.pointerId);
    } catch {
      /* ignore */
    }
    if (d.moved) {
      flushZoneRects();
      state.draggingZone = null;
      notify();
    }
  }

  return { onPointerDown, onPointerMove, onPointerUp };
}
