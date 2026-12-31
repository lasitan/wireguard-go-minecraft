import { useRef, type ReactElement } from "react";
import { VIEW } from "../../core/constants";
import { state } from "../../core/state";
import { camToAttr } from "../../camera/CameraMath";
import { isCameraAnimating } from "../../camera/CameraController";
import { BuildEdgeGraph } from "../../topology/BuildEdgeGraph";
import { isTweening } from "../../topology/PositionTween";
import { ResolveIpConflicts } from "../../topology/ResolveIpConflicts";
import { syncPlacedNodes } from "../../topology/SyncPlacedNodes";
import { AgentNodes } from "./AgentNodes";
import { BottomDock } from "./BottomDock";
import { EdgeLegend } from "./EdgeLegend";
import { HubNode } from "./HubNode";
import { MagnetGhost } from "./MagnetGhost";
import { MagnetRails } from "./MagnetRails";
import { MeshEdges } from "./MeshEdges";
import { SubnetZones } from "./SubnetZones";
import { SettingsDrawer } from "./SettingsDrawer";
import { UpdatePill } from "./UpdatePill";
import { useCameraGestures } from "./useCameraGestures";
import "./topology.css";
import "./drawer.css";
import "./magnet.css";

export function TopologyPage() {
  const svgRef = useRef<SVGSVGElement>(null);
  // The nginx surface replaces the whole stage, so the mesh SVG is a fresh element
  // once it closes; binding the gestures to nginxOpen re-attaches to that element
  // instead of leaving the listeners on the one that was unmounted.
  useCameraGestures(svgRef, state.nginxOpen);
  const chrome = useRef<ReactElement | null>(null);
  const freezeChrome = !!state.draggingId || !!state.draggingZone || isCameraAnimating();
  if (!freezeChrome || !chrome.current) {
    chrome.current = (
      <>
        <EdgeLegend />
        <UpdatePill />
        <SettingsDrawer />
        <BottomDock />
      </>
    );
  }

  // The nginx surface owns the whole viewport: while it is open the graph, the
  // zones and the cards are not rendered at all, so nothing keeps animating
  // underneath a page nobody can see.
  if (state.nginxOpen) {
    return (
      <div className="stage is-full-panel">
        {state.err ? <div className="toast error">{state.err}</div> : null}
        <BottomDock />
      </div>
    );
  }

  const m = state.mesh || { revision: 0, nodes: [], links: [], forwards: [] };
  const nodes = m.nodes || [];
  const placed = syncPlacedNodes(m);

  const conflicts = ResolveIpConflicts(m);
  const edges = BuildEdgeGraph(m, placed, conflicts, state.stacks, {
    fast: !!state.draggingId || !!state.draggingZone || isTweening(),
  });
  const vb = camToAttr(state.camera);

  const stageClass = [
    "stage",
    state.selectedId ? "has-selection" : "",
    state.drawerOpen ? "drawer-open" : "",
    state.busy || state.draggingId || state.draggingZone || isCameraAnimating() || isTweening()
      ? "is-moving"
      : "",
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <div className={stageClass}>
      <svg
        ref={svgRef}
        className="mesh-svg"
        viewBox={vb}
        preserveAspectRatio="xMidYMid meet"
        role="img"
        aria-label="mesh"
      >
        {/* Plain fill, no <pattern>: Safari's pattern + vector-effect path can
            fail to paint and take the whole layer down with it. */}
        <rect
          className="stage-hit"
          x={VIEW.cx - VIEW.w * 2}
          y={VIEW.cy - VIEW.h * 2}
          width={VIEW.w * 4}
          height={VIEW.h * 4}
        />
        <MeshEdges edges={edges} />
        <SubnetZones mesh={m} placed={placed} />
        <MagnetRails placed={placed} />
        <AgentNodes placed={placed} conflicts={conflicts} />
        <HubNode />
        <MagnetGhost />
      </svg>

      {nodes.length === 0 ? <div className="topo-empty">等待 Agent 持 key 入网…</div> : null}
      {state.demo ? <div className="dev-chip">DEV</div> : null}
      {state.err ? <div className="toast error">{state.err}</div> : null}

      {chrome.current}
    </div>
  );
}
