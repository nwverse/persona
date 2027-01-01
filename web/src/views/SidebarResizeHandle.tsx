import { t } from "../i18n";
import { resetSidebarWidth, setSidebarWidth, SIDEBAR_MIN, sidebarWidth } from "../lib/layout";
import { ResizeHandle } from "../ui/ResizeHandle";
import { SIDEBAR_VAR } from "./SidebarResize";

/** The full sidebar's right-edge drag handle, loaded off the first screen (App.tsx). */
export function SidebarResizeHandle({ column, shown, room }: { column: string; shown: number; room: number }) {
  const draw = (w: number) => document.getElementById(column)?.style.setProperty(SIDEBAR_VAR, `${w}px`);
  return (
    <ResizeHandle
      edge="right"
      value={shown}
      min={SIDEBAR_MIN}
      max={sidebarWidth(Infinity, room)}
      onResize={draw}
      onCommit={setSidebarWidth}
      onReset={resetSidebarWidth}
      label={t("sidebar.resize_label")}
      title={t("sidebar.resize_title")}
      controls={column}
      className="hidden lg:flex"
    />
  );
}
