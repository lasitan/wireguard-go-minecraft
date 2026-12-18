import { useCallback, useEffect, useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
import "./hint.css";

/**
 * A "?" badge that carries the explanation the page itself no longer prints.
 * Apple-style affordance: a tiny circled mark after the control's name, the
 * text only appears on demand.
 *
 * Three ways in, because hover is not universal:
 *  - mouse hover (only when the device reports hover capability),
 *  - tap / click (fingers have no hover, so a tap pins the bubble),
 *  - keyboard focus (focus ring + bubble, Escape closes).
 * The bubble renders in a portal with `position: fixed` so a scrollable
 * container can never clip it, and it closes on outside press, scroll, resize
 * or Escape.
 */

const BUBBLE_W = 236;
const GAP = 7;

type Placement = { top: number; left: number; above: boolean };

let closeOpen: (() => void) | null = null;

function canHover(): boolean {
  return typeof window !== "undefined" && !!window.matchMedia?.("(hover: hover)").matches;
}

export function Hint({ text, label = "说明" }: { text: string; label?: string }) {
  const dot = useRef<HTMLSpanElement>(null);
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<Placement>({ top: 0, left: 0, above: false });
  const id = useId();

  const place = useCallback(() => {
    const el = dot.current;
    if (!el) return;
    const r = el.getBoundingClientRect();
    const above = r.bottom + 132 > window.innerHeight && r.top > 132;
    const left = Math.max(12, Math.min(r.left + r.width / 2 - BUBBLE_W / 2, window.innerWidth - BUBBLE_W - 12));
    setPos({ top: above ? r.top - GAP : r.bottom + GAP, left, above });
  }, []);

  const show = useCallback(() => {
    if (closeOpen) {
      closeOpen();
      closeOpen = null;
    }
    place();
    setOpen(true);
  }, [place]);

  const hide = useCallback(() => setOpen(false), []);

  useEffect(() => {
    if (!open) return;
    closeOpen = hide;
    const onDown = (e: Event) => {
      if (!dot.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    window.addEventListener("pointerdown", onDown, true);
    window.addEventListener("keydown", onKey);
    window.addEventListener("scroll", hide, true);
    window.addEventListener("resize", hide);
    return () => {
      window.removeEventListener("pointerdown", onDown, true);
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("scroll", hide, true);
      window.removeEventListener("resize", hide);
      if (closeOpen === hide) closeOpen = null;
    };
  }, [open, hide]);

  return (
    <span
      className="hint"
      ref={dot}
      onMouseEnter={() => {
        if (canHover()) show();
      }}
      onMouseLeave={() => {
        if (canHover()) hide();
      }}
    >
      <button
        type="button"
        className="hint-dot"
        aria-label={label}
        aria-expanded={open}
        aria-describedby={open ? id : undefined}
        onFocus={() => show()}
        onBlur={() => hide()}
        onPointerDown={(e) => e.stopPropagation()}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          show();
        }}
      >
        ?
      </button>
      {open
        ? createPortal(
            <span
              className={`hint-bubble${pos.above ? " is-above" : ""}`}
              id={id}
              role="tooltip"
              style={{ top: pos.top, left: pos.left }}
            >
              {text}
            </span>,
            document.body,
          )
        : null}
    </span>
  );
}