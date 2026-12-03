// Android's file chooser callback has no frame origin. Tag the actual top-level input before
// Chromium builds its chooser parameters so embedded previews cannot claim the user's selection.
import { installSpaceProFileSave } from "./spacepro-file-save";
type Pick = { id: string; input: HTMLInputElement; href: string; claimed: boolean };

declare global {
  interface Window {
    __personaSpaceProFileInput?: (id: string, finish: boolean) => boolean;
  }
}

export function installSpaceProFileInput(): void {
  if (window !== window.top || !location.hostname.endsWith(".persona.localhost") || window.__personaSpaceProFileInput) return;
  installSpaceProFileSave();
  let pending: Pick | undefined;

  window.__personaSpaceProFileInput = (id, finish) => {
    const pick = pending;
    if (!pick || pick.id !== id || !pick.input.isConnected || pick.href !== location.href) return false;
    if (pick.claimed !== finish) return false;
    if (finish) pending = undefined;
    else pick.claimed = true;
    return true;
  };

  document.addEventListener("click", (event) => {
    const input = event.target;
    if (!(input instanceof HTMLInputElement) || input.type !== "file" || !navigator.userActivation?.isActive) return;
    const id = crypto.randomUUID().replaceAll("-", "");
    const original = input.getAttribute("accept");
    const tagged = [original, `application/x-persona-pick-${id}`].filter(Boolean).join(",");
    pending = { id, input, href: location.href, claimed: false };
    input.accept = tagged;
    setTimeout(() => {
      if (input.accept !== tagged) return;
      if (original === null) input.removeAttribute("accept");
      else input.accept = original;
    }, 0);
  }, true);

  window.addEventListener("pagehide", () => { pending = undefined; });
  window.addEventListener("popstate", () => { pending = undefined; });
  window.addEventListener("hashchange", () => { pending = undefined; });
}
