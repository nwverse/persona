// A Persona conversation's menu in the sidebar (matching iOS AssistantSidebar):
// - Non-main conversations: pin/unpin as direction leader, Rename…, Archive, Copy session ID, Delete, and End… while live.
// - Main conversation: capability-gated Compact context, Clear context, and New main chat… (matching iOS MainConversationMenu),
//   plus Copy session ID and End… while live; never made a leader, renamed, archived, or deleted.
// - Built-in background supervisor (#5082, lib/background-supervisor.ts): only Copy session ID.
import { api, enc, errorText, sessionPath } from "../lib/api";
import { COMPACT_REQUESTED_EVENT, compactBody, compactPath } from "../lib/compaction";
import { sessionTitle } from "../lib/format";
import { clearMainContext } from "../lib/main-clear";
import { refreshAssistant, setConversationArchived } from "../lib/store";
import type { Session } from "../lib/types";
import { copyText, toast, type MenuItem, type ToastAction } from "../ui/atoms";
import { t } from "../i18n";

/** What the hub does for the menu; tests swap it. */
export interface ConversationMenuDeps {
  rename: (s: Session, title: string) => Promise<unknown>;
  archive: (s: Session) => Promise<unknown>;
  unarchive: (s: Session) => Promise<unknown>;
  end: (s: Session) => Promise<unknown>;
  refresh: () => Promise<unknown>;
  /** Makes the conversation a direction leader or ends it, on the hub for every device. */
  lead: (s: Session, on: boolean) => Promise<unknown>;
  /** Compacts the conversation's context on the hub. */
  compact?: (s: Session) => Promise<unknown>;
  /** Clears the main conversation's context in place on the hub. */
  clearMain?: (s: Session) => Promise<unknown>;
  copy: (text: string) => unknown;
  notify: (text: string, tone: "ok" | "error", action?: ToastAction) => void;
  /** The user's Mark as read (#7356); the store's when not given. */
  markRead?: (s: Session) => void;
  /** Optimistically marks the live session row archived/restored so the sidebar
   *  drops it before the WS sessions push arrives (#26006). */
  setArchived?: (s: Session, archived: boolean) => void;
}

export const conversationMenuDeps: ConversationMenuDeps = {
  rename: (s, title) => api(`${sessionPath(s.machine_id, s.session_id)}/rename`, { method: "POST", json: { title } }),
  archive: (s) => api(`/assistant/conversations/${enc(s.session_id)}/archive`, { method: "POST", json: {} }),
  unarchive: (s) => api(`/assistant/conversations/${enc(s.session_id)}/unarchive`, { method: "POST", json: {} }),
  end: (s) => api(`${sessionPath(s.machine_id, s.session_id)}/close`, { method: "POST" }),
  refresh: () => refreshAssistant(),
  lead: (s, on) => api(`/assistant/directions/${enc(s.session_id)}/${on ? "make" : "end"}`, { method: "POST", json: {} }),
  compact: async (s) => {
    await api(compactPath(s.session_id), { method: "POST", json: compactBody(s.machine_id) });
    if (typeof window !== "undefined") {
      window.dispatchEvent(new CustomEvent(COMPACT_REQUESTED_EVENT, { detail: { mid: s.machine_id, sid: s.session_id } }));
    }
  },
  clearMain: (s) => clearMainContext(s.session_id),
  copy: copyText,
  notify: (...args) => toast(...args),
  setArchived: (s, archived) => setConversationArchived(s.machine_id, s.session_id, archived),
};

const reread = (deps: ConversationMenuDeps) => void deps.refresh().catch(() => {});

async function undoArchive(s: Session, title: string, deps: ConversationMenuDeps) {
  try {
    await deps.unarchive(s);
    deps.setArchived?.(s, false);
    deps.notify(t("conversation-menu.unarchived", { title }), "ok");
  } catch (e) {
    deps.notify(t("conversation-menu.undo_failed", { error: errorText(e) }), "error");
  }
  reread(deps);
}

/** Archive is the same reversible action in a sidebar row and the open conversation's title menu (#6565). */
export function conversationArchiveItem(s: Session, deps: ConversationMenuDeps = conversationMenuDeps): MenuItem {
  const title = sessionTitle(s);
  return (
    // ui-placement-ok: rendered through projected sidebar-conversation-menu and chat-header placements
    {
    key: "archive",
    label: t("conversation-menu.archive"),
    icon: "archive",
    onSelect: async () => {
      try {
        await deps.archive(s);
        // Mark the live row immediately: refreshAssistant() drops the archived
        // conversation from the assistant snapshot, but the WS sessions list can
        // lag and would otherwise re-inject the stale row into Recent (#26006).
        deps.setArchived?.(s, true);
        // Undo puts it back as it was (an open conversation stays open: its page reads the machine's sessions)
        deps.notify(t("conversation-menu.archived", { title }), "ok", { label: t("conversation-menu.undo"), run: () => void undoArchive(s, title, deps) });
      } catch (e) {
        deps.notify(errorText(e), "error");
      }
      reread(deps);
    },
  });
}

export interface ConversationMenuOptions {
  main: boolean;
  leader?: boolean;
  builtIn?: boolean;
  canDelete?: boolean;
  onDelete?: () => void;
  onMoveToDirection?: () => void;
  canCompact?: boolean;
  canClearMain?: boolean;
  canNewMain?: boolean;
  clearingMain?: boolean;
  onNewMain?: () => void;
}

/** Context actions shared by the header and sidebar. The sidebar keeps the menu owner mounted to host the dialog. */
export function assistantContextItems(
  s: Session,
  o: Pick<ConversationMenuOptions, "canCompact" | "canClearMain" | "canNewMain" | "clearingMain" | "onNewMain">,
  keepMenuOpen: boolean,
  deps: ConversationMenuDeps = conversationMenuDeps,
): MenuItem[] {
  const compacting = s.compaction?.state === "running";
  const compactAction = deps.compact ?? conversationMenuDeps.compact!;
  const clearMainAction = deps.clearMain ?? conversationMenuDeps.clearMain!;
  return [
    ...(o.canCompact
      ? [
          // ui-placement-ok: projected through core/navigation.conversation-compact in sidebar menu
          {
          key: "compact",
          label: compacting ? t("assistant-assistantchat.compacting") : t("assistant-assistantchat.compact"),
          icon: "layers" as const,
          disabled: compacting,
          onSelect: async () => {
            try {
              await compactAction(s);
            } catch (e) {
              deps.notify(t("assistant-assistantchat.compact_start_failed", { error: errorText(e) }), "error");
            }
          },
        }]
      : []),
    ...(o.canClearMain
      ? [
          // ui-placement-ok: projected through core/navigation.conversation-clear in sidebar menu
          {
          key: "clear",
          label: t("assistant-assistantchat.clear"),
          icon: "retry" as const,
          disabled: Boolean(o.clearingMain),
          onSelect: () => clearMainAction(s),
        }]
      : []),
    ...(o.canNewMain && o.onNewMain
      ? [
          // ui-placement-ok: projected through core/navigation.conversation-new-main in sidebar menu
          {
          key: "newmain",
          label: t("assistant-assistantchat.new_main_ellipsis"),
          icon: "compose" as const,
          keepOpen: keepMenuOpen,
          disabled: Boolean(o.clearingMain),
          onSelect: o.onNewMain,
        }]
      : []),
  ];
}

const MAIN_CONTEXT_KEYS = new Set(["compact", "clear", "newmain"]);

/** Group main-chat sidebar menu context controls + prior mains under Context and copy actions under Developer (#30048).
 *  Pinned placement entries remain top-level without duplication. */
export function groupMainSidebarMenu(
  items: readonly MenuItem[],
  pinnedKeys: ReadonlySet<string>,
  priorMains: readonly MenuItem[],
  priorMainsLoading = false,
): MenuItem[] {
  const contextControls: MenuItem[] = [];
  const developerItems: MenuItem[] = [];
  const out: MenuItem[] = [];
  let contextSlot = -1;
  let developerSlot = -1;

  for (const item of items) {
    if (MAIN_CONTEXT_KEYS.has(item.key) && !pinnedKeys.has(item.key)) {
      if (contextSlot < 0) contextSlot = out.length;
      contextControls.push({ ...item, divider: false });
      continue;
    }
    if (item.key === "copy" && !pinnedKeys.has(item.key)) {
      if (developerSlot < 0) developerSlot = out.length;
      developerItems.push({ ...item, divider: false });
      continue;
    }
    out.push(item);
  }

  const priorRows = priorMains.map((item) => ({ ...item, divider: false }));
  const priorSection: MenuItem[] = priorRows.length
    ? [
        { key: "section:previous-main-chats", label: t("assistant-assistantchat.previous_main_chats"), heading: true, divider: contextControls.length > 0, onSelect: () => {} },
        ...priorRows,
      ]
    : priorMainsLoading
      ? [{ key: "former-main-loading", label: t("common.loading"), note: true, divider: contextControls.length > 0, onSelect: () => {} }]
      : [];
  const contextChildren = [...contextControls, ...priorSection];

  const contextItem: MenuItem | null = contextChildren.length
    ? { key: "context", label: t("assistant-assistantchat.context_menu"), icon: "layers", children: contextChildren, onSelect: () => {} }
    : null;
  const developerItem: MenuItem | null = developerItems.length
    ? { key: "developer", label: t("agentmenus.developer"), icon: "code", children: developerItems, onSelect: () => {} }
    : null;

  if (developerItem) {
    const at = developerSlot >= 0 ? developerSlot : out.findIndex((item) => item.key === "end");
    const insertAt = at >= 0 ? at : out.length;
    out.splice(insertAt, 0, { ...developerItem, divider: insertAt > 0 });
    if (contextSlot > insertAt) contextSlot++;
  }
  if (contextItem) {
    const devIdx = out.findIndex((item) => item.key === "developer");
    const endIdx = out.findIndex((item) => item.key === "end");
    const fallback = devIdx >= 0 ? devIdx : endIdx >= 0 ? endIdx : out.length;
    const insertAt = contextSlot >= 0 ? contextSlot : fallback;
    out.splice(insertAt, 0, { ...contextItem, divider: insertAt > 0 });
  }

  if (out[0]?.divider) out[0] = { ...out[0], divider: false };
  return out;
}
