// The live screen as a page of its own (#14404; docs/extensions/computer-use.md "Page: `/screen/<machine id>`"): what
// main.tsx draws for /screen/<machine>, with no sign-in flow and no sidebar, through the module host's `standalonePages`.
// It runs before App loads, so the token the app put in the fragment is taken out of the address bar here, before App
// could take it for a sign-in (screen.ts). The build preloads this file and lets it load without waiting for the rest
// of the catalog (vite.config.ts): what it imports statically reads only the first screen's strings and the module's.
import { createElement, type ReactElement } from "react";
import { getToken } from "../../lib/api";
import { FileDrop } from "./FileDrop";
import { screenTarget } from "./screen";
import { ScreenView } from "./ScreenView";

export function screenStandalone(address: string): ReactElement | null {
  const { target, rest } = screenTarget(address);
  if (!target) return null;
  window.history.replaceState(window.history.state, "", rest); // the app's token leaves the address bar
  const view = createElement(ScreenView, { target });
  // Dropping files (#49407) is the browser's own page only, never an embedded one (an app's web view, the chat's side
  // panel or any other frame, also reloaded after its #panel=1 left the address), and only as the signed-in browser:
  // the upload goes with its token.
  // An app's web view is also told by its bridge (screen.ts toApp): reloaded, its #embed=1 is gone.
  const app = window as unknown as { webkit?: { messageHandlers?: { screen?: unknown } }; personaScreenAndroid?: unknown };
  if (target.embedded || target.panel || window.self !== window.top || app.personaScreenAndroid || app.webkit?.messageHandlers?.screen || !target.token || target.token !== getToken()) return view;
  return createElement(FileDrop, { target, children: view });
}
