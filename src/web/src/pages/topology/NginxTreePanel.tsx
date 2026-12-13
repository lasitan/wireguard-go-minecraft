import { useState } from "react";
import "./nginxTreePanel.css";

/**
 * Nginx resource tree shell (k8s-style branch UI).
 *
 * Intended later wiring (not in this UI surface):
 * - apt install nginx only when the operator first applies a config
 * - write site configs via lasitan-cluster, then nginx -s reload / restart
 * Apply / reload handlers are silent no-ops until that backend exists.
 */

type TreeNode = {
  id: string;
  label: string;
  kind: "root" | "folder" | "server" | "location";
  children?: TreeNode[];
};

const DEMO_TREE: TreeNode = {
  id: "nginx",
  label: "nginx",
  kind: "root",
  children: [
    {
      id: "sites",
      label: "sites",
      kind: "folder",
      children: [
        {
          id: "default",
          label: "default.conf",
          kind: "server",
          children: [
            { id: "loc-root", label: "location /", kind: "location" },
            { id: "loc-api", label: "location /api", kind: "location" },
          ],
        },
        {
          id: "app",
          label: "app.example.conf",
          kind: "server",
          children: [
            { id: "loc-static", label: "location /static", kind: "location" },
            { id: "loc-proxy", label: "location /", kind: "location" },
          ],
        },
      ],
    },
    {
      id: "upstreams",
      label: "upstreams",
      kind: "folder",
      children: [
        { id: "up-mesh", label: "mesh_backends", kind: "server" },
      ],
    },
  ],
};

export function NginxTreePanel({ onClose }: { onClose: () => void }) {
  const [expanded, setExpanded] = useState<Set<string>>(
    () => new Set(["nginx", "sites", "default", "app", "upstreams"]),
  );
  const [selected, setSelected] = useState("default");

  const toggle = (id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  return (
    <aside className="nginx-panel" aria-label="Nginx">
      <div className="nginx-panel-head">
        <div>
          <div className="nginx-panel-kicker">Proxy</div>
          <h2>Nginx</h2>
        </div>
        <button type="button" className="icon-btn" aria-label="关闭" onClick={onClose}>
          ✕
        </button>
      </div>

      <div className="nginx-panel-body">
        <div className="nginx-tree" role="tree">
          <TreeBranch
            node={DEMO_TREE}
            depth={0}
            expanded={expanded}
            selected={selected}
            onToggle={toggle}
            onSelect={setSelected}
          />
        </div>
      </div>

      <div className="nginx-panel-foot">
        {/* Wired later: persist config + apt-install-if-needed + reload. */}
        <button type="button" className="nginx-apply" onClick={() => undefined}>
          应用配置
        </button>
        <button type="button" className="nginx-reload" onClick={() => undefined}>
          重载
        </button>
      </div>
    </aside>
  );
}

function TreeBranch({
  node,
  depth,
  expanded,
  selected,
  onToggle,
  onSelect,
}: {
  node: TreeNode;
  depth: number;
  expanded: Set<string>;
  selected: string;
  onToggle: (id: string) => void;
  onSelect: (id: string) => void;
}) {
  const kids = node.children || [];
  const hasKids = kids.length > 0;
  const open = expanded.has(node.id);

  return (
    <div className="nginx-branch" role="group">
      <button
        type="button"
        role="treeitem"
        aria-expanded={hasKids ? open : undefined}
        aria-selected={selected === node.id}
        className={`nginx-row kind-${node.kind}${selected === node.id ? " is-selected" : ""}`}
        style={{ ["--depth" as string]: depth }}
        onClick={() => {
          onSelect(node.id);
          if (hasKids) onToggle(node.id);
        }}
      >
        <span className="nginx-twist" aria-hidden>
          {hasKids ? (open ? "▾" : "▸") : "·"}
        </span>
        <span className="nginx-glyph" aria-hidden>
          {glyph(node.kind)}
        </span>
        <span className="nginx-label">{node.label}</span>
      </button>
      {hasKids && open ? (
        <div className="nginx-children">
          {kids.map((c) => (
            <TreeBranch
              key={c.id}
              node={c}
              depth={depth + 1}
              expanded={expanded}
              selected={selected}
              onToggle={onToggle}
              onSelect={onSelect}
            />
          ))}
        </div>
      ) : null}
    </div>
  );
}

function glyph(kind: TreeNode["kind"]): string {
  switch (kind) {
    case "root":
      return "⬡";
    case "folder":
      return "▣";
    case "server":
      return "◈";
    case "location":
      return "◇";
  }
}
