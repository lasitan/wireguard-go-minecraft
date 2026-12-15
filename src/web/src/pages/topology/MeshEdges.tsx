import type { EdgeKind, EdgeStatus, TopologyEdge } from "../../core/models";

/**
 * Stroke is set as an SVG presentation *attribute*, not via a CSS variable plus
 * a transition: Safari can leave a transitioned `stroke` at its `none` initial
 * value, which makes every line invisible.
 */
const STATUS_STROKE: Record<EdgeStatus, string> = {
  green: "#12b76a",
  yellow: "#e2a008",
  red: "#d9485f",
  grey: "#b4bcc8",
};

const KIND_WIDTH: Record<EdgeKind, number> = {
  solid: 2.4,
  gateway: 2.2,
  dashed: 1.6,
};

const KIND_DASH: Record<EdgeKind, string | undefined> = {
  solid: undefined,
  gateway: "0.1 6",
  dashed: "5 7",
};

const FLOW_DASH: Record<EdgeKind, string> = {
  solid: "6 10",
  gateway: "0.1 6",
  dashed: "5 7",
};

export function MeshEdges({ edges }: { edges: TopologyEdge[] }) {
  return (
    <g className="mesh-edges">
      {edges.map((e) => {
        const flowing = e.flowTowardMaster;
        const dash = flowing ? FLOW_DASH[e.kind] : KIND_DASH[e.kind];
        return (
          <path
            key={e.id}
            className={`mesh-edge kind-${e.kind} status-${e.status}${flowing ? " is-flowing" : ""}`}
            data-edge={e.id}
            d={e.pathD}
            fill="none"
            stroke={STATUS_STROKE[e.status]}
            strokeWidth={KIND_WIDTH[e.kind]}
            strokeLinecap="round"
            strokeLinejoin="round"
            strokeDasharray={dash}
          />
        );
      })}
    </g>
  );
}
