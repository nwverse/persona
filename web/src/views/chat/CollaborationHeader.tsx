import { DisclosureHeader } from "../../ui/DisclosureSection";
import { t } from "../../i18n";

export function CollaborationHeader({
  name, running, failed, open, onToggle, meta, status,
}: {
  name: string;
  running: boolean;
  failed?: boolean;
  open: boolean;
  onToggle: () => void;
  meta?: string;
  status?: string;
}) {
  return (
    <DisclosureHeader open={open} onToggle={onToggle} chevron="end" chevronSize={14} className="touch-hit flex w-full min-w-0 items-center gap-1.5 rounded-control py-1 text-[length:var(--chat-secondary)] whitespace-nowrap text-ink-3 hover:text-ink-2">
      <span className="max-w-[52%] min-w-0 shrink-0 truncate text-accent-ink">@{name.replace(/^@/, "")}</span>
      <span aria-hidden>{" · "}</span>
      <span className="min-w-0 truncate">{status ?? t(failed ? "chat-lines.background_failed" : running ? "chat-lines.background_running" : "chat-lines.background_done")}</span>
      {meta && <span className="ml-auto min-w-0 truncate max-sm:hidden">{meta}</span>}
    </DisclosureHeader>
  );
}
