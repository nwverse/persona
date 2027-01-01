import { EventEmitter } from "node:events";
import type { BaseWindow, BrowserWindow, WebContentsView } from "electron";

/** Tracks active flashFrame leases across views sharing a single host BaseWindow. */
const hostFlashCounts = new WeakMap<BaseWindow, number>();

/** Compatibility adapter for existing shell controllers: native window operations belong to the single host,
 * document operations and lifecycle events belong to the view. No BrowserWindow is created for a Hub. */
export function hubViewWindow(host: BaseWindow, view: WebContentsView): BrowserWindow {
  const events = new EventEmitter();
  let destroyed = false;
  let flashCount = 0;
  const isClosed = () => destroyed || host.isDestroyed() || view.webContents.isDestroyed();
  const releaseFlash = (count: number, swallowError: boolean) => {
    if (count <= 0) return;
    const next = Math.max(0, (hostFlashCounts.get(host) ?? 0) - count);
    if (next > 0) {
      hostFlashCounts.set(host, next);
      return;
    }
    hostFlashCounts.delete(host);
    if (host.isDestroyed()) return;
    if (swallowError) {
      try { host.flashFrame(false); } catch { /* Best-effort cleanup during teardown. */ }
    } else {
      host.flashFrame(false);
    }
  };
  const finalize = () => {
    if (destroyed) return;
    destroyed = true;
    try {
      const remaining = flashCount;
      flashCount = 0;
      releaseFlash(remaining, true);
      if (!host.isDestroyed()) {
        host.removeListener("closed", finalize);
        host.contentView.removeChildView(view);
      }
      // BaseWindow does not own WebContents lifetime. Never clearStorageData here.
      if (!view.webContents.isDestroyed()) {
        view.webContents.removeListener("destroyed", finalize);
        view.webContents.close({ waitForBeforeUnload: false });
      }
    } finally {
      events.emit("closed");
      events.removeAllListeners();
    }
  };
  if (host.isDestroyed() || view.webContents.isDestroyed()) {
    finalize();
  } else {
    host.once("closed", finalize);
    view.webContents.once("destroyed", finalize);
  }
  const local = {
    webContents: view.webContents,
    contentView: host.contentView,
    loadURL: (url: string) => view.webContents.loadURL(url),
    isDestroyed: isClosed,
    destroy: finalize,
    setVibrancy: (type: Parameters<BaseWindow["setVibrancy"]>[0]) => {
      if (!isClosed() && view.getVisible()) host.setVibrancy(type);
    },
    setBackgroundColor: (color: string) => {
      if (isClosed()) return;
      view.setBackgroundColor(color);
      if (view.getVisible()) host.setBackgroundColor(color);
    },
    flashFrame: (flag: boolean) => {
      if (flag) {
        if (isClosed()) return;
        flashCount++;
        hostFlashCounts.set(host, (hostFlashCounts.get(host) ?? 0) + 1);
        try {
          host.flashFrame(true);
        } catch (error) {
          if (flashCount > 0) {
            flashCount--;
            const after = Math.max(0, (hostFlashCounts.get(host) ?? 0) - 1);
            if (after === 0) hostFlashCounts.delete(host);
            else hostFlashCounts.set(host, after);
          }
          throw error;
        }
        if (isClosed() && flashCount > 0) {
          const remaining = flashCount;
          flashCount = 0;
          releaseFlash(remaining, true);
        }
        return;
      }
      if (flashCount === 0) return;
      flashCount--;
      releaseFlash(1, false);
    },
  };
  // The adapter deliberately presents the existing BrowserWindow controller contract. Only host APIs actually
  // used by shell controllers are delegated; WebContents and events above always remain scoped to this view.
  return new Proxy(events, {
    get(target, key) {
      if (key in local) return local[key as keyof typeof local];
      if (key in target) {
        const value = Reflect.get(target, key);
        return typeof value === "function" ? value.bind(target) : value;
      }
      const value = Reflect.get(host, key);
      return typeof value === "function" ? value.bind(host) : value;
    },
  }) as unknown as BrowserWindow;
}
