import { notify, state } from "../core/state";
import { forgetStaleTweens } from "../topology/PositionTween";

/**
 * Releases UI state that a lost gesture would otherwise leave stuck.
 *
 * Every infinite animation on the stage (the green edge flow above all) is
 * parked while `.stage.is-moving` is true, and that class is derived from
 * `draggingId` / `draggingZone` / the magnet targets. Those flags are normally
 * cleared by the element that started the drag — but a finger that ends on the
 * window edge, an OS gesture that fires `pointercancel`, a tab switch mid-drag
 * or a native context menu can all swallow the `pointerup`. The stage then
 * believes it is still moving forever: the dash flow stops scrolling and the
 * edges keep their interim geometry.
 *
 * `pointerup` is handled on a 0ms timer so the element's own handler always
 * runs first and a normal drop is untouched.
 */

const DRAG_CLASSES = ["is-dragging", "is-armed", "is-resizing"];

function clearDragFlags(): boolean {
  const stuck =
    state.draggingId !== null ||
    state.draggingZone !== null ||
    state.magnetTarget !== null ||
    state.clusterTarget !== null;
  forgetStaleTweens();
  if (!stuck) return false;
  state.draggingId = null;
  state.draggingZone = null;
  state.magnetTarget = null;
  state.clusterTarget = null;
  document.querySelectorAll(DRAG_CLASSES.map((c) => `.${c}`).join(",")).forEach((el) => {
    el.classList.remove(...DRAG_CLASSES);
  });
  return true;
}

export function installMotionWatchdog(): () => void {
  const release = (deferred: boolean) => {
    const run = () => {
      if (clearDragFlags()) notify();
    };
    if (deferred) window.setTimeout(run, 0);
    else run();
  };

  const onPointerEnd = () => release(true);
  const onAbort = () => release(true);
  const onMenu = () => release(true);

  window.addEventListener("pointerup", onPointerEnd, true);
  window.addEventListener("pointercancel", onAbort, true);
  window.addEventListener("blur", onAbort);
  window.addEventListener("contextmenu", onMenu);
  document.addEventListener("visibilitychange", onAbort);

  return () => {
    window.removeEventListener("pointerup", onPointerEnd, true);
    window.removeEventListener("pointercancel", onAbort, true);
    window.removeEventListener("blur", onAbort);
    window.removeEventListener("contextmenu", onMenu);
    document.removeEventListener("visibilitychange", onAbort);
  };
}