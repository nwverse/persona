import { useMemo, useRef } from "react";
import { t } from "../../i18n";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { clipboardHtml, copyRichClipboard } from "../../ui/richClipboard";
import { parseAutomatedNotice } from "../chat/automated-notice";
import AutomatedNoticeCard, { summarizeAutomatedNotice } from "../chat/AutomatedNoticeCard";

/** Render the full hand-off and its copy control when the reader expands the sent message,
 *  or (with `preview`) a concise localized one-line preview for collapsed SentLine capsules. */
export default function SentText({ text, preview, fallback }: { text: string; preview?: boolean; fallback?: string }) {
  const body = useRef<HTMLDivElement>(null);
  const notice = useMemo(() => parseAutomatedNotice(text), [text]);
  if (preview) {
    const summary = notice ? summarizeAutomatedNotice(notice) : (fallback ?? "");
    return <>{summary ? `· ${summary}` : ""}</>;
  }
  if (notice) {
    return (
      <div data-testid="sent-detail" className="flex flex-col gap-2 px-3 pt-0.5 pb-2.5">
        <AutomatedNoticeCard text={text} notice={notice} showCopy />
      </div>
    );
  }
  const copyText = (e: React.MouseEvent) => {
    e.stopPropagation();
    if (body.current) void copyRichClipboard({ text, html: clipboardHtml(body.current) });
  };
  return (
    <div data-testid="sent-detail" className="flex flex-col gap-2 px-3 pt-0.5 pb-2.5">
      <div ref={body} className="min-w-0 text-ink select-text [overflow-wrap:anywhere]">
        <Markdown text={text} compact lineBreaks />
      </div>
      <button
        type="button"
        onClick={copyText}
        className="inline-flex items-center gap-1 self-start whitespace-nowrap text-xs font-semibold text-accent hover:underline"
      >
        <Icon name="copy" size={12} />
        {t("assistant-tasks.copy")}
      </button>
    </div>
  );
}
