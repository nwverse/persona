// "Rewind…" in a Persona conversation's ⋯ menu: opens the list of turns (RewindDialog). Loaded when the menu opens.
import { useLayoutEffect, useMemo } from "react";
import { t } from "../../i18n";
import type { HeaderMenuItem } from "./fixed-chat-placements";

type RewindItem = HeaderMenuItem<"rewind">;

export default function RewindMenuItem({ onItem, onOpen }: { onItem: (items: RewindItem[]) => void; onOpen: () => void }) {
  const items = useMemo<RewindItem[]>(() => [
    // opens the turn list from the conversation's overflow menu
    { key: "rewind", label: t("chat-rewind-list.menu"), icon: "undo", onSelect: onOpen },
  ], [onOpen]);
  useLayoutEffect(() => {
    onItem(items);
    return () => onItem([]);
  }, [items, onItem]);
  return null;
}
