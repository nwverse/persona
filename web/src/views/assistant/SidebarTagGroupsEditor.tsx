// Loaded only when the user opens "Pin tag groups" in the sidebar so the first-screen bundle stays lean.
// Reuses the shared `assistant.conversation_tag_filters` hub write and tag validation rules.
import { useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { TAG_FILTERS_MAX } from "../../lib/conversation-tag-filters";
import { saveConversationTagFilters } from "../../lib/conversation-tag-filters-save";
import { availableConversationTags, movePinnedTag, pinnedConversationTags, togglePinnedTag } from "../../lib/conversation-tag-groups";
import { composing } from "../../lib/send-history";
import type { Session } from "../../lib/types";
import { Button, cx, IconButton, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { normalizeTags, TAG_MAX_LENGTH } from "./conversations";
import { inputClass } from "./parts";

export interface SidebarTagGroupsEditorProps {
  filters: readonly string[] | null | undefined;
  chats: readonly Pick<Session, "tags">[];
  customized: boolean;
  onClose: () => void;
}

export function SidebarTagGroupsEditor({ filters, chats, customized, onClose }: SidebarTagGroupsEditorProps) {
  const [draft, setDraft] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const pinned = useMemo(() => pinnedConversationTags(filters), [filters]);
  const available = useMemo(() => availableConversationTags(chats), [chats]);
  const suggestions = useMemo(() => available.filter((tag) => !pinned.includes(tag)), [available, pinned]);

  const save = async (next: string[] | null): Promise<boolean> => {
    if (busy) return false;
    setBusy(true);
    setError("");
    try {
      await saveConversationTagFilters(next);
      return true;
    } catch (e) {
      toast(t("conversation-tag-filters.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setBusy(false);
    }
  };

  const add = async () => {
    const tag = draft.trim();
    if (!tag || busy) return;
    if (Array.from(tag).length > TAG_MAX_LENGTH) {
      setError(t("conversation-tag-filters.too_long", { max: TAG_MAX_LENGTH }));
      return;
    }
    if (pinned.includes(tag)) {
      setDraft("");
      setError("");
      return;
    }
    if (pinned.length >= TAG_FILTERS_MAX) {
      setError(t("conversation-tag-filters.count_limit", { max: TAG_FILTERS_MAX }));
      return;
    }
    if (await save(normalizeTags([...pinned, tag]))) setDraft("");
  };

  return (
    <div data-sidebar-tag-groups-editor className="mb-1.5 rounded-control border border-line bg-inset p-2">
      <div className="mb-1.5 flex items-center gap-1">
        <span className="min-w-0 flex-1 truncate text-submeta font-semibold text-ink-2">
          {t("conversation-tag-filters.sidebar_title")}
        </span>
        <Button size="sm" tone="primary" disabled={busy} onClick={onClose}>
          {t("conversation-tag-filters.done")}
        </Button>
      </div>

      {pinned.length > 0 ? (
        <ul className="mb-2 flex flex-col gap-1">
          {pinned.map((tag, index) => (
            <li key={tag} className="flex items-center gap-1 rounded-chip bg-surface px-1.5 py-0.5 text-label text-ink">
              <Icon name="tag" size={11} stroke={2} className="shrink-0 text-ink-3" />
              <span className="min-w-0 flex-1 truncate">{tag}</span>
              {pinned.length > 1 && (
                <>
                  <IconButton
                    icon="up"
                    size={20}
                    iconSize={11}
                    label={t("conversation-tag-filters.move_up", { tag })}
                    disabled={busy || index === 0}
                    onClick={() => void save(movePinnedTag(pinned, tag, -1))}
                    className="touch-hit"
                  />
                  <IconButton
                    icon="arrowDown"
                    size={20}
                    iconSize={11}
                    label={t("conversation-tag-filters.move_down", { tag })}
                    disabled={busy || index === pinned.length - 1}
                    onClick={() => void save(movePinnedTag(pinned, tag, 1))}
                    className="touch-hit"
                  />
                </>
              )}
              <IconButton
                icon="x"
                size={20}
                iconSize={11}
                label={t("conversation-tag-filters.remove", { tag })}
                disabled={busy}
                onClick={() => void save(togglePinnedTag(pinned, tag))}
                className="touch-hit"
              />
            </li>
          ))}
        </ul>
      ) : (
        <p className="mb-2 text-submeta leading-snug text-ink-3">{t("conversation-tag-filters.sidebar_hint")}</p>
      )}

      {suggestions.length > 0 && (
        <div className="mb-2">
          <div className="mb-1 text-submeta text-ink-3">{t("conversation-tag-filters.sidebar_available")}</div>
          <div className="flex flex-wrap gap-1">
            {suggestions.map((tag) => (
              <button
                key={tag}
                type="button"
                disabled={busy}
                aria-label={t("conversation-tag-filters.pin_tag", { tag })}
                onClick={() => {
                  if (pinned.length >= TAG_FILTERS_MAX) {
                    setError(t("conversation-tag-filters.count_limit", { max: TAG_FILTERS_MAX }));
                    return;
                  }
                  void save(togglePinnedTag(pinned, tag));
                }}
                className="touch-hit inline-flex h-6 max-w-full items-center gap-1 rounded-full bg-field px-2 text-submeta text-ink-2 transition-colors hover:bg-hover hover:text-ink disabled:opacity-50"
              >
                <Icon name="plus" size={10} stroke={2.2} className="shrink-0" />
                <span className="truncate">{tag}</span>
              </button>
            ))}
          </div>
        </div>
      )}

      <form
        className="flex items-center gap-1"
        onSubmit={(event) => {
          event.preventDefault();
          void add();
        }}
      >
        <input
          value={draft}
          disabled={busy}
          onChange={(event) => {
            setDraft(event.target.value);
            setError("");
          }}
          onKeyDown={(event) => {
            if (event.key === "Enter" && !composing(event.nativeEvent)) {
              event.preventDefault();
              void add();
            }
          }}
          placeholder={t("conversation-tag-filters.placeholder")}
          aria-label={t("conversation-tag-filters.placeholder")}
          className={cx(inputClass, "h-7 min-w-0 flex-1 px-2 text-label")}
        />
        <IconButton
          icon="plus"
          size={28}
          iconSize={13}
          label={t("conversation-tag-filters.add")}
          disabled={busy || !draft.trim()}
          onClick={() => void add()}
          className="touch-hit shrink-0"
        />
      </form>

      {error && <p role="alert" className="mt-1.5 text-submeta text-red">{error}</p>}

      {customized && (
        <div className="mt-1.5 flex justify-end">
          <Button size="sm" tone="quiet" disabled={busy} onClick={() => void save(null)}>
            {t("conversation-tag-filters.reset")}
          </Button>
        </div>
      )}
    </div>
  );
}

export default SidebarTagGroupsEditor;
