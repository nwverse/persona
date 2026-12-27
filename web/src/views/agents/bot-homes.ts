// Synchronous hook exposing which bot Home Chats currently have a row in the sidebar's Bots section (#42034).
import { useMemo, useSyncExternalStore } from "react";
import { botSourcesReady, getPersonalAgentsFilter, isOmittedBotHome, listedBotHomeKeys, subscribePersonalAgentsFilter } from "../../lib/agent-bot";
import { arrangeSessions, personalSessions, useAgentList, useAgentPrefs, useGoingIds } from "../../lib/agents";
import { sidebarRail, sidebarShown, useLayout } from "../../lib/layout";
import { SESSIONS_LIST_FEATURE } from "../../lib/session-list";
import { botRowKey, type SidebarLocateRequest } from "../../lib/sidebar-api";
import { getSession, useStore } from "../../lib/store";
import { NARROW, useMedia } from "../../lib/viewport";
import { usePagedListChunk } from "./paged-list";

const NO_BOT_HOMES: ReadonlySet<string> = new Set();

/** Chat row keys (`s:<mid>/<sid>`) currently shown in the sidebar's Bots section.
 *  `inSidebar`: true inside a mounted Sidebar/SidebarDerived/Peek (where PersonalAgents is rendered directly);
 *  false on standalone pages like `/agents` so collapsing or maximizing the desktop sidebar restores bot Home Chats. */
export function useSidebarBotHomes(inSidebar = true): ReadonlySet<string> {
  const narrow = useMedia(NARROW);
  const layout = useLayout();
  const layoutShown = inSidebar || narrow || (sidebarShown(layout) && !sidebarRail(layout));
  const pageable = useStore((s) => s.features.includes(SESSIONS_LIST_FEATURE));
  const { sessions, loaded: answered, sources } = useAgentList();
  const readySources = botSourcesReady(sources);
  const chunk = usePagedListChunk(pageable && answered && readySources);
  const bounded = pageable && chunk === "in";
  const page = useSyncExternalStore(personalSessions.subscribe, personalSessions.getSnapshot, personalSessions.getSnapshot);
  const going = useGoingIds();
  const prefs = useAgentPrefs();
  const filter = useSyncExternalStore(subscribePersonalAgentsFilter, getPersonalAgentsFilter, getPersonalAgentsFilter);
  return useMemo(() => {
    if (!layoutShown || !answered || !readySources || (pageable && chunk === "coming")) return NO_BOT_HOMES;
    if (bounded) {
      if (!page.loaded) return NO_BOT_HOMES;
      const rows = filter.ids ? page.rows.filter((s) => filter.ids!.has(s.id)) : page.rows;
      return listedBotHomeKeys({ layoutShown: true, loaded: true, sources, rows, going });
    }
    const active = going.size ? sessions.filter((s) => !going.has(s.id)) : sessions;
    if (!active.length) return NO_BOT_HOMES;
    const rows = arrangeSessions(active, prefs, filter.query).flatMap((g) => g.sessions);
    return listedBotHomeKeys({ layoutShown: true, loaded: true, sources, rows });
  }, [layoutShown, answered, readySources, pageable, chunk, bounded, page.loaded, page.rows, filter.ids, filter.query, sources, going, sessions, prefs]);
}

/** Whether any known Agent session in the store is currently omitted as a listed bot Home Chat. */
export function useHasOmittedBotHomes(botHomeKeys: ReadonlySet<string>): boolean {
  return useStore((s) => {
    if (!botHomeKeys.size) return false;
    for (const list of Object.values(s.sessions)) {
      if (list.some((x) => isOmittedBotHome(x, botHomeKeys))) return true;
    }
    return s.sessionSummaries.some((x) => isOmittedBotHome(x, botHomeKeys));
  });
}

/** Redirects a Locate request for an omitted `bot.home` session straight to its Bots row (`botRowKey`). */
export function resolveBotLocateTarget(req: SidebarLocateRequest, botHomeKeys: ReadonlySet<string>): SidebarLocateRequest {
  if (!req.session || !botHomeKeys.size) return req;
  const target = getSession(req.session.machineId, req.session.sessionId);
  return target && isOmittedBotHome(target, botHomeKeys) ? { id: req.id, key: botRowKey(req.key) } : req;
}
