// The side panel an extension opens from a conversation (docs/extensions/extensions.md "Opened from a conversation"),
// which the header offers at its placement core/conversation.extension-panels. It comes from the place list the
// sidebar already read, so drawing the entry asks nothing and starts no extension; the panel asks once it is opened.
import { useEffect } from "react";
import { useLoadedExtensionSlot } from "../../lib/extension-slots";
import type { UIConversation } from "../../lib/extension-wire";
import { otherManager } from "../../lib/manager-choice";
import { isExtensionPanel, toggleExtensionPanel, usePanel } from "../../lib/panel";
import { setShownConversation } from "../../lib/shown-conversation";
import { navIcon } from "../extensions/ExtensionSlots";

/** `conversation`: the one the header names; null when extensions are not told of it (not found, unlisted, Health). */
export function useConversationPanel(conversation: UIConversation | null, owner?: string) {
  const { kind = "", id = "", machine_id = "" } = conversation ?? {};
  useEffect(() => {
    setShownConversation(kind && id ? { kind, id, ...(machine_id ? { machine_id } : {}) } : null);
  }, [kind, id, machine_id]);
  const manager = otherManager(owner);
  const panel = usePanel();
  const places = useLoadedExtensionSlot("side_panel", manager).filter((place) => kind && place.conversations?.includes(kind));
  // One entry stands for them all: the open one, else the first the hub lists. The rest open from ⌘K.
  const place = places.find((p) => isExtensionPanel(panel, p.extension, p.id)) ?? places[0];
  return place && {
    title: place.title,
    glyph: navIcon(place.icon),
    shown: isExtensionPanel(panel, place.extension, place.id),
    toggle: () => toggleExtensionPanel(place.extension, place.id, manager),
  };
}
