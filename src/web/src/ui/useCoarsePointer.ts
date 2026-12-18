import { useEffect, useState } from "react";

const QUERY = "(pointer: coarse)";

/**
 * True when the primary pointer is a finger. Used to grow invisible hit areas
 * (window title bars, resize handles) without changing how they look.
 */
export function useCoarsePointer(): boolean {
  const [coarse, setCoarse] = useState(
    () => typeof window !== "undefined" && !!window.matchMedia?.(QUERY).matches,
  );
  useEffect(() => {
    const mq = window.matchMedia?.(QUERY);
    if (!mq) return;
    const sync = () => setCoarse(mq.matches);
    mq.addEventListener("change", sync);
    return () => mq.removeEventListener("change", sync);
  }, []);
  return coarse;
}