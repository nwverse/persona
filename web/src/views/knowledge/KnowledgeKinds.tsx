import { t } from "../../i18n";
import { KIND_TITLE, LIST_KINDS } from "../../lib/kb";
import { href, navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { cx } from "../../ui/atoms";
import { onPlainClick } from "./KBParts";

export const MEMORY_RECORDS_KIND = "memory";

export function useMemoryRecordsAvailable() {
  return useStore((s) => s.features.includes("memory_records"));
}

/** Knowledge's existing kind links, shared by the memory view. */
export function KnowledgeKinds({ kind }: { kind: string }) {
  const memory = useMemoryRecordsAvailable();
  const links = LIST_KINDS.map((k) => ({ kind: k as string, title: KIND_TITLE[k] }));
  if (memory) links.push({ kind: MEMORY_RECORDS_KIND, title: t("knowledge-memory-records.title") });
  return (
    <nav aria-label={t("knowledge-kblist.kinds")} className="flex min-w-0 flex-1 flex-wrap gap-1">
      {links.map((item) => {
        const on = item.kind === kind;
        const route = { name: "kb" as const, kind: item.kind };
        return (
          <a
            key={item.kind}
            aria-current={on ? "page" : undefined}
            href={href(route)}
            onClick={(e) => onPlainClick(e, () => navigate(route))}
            className={cx(
              "inline-flex h-7 items-center gap-1 whitespace-nowrap rounded-full px-2.5 text-tree-row font-medium transition-[background-color,color,transform] duration-150 active:scale-[0.96]",
              on ? "bg-ink text-surface" : "bg-field text-ink-2 hover:bg-hover-2 hover:text-ink",
            )}
          >
            {item.title}
          </a>
        );
      })}
    </nav>
  );
}
