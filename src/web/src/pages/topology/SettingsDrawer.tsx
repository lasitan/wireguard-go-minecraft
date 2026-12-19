import { useCallback, useEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from "react";
import { MASTER_ID } from "../../core/constants";
import { fingerprintScopedKey, migrateLegacyKey, scopedKey } from "../../core/ScopedStorage";
import { state } from "../../core/state";
import { ResolveIpConflicts } from "../../topology/ResolveIpConflicts";
import { goHome, focusTarget } from "../../app/FocusNav";
import { AgentPanel } from "../agentPanel/AgentPanel";
import { MasterPanel } from "../masterPanel/MasterPanel";
import "./drawer.css";

const SIZE_BASE = "lasitan_drawer_size";
const MIN_W = 300;
const MIN_H = 280;

type DrawerSize = { w: number; h: number };

/** Per browser id: each browser keeps its own drawer size. */
function sizeKey(): string {
  return scopedKey(SIZE_BASE);
}

function loadSize(): DrawerSize {
  migrateLegacyKey(SIZE_BASE, sizeKey());
  migrateLegacyKey(fingerprintScopedKey(SIZE_BASE), sizeKey());
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(sizeKey());
  } catch {
    /* private mode */
  }
  if (raw) {
    try {
      const v = JSON.parse(raw) as DrawerSize;
      if (typeof v.w === "number" && typeof v.h === "number") return clampSize(v.w, v.h);
    } catch {
      /* ignore */
    }
  }
  return clampSize(380, typeof window !== "undefined" ? window.innerHeight : 720);
}

function clampSize(w: number, h: number): DrawerSize {
  const maxW = typeof window !== "undefined" ? Math.floor(window.innerWidth * 0.92) : 900;
  const maxH = typeof window !== "undefined" ? Math.floor(window.innerHeight * 0.96) : 900;
  return {
    w: Math.max(MIN_W, Math.min(maxW, Math.round(w))),
    h: Math.max(MIN_H, Math.min(maxH, Math.round(h))),
  };
}

type Edge = "w" | "s" | "sw";

export function SettingsDrawer() {
  const open = state.drawerOpen;
  const swap = state.contentSwap;
  const id = state.selectedId;
  const [size, setSize] = useState<DrawerSize>(loadSize);
  const [resizing, setResizing] = useState(false);
  const sizeRef = useRef(size);
  sizeRef.current = size;
  const drag = useRef<{ edge: Edge; startX: number; startY: number; startW: number; startH: number } | null>(null);

  useEffect(() => {
    const onResize = () => {
      const next = clampSize(sizeRef.current.w, sizeRef.current.h);
      sizeRef.current = next;
      setSize(next);
    };
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);

  const persist = useCallback((next: DrawerSize) => {
    sizeRef.current = next;
    setSize(next);
    try {
      localStorage.setItem(sizeKey(), JSON.stringify(next));
    } catch {
      /* quota / private mode */
    }
  }, []);

  const onEdgeDown = (edge: Edge) => (e: ReactPointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.preventDefault();
    e.stopPropagation();
    const cur = sizeRef.current;
    drag.current = { edge, startX: e.clientX, startY: e.clientY, startW: cur.w, startH: cur.h };
    setResizing(true);
    e.currentTarget.setPointerCapture(e.pointerId);
  };

  const onEdgeMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const d = drag.current;
    if (!d) return;
    const dx = e.clientX - d.startX;
    const dy = e.clientY - d.startY;
    let w = d.startW;
    let h = d.startH;
    if (d.edge === "w" || d.edge === "sw") w = d.startW - dx;
    if (d.edge === "s" || d.edge === "sw") h = d.startH + dy;
    const next = clampSize(w, h);
    sizeRef.current = next;
    setSize(next);
  };

  const onEdgeUp = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (!drag.current) return;
    drag.current = null;
    setResizing(false);
    persist(sizeRef.current);
    try {
      e.currentTarget.releasePointerCapture(e.pointerId);
    } catch {
      /* ignore */
    }
  };

  // A click on the scrim is not automatically "close": with the card panel
  // open, hitting another card should swap the panel's content instead of
  // dismissing it. The scrim covers the stage, so hit-test with it out of the
  // way and look for the card's data-id.
  const onScrimClick = (e: React.MouseEvent<HTMLDivElement>) => {
    const scrim = e.currentTarget;
    scrim.style.pointerEvents = "none";
    const hit = document.elementFromPoint(e.clientX, e.clientY);
    scrim.style.pointerEvents = "";
    const card = hit?.closest("[data-id]") as HTMLElement | null;
    const id = card?.dataset.id || "";
    if (id) {
      // A card under the pointer: keep the panel open, swap what it shows.
      void focusTarget(id);
      return;
    }
    void goHome();
  };

  return (
    <>
      <div className={`drawer-scrim${open ? " show" : ""}`} id="drawer-scrim" onClick={onScrimClick} />
      <aside
        id="settings-drawer"
        className={`settings-drawer${open ? " open" : ""}${swap ? " content-swap" : ""}${resizing ? " resizing" : ""}`}
        style={{ width: size.w, height: size.h, ["--drawer-w" as string]: `${size.w}px` }}
      >
        <div className="drawer-resize drawer-resize-w" onPointerDown={onEdgeDown("w")} onPointerMove={onEdgeMove} onPointerUp={onEdgeUp} />
        <div className="drawer-resize drawer-resize-s" onPointerDown={onEdgeDown("s")} onPointerMove={onEdgeMove} onPointerUp={onEdgeUp} />
        <div className="drawer-resize drawer-resize-sw" onPointerDown={onEdgeDown("sw")} onPointerMove={onEdgeMove} onPointerUp={onEdgeUp} />
        <DrawerBody id={open ? id : null} />
      </aside>
    </>
  );
}

function DrawerBody({ id }: { id: string | null }) {
  if (!id) {
    return <div className="drawer-body muted" style={{ paddingTop: "2rem" }}>选择 Master 或 Agent</div>;
  }
  if (id === MASTER_ID) return <MasterPanel />;

  const n = (state.mesh?.nodes || []).find((x) => x.id === id);
  if (!n) return null;
  const conflicts = state.mesh ? ResolveIpConflicts(state.mesh) : new Map();
  return <AgentPanel node={n} conflict={conflicts.has(n.id)} />;
}
