// The chat header's reading-width toggle (ui/look.ts): one press cycles focus → comfort → wide. Its own chunk, like the
// header's other lazy controls, so the first screen does not carry its words; Settings › Appearance has the same choice.
import { useSyncExternalStore } from "react";
import { catalogSnapshot, subscribeCatalogs, t } from "../../i18n";
import { IconButton } from "../../ui/atoms";
import { cycleChatWidth, useChatWidth } from "../../ui/look";

export function ChatWidthToggle() {
  // These words come with the rest of the catalog, after the first screen: draw again when it arrives.
  useSyncExternalStore(subscribeCatalogs, catalogSnapshot, catalogSnapshot);
  const width = useChatWidth();
  // ui-placement-ok: desktop-only local chat reading-width preference toggle
  return (
    <IconButton
      icon="columns"
      label={t("ui-look.chat_width_toggle", { width: t(`ui-look.chat_width_${width}`) })}
      onClick={() => cycleChatWidth()}
      active={width !== "comfort"}
      className="hidden lg:flex"
      testId="chat-width-toggle"
    />
  );
}
