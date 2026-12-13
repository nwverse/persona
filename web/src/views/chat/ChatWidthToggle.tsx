import { t } from "../../i18n";
import { Dialog } from "../../ui/atoms";
import { ChatWidthRows } from "../settings/LookSettings";

export const chatWidthLabel = () => t("settings-ui-layout.item_header_chat_width");

export function ChatWidthDialog({ onClose }: { onClose: () => void }) {
  return (
    <Dialog open title={chatWidthLabel()} onClose={onClose}>
      <ChatWidthRows />
    </Dialog>
  );
}
