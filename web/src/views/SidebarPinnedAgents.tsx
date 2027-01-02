// The pinned Agents on their own, under Persona chats, while the Agents section is hidden by default (#52237): a pin says
// the user wants that Agent at hand, so it stays when the rest of the list is out of sight. The rows, their order and
// their menu are the Agents list's Pinned group's, from the same sessions it lists (archived, hidden and snoozed ones
// stay out, as do another assistant's, and those not running in the running-only look). The list's Filter and quick
// filters stay its own: what clears them is in the list. Loaded off the first screen (SidebarPinnedAgentsSlot.tsx).
import { memo, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { omitListedBotHomes } from "../lib/agent-bot";
import { withoutBotmux } from "../lib/agent-filter";
import { useAgentRowStyle, useBotmuxHidden } from "../lib/agents-display";
import { credentialOwner, subscribeCredentialOwner } from "../lib/api";
import { useScoped } from "../lib/current-assistant";
import { UI_PLACEMENTS_FEATURE } from "../lib/early-contract";
import { runningNow, useActiveAgentsView } from "../lib/looks";
import { machineWithHub } from "../lib/mesh";
import { pinnedSessions } from "../lib/pins";
import { isSessionSnoozed } from "../lib/session-snooze";
import { useAgentSessions, useFullAgentSessions } from "../lib/sessions";
import { isSidebarAgent } from "../lib/sidebar-agent";
import { useSidebarLocateContext, type LocateAvailability } from "../lib/sidebar-locate";
import { useStore } from "../lib/store";
import { heldAsWorking } from "../lib/supervisor-held";
import type { Session } from "../lib/types";
import { publicStore, usePublicUIPlacements, usePublicUIPlacementsReadOnly } from "../lib/ui-placements-client";
import { useNow } from "../ui/atoms";
import type { MenuAt } from "../ui/menu-model";
import { focusables } from "../ui/overlay";
import { useSidebarBotHomes } from "./agents/bot-homes";
import { AgentRowMenu } from "./AgentMenus";
import { DeleteSessionDialog, RenameDialog, SnoozeSessionDialog } from "./chat/SessionDialogs";
import { lazyDialog } from "./LazyOverlay";
import { useSidebarRows } from "./sidebar-rows-surface";
import { useSidebarTerminalGrace } from "./sidebar-terminal-grace";
import { rowKey, type GoFn, type RegFn, type RowMenuFn } from "./SidebarParts";
import { SidebarGroup } from "./SidebarSection";
import { groupFill } from "./SidebarTree";
import { WindowedRows } from "./WindowedRows";

const LinkTodoDialog = memo(lazyDialog(() => import("./LinkTodoDialog").then((m) => m.LinkTodoDialog)));

export interface SidebarPinnedAgentsProps {
  /** Whether the section is drawn. Without it only what was opened from a row stays, until it closes. */
  shown: boolean;
  /** Whether a row's menu, or a dialog opened from it, is open. */
  onOpen: (open: boolean) => void;
  /** The locate whose row is drawn, or 0 once it no longer is. */
  onSeen: (request: number) => void;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
}

/** Whether the hub's layout, which can hide the Agents section, leaves the pinned Agents to be drawn: "pending" until it
 *  is read, each time there is another to read (the hub, the sign-in or the form it is asked for changed), and "none"
 *  when it cannot be read for now. A hub that says it has no layouts hides nothing. */
function useLayoutKnown(): "known" | "pending" | "none" {
  const layout = usePublicUIPlacements();
  const readOnly = usePublicUIPlacementsReadOnly();
  const online = useStore((s) => s.conn === "online");
  const hasLayouts = useStore((s) => s.features.includes(UI_PLACEMENTS_FEATURE));
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  // A hub that said so and was lost since still has none, until the page is back online with one that has layouts.
  const none = readOnly === "unsupported" || (readOnly === "not_ready" && publicStore.bare === owner && !(hasLayouts && online));
  if (layout !== undefined || none) return "known";
  return online && readOnly === "not_ready" ? "pending" : "none";
}

/** The pinned Agents the sidebar's Agents list would show, in pin order, and where the one a locate asks for (`at`) is:
 *  among them, left out by what the list is set to show, missing, or not known while the page's first read or the list's
 *  is out. */
function useSidebarPinnedAgents(on: boolean, at: { machineId: string; sessionId: string } | undefined): { pinned: Session[]; found: LocateAvailability } {
  const first = useAgentSessions();
  // a hub that pages its list sends only the first rows by itself, and a pin can be past them: the complete list has it,
  // read once the first screen is in. Until then (or if that read fails) the pins among the first rows show. Pins whose
  // Agents are all gone cost that shared read and draw nothing.
  const full = useFullAgentSessions(on, true);
  const listed = useScoped(full.loaded ? full.sessions : first);
  const loaded = useStore((s) => s.loaded);
  const pins = useStore((s) => s.pins);
  const machines = useStore((s) => s.machines);
  const interactions = useStore((s) => s.interactions);
  const botHomeKeys = useSidebarBotHomes(true);
  const botmuxHidden = useBotmuxHidden();
  const runningOnly = useActiveAgentsView();
  const own = useMemo(() => omitListedBotHomes(pinnedSessions(listed, pins).filter(isSidebarAgent), botHomeKeys), [listed, pins, botHomeKeys]);
  const kept = useMemo(() => heldAsWorking(withoutBotmux(own, botmuxHidden), interactions), [own, botmuxHidden, interactions]);
  const { sessions } = useSidebarTerminalGrace(kept, machines, false);
  const rows = useMemo(() => (runningOnly ? runningNow(sessions, machines) : sessions), [runningOnly, sessions, machines]);
  useNow(30_000, rows.some((s) => Boolean(s.snoozed_until))); // a snooze that runs out brings its row back
  const pinned = rows.filter((s) => !isSessionSnoozed(s));
  const has = (list: Session[]) => list.some((s) => s.machine_id === at?.machineId && s.session_id === at.sessionId);
  const found = has(pinned) ? "present" : !loaded ? "pending" : has(own) && !has(rows) ? "hidden-by-filter" : has(listed) || full.loaded || full.error ? "missing" : "pending";
  return { pinned, found };
}

/** Where the keyboard goes if the row `anchor` is in leaves the list: the sidebar's next control, or the one before. */
function besideRow(anchor: HTMLElement): HTMLElement[] {
  const all = focusables(anchor.closest<HTMLElement>("[data-row-scroller]") ?? anchor);
  const after = (el: HTMLElement) => Boolean(anchor.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING);
  return [...all.filter(after), ...all.filter((el) => !after(el)).reverse()];
}

export function SidebarPinnedAgents({ shown: wanted, onOpen, onSeen, reg, hover, activeKey, go }: SidebarPinnedAgentsProps) {
  const layout = useLayoutKnown();
  const shown = wanted && layout === "known";
  const { request, report } = useSidebarLocateContext();
  const { pinned, found } = useSidebarPinnedAgents(shown, request?.session);
  // A locate waits for the layout and the list (SidebarPinnedAgentsSlot ends one that waits too long). Its row, once
  // drawn, is scrolled to by the sidebar (useSidebarGlide); `activeKey` is its key meanwhile, so a long list draws it.
  const located = layout === "known" ? found : layout === "none" ? "missing" : layout;
  useEffect(() => {
    if (!wanted || !request?.session) return;
    report(request.id, located);
    if (located !== "present") return;
    onSeen(request.id);
    return () => onSeen(0);
  }, [wanted, request, report, located, onSeen]);
  const machines = useStore((s) => s.machines);
  const rowStyle = useAgentRowStyle();
  const { SessionRow, InGroupFill } = useSidebarRows();
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; readSource?: () => Session | undefined } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [snoozing, setSnoozing] = useState<Session | null>(null);
  const [linking, setLinking] = useState<Session>();
  const closeLinking = useCallback(() => setLinking(undefined), []);
  const openedFrom = useRef<{ anchor: HTMLElement; beside: HTMLElement[] }>(null);
  // the ⋯ toggles the menu, as in the Agents list
  const onRowMenu = useCallback<RowMenuFn>((s, anchor, at, readSource) => {
    openedFrom.current = { anchor, beside: besideRow(anchor) };
    setRowMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, readSource }));
  }, []);
  // a row that leaves (unpinned on another device) takes its menu with it; a dialog stays until it is closed
  if (rowMenu && !(shown && pinned.some((s) => rowKey(s) === rowKey(rowMenu.s)))) setRowMenu(null);
  const open = Boolean(rowMenu || renaming || deleting || snoozing || linking);
  useEffect(() => {
    onOpen(open);
    const from = openedFrom.current;
    if (open || !from) return;
    openedFrom.current = null;
    // the row to give the focus back to is gone, and the focus with it
    if (!from.anchor.isConnected && document.activeElement === document.body) from.beside.find((el) => el.isConnected)?.focus({ preventScroll: true });
  }, [open, onOpen]);
  return (
    <>
      {shown && pinned.length > 0 && (
        // a rule over it and the heading's box, as the Agents section's; its AGENTS_TITLE is written out, as an import of it
        // would put the constant on the first screen
        <div data-sidebar-pinned-agents className="mt-4 border-t border-line pt-2">
          <SidebarGroup className="mt-1" heading={<div className="flex sidebar-heading items-center px-2 pb-1"><span className="min-w-0 flex-1 text-base font-semibold text-ink truncate">{t("agentspage.pinned_title")}</span></div>}>
            <InGroupFill.Provider value={rowStyle !== "cards"}>
              <div className={groupFill(rowStyle)}>
                <WindowedRows items={pinned} holds={(s) => rowKey(s) === activeKey} render={(s) => {
                  const k = rowKey(s);
                  return <SessionRow key={k} s={s} k={k} reg={reg} hover={hover} active={activeKey === k} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />;
                }} />
              </div>
            </InGroupFill.Provider>
          </SidebarGroup>
        </div>
      )}
      {rowMenu && <AgentRowMenu s={rowMenu.s} readSource={rowMenu.readSource} anchor={rowMenu.anchor} at={rowMenu.at} onClose={() => setRowMenu(null)} onRename={setRenaming} onDelete={setDeleting} onCustomSnooze={setSnoozing} onLinkTodo={setLinking} />}
      {renaming && <RenameDialog open session={renaming} onClose={() => setRenaming(null)} />}
      {deleting && <DeleteSessionDialog open session={deleting} machineName={machineWithHub(deleting.machine_id, machines)} onClose={() => setDeleting(null)} />}
      {snoozing && <SnoozeSessionDialog open session={snoozing} onClose={() => setSnoozing(null)} />}
      <LinkTodoDialog open={Boolean(linking)} session={linking} onClose={closeLinking} />
    </>
  );
}
