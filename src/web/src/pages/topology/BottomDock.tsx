import { MASTER_ID } from "../../core/constants";
import { notify, state } from "../../core/state";
import { focusTarget, goHome } from "../../app/FocusNav";
import { NginxTreePanel } from "./NginxTreePanel";
import "./bottomDock.css";

/**
 * Apple-style bottom dock with liquid-glass chrome.
 * Extra slots beyond home / nginx / master are silent placeholders for later tools.
 */

type DockItem = {
  id: string;
  label: string;
  onClick: () => void;
  icon: "home" | "nginx" | "master" | "grid";
};

/** Nginx and the control plane share the same corner: never both. */
function openNginx() {
  const next = !state.nginxOpen;
  state.nginxOpen = next;
  if (next && state.drawerOpen) void goHome();
  notify();
}

function closeNginx() {
  state.nginxOpen = false;
  notify();
}

export function BottomDock() {
  const nginxOpen = state.nginxOpen;

  const items: DockItem[] = [
    {
      id: "home",
      label: "拓扑",
      icon: "home",
      onClick: () => {
        closeNginx();
        void goHome();
      },
    },
    {
      id: "nginx",
      label: "Nginx",
      icon: "nginx",
      onClick: openNginx,
    },
    {
      id: "master",
      label: "Master",
      icon: "master",
      onClick: () => {
        closeNginx();
        void focusTarget(MASTER_ID);
      },
    },
    // Future tool slot — keep visual balance; click is intentionally empty.
    {
      id: "slot-a",
      label: "工具",
      icon: "grid",
      onClick: () => undefined,
    },
  ];

  return (
    <>
      {nginxOpen ? <NginxTreePanel onClose={closeNginx} /> : null}
      <nav className="bottom-dock" aria-label="快捷栏">
        <div className="bottom-dock-glass">
          {items.map((item) => (
            <button
              key={item.id}
              type="button"
              className={`bottom-dock-item${item.id === "nginx" && nginxOpen ? " is-active" : ""}`}
              aria-label={item.label}
              title={item.label}
              onClick={item.onClick}
            >
              <span className="bottom-dock-icon" aria-hidden>
                <DockIcon kind={item.icon} />
              </span>
            </button>
          ))}
        </div>
      </nav>
    </>
  );
}

function DockIcon({ kind }: { kind: DockItem["icon"] }) {
  switch (kind) {
    case "home":
      return (
        <svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" strokeWidth="1.8">
          <path d="M4 11.5 12 4l8 7.5" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M7 10.5V19h10v-8.5" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case "nginx":
      return (
        <svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" strokeWidth="1.8">
          <path d="M5 7h14v10H5z" strokeLinejoin="round" />
          <path d="M8 7v10M12 7v10M16 7v10" strokeLinecap="round" />
          <path d="M5 11h14" strokeLinecap="round" />
        </svg>
      );
    case "master":
      return (
        <svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" strokeWidth="1.8">
          <circle cx="12" cy="12" r="3.2" />
          <path d="M12 3.5v2.2M12 18.3v2.2M3.5 12h2.2M18.3 12h2.2M6.2 6.2l1.6 1.6M16.2 16.2l1.6 1.6M17.8 6.2l-1.6 1.6M7.8 16.2l-1.6 1.6" strokeLinecap="round" />
        </svg>
      );
    case "grid":
      return (
        <svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" strokeWidth="1.8">
          <rect x="4.5" y="4.5" width="6" height="6" rx="1.4" />
          <rect x="13.5" y="4.5" width="6" height="6" rx="1.4" />
          <rect x="4.5" y="13.5" width="6" height="6" rx="1.4" />
          <rect x="13.5" y="13.5" width="6" height="6" rx="1.4" />
        </svg>
      );
  }
}
