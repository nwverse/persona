// Sidebar header fullscreen toggle (`core/navigation.fullscreen`, #28869 Phase 3-a3).
// Mounted only when `core/navigation.fullscreen` is pinned in `core/navigation.sidebar-header`,
// so default layouts attach zero listeners and read zero extra copy on first paint.
import { useEffect, useState } from "react";
import { t } from "../i18n";
import { Icon } from "../ui/icons";

type FullscreenDocument = Document & {
  webkitFullscreenElement?: Element | null;
  webkitFullscreenEnabled?: boolean;
  webkitExitFullscreen?: () => Promise<void> | void;
};
type FullscreenRoot = HTMLElement & { webkitRequestFullscreen?: () => Promise<void> | void };

export function SidebarFullscreenButton({ placementId }: { placementId: string }) {
  const doc = document as FullscreenDocument;
  const root = doc.documentElement as FullscreenRoot;
  const current = () => Boolean(doc.fullscreenElement || doc.webkitFullscreenElement);
  const [full, setFull] = useState(current);

  useEffect(() => {
    const changed = () => setFull(current());
    doc.addEventListener("fullscreenchange", changed);
    doc.addEventListener("webkitfullscreenchange", changed);
    changed();
    return () => {
      doc.removeEventListener("fullscreenchange", changed);
      doc.removeEventListener("webkitfullscreenchange", changed);
    };
  }, []);

  const standard = typeof root.requestFullscreen === "function" && typeof doc.exitFullscreen === "function" && doc.fullscreenEnabled !== false;
  const webkit = typeof root.webkitRequestFullscreen === "function" && typeof doc.webkitExitFullscreen === "function" && doc.webkitFullscreenEnabled !== false;
  if (!standard && !webkit) return null;

  const label = t(full ? "sidebar.exit_fullscreen" : "sidebar.enter_fullscreen");
  const toggle = () => {
    try {
      const result = current()
        ? doc.fullscreenElement ? doc.exitFullscreen() : doc.webkitExitFullscreen?.()
        : standard ? root.requestFullscreen() : root.webkitRequestFullscreen?.();
      void Promise.resolve(result).catch(() => {});
    } catch {
      // Browsers may reject fullscreen requests even when they advertise the API.
    }
  };

  return (
    // ui-placement-ok: renders the projected sidebar fullscreen action
    <button
      type="button"
      data-sidebar-fullscreen-btn
      data-ui-placement={placementId}
      aria-label={label}
      aria-pressed={full}
      title={label}
      onClick={toggle}
      className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-2 transition-[background-color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96]"
    >
      <Icon name={full ? "collapse" : "expand"} size={15} stroke={1.8} />
    </button>
  );
}
