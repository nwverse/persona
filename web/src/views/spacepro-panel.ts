// Loaded only by the installed Android app, alongside startup translations.
import { restoreSpaceProDrafts } from "../lib/spacepro-drafts";
import { installSpaceProFileInput } from "../lib/spacepro-file-input";
import { isSpaceProGateway } from "../lib/spacepro-session";
import "./spacepro.css";

export async function prepareSpaceProPanel(): Promise<void> {
  document.documentElement.dataset.spaceproHost = "true";
  // Pairing belongs to Android; the workbench opens with that same session.
  if (location.pathname === "/login/device" && isSpaceProGateway()) history.replaceState(null, "", "/");
  installSpaceProFileInput();
  await restoreSpaceProDrafts();
}
