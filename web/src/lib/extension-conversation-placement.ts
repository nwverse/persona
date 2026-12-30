import { useSyncExternalStore } from "react";
import { storePreference, subscribePreference } from "./labs";
import type { WebUIPlacementEntryID } from "./ui-placements-registry";
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import type { UIPlacementVisibility } from "./ui-placements-wire";
import { NARROW, useMedia } from "./viewport";

export const extensionConversationPlacement = {
  id: "core/navigation.extension-conversation" satisfies WebUIPlacementEntryID,
  defaults: { regular: "pinned", compact: "pinned" } satisfies Record<UIPlacementFormFactor, UIPlacementVisibility>,
} as const;

const key = "persona.labs.extension_conversation";
const listeners = new Set<() => void>();

export function discussionEnabled() {
  try { return localStorage.getItem(key) !== "0"; } catch { return true; }
}

export function subscribeDiscussion(listener: () => void) {
  return subscribePreference(key, listeners, () => listener());
}

export function setDiscussionEnabled(enabled: boolean) {
  return storePreference(key, enabled ? null : "0", listeners);
}

export function useDiscussionPlacement() {
  const enabled = useSyncExternalStore(subscribeDiscussion, discussionEnabled, () => true);
  const scope = useMedia(NARROW) ? "compact" : "regular";
  return enabled ? extensionConversationPlacement.defaults[scope] : "hidden";
}
