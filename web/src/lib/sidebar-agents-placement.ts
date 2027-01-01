export interface ProjectedSidebarAgents {
  showSection: boolean;
  /** True when `core/navigation.sidebar-agents-section` was explicitly pinned via user override. */
  explicitPinned?: boolean;
  /** True when only the default keeps the section out (no switch, layout or look asks for it): the pinned Agents still
   *  show on their own (#52237). Never set for a section the layout hides. */
  defaultHidden?: boolean;
  showCounts: boolean;
  showPinnedChip: boolean;
  showDisplay: boolean;
  showAdd: boolean;
  showArchives: boolean;
  showMarkAllSeen: boolean;
  showSnoozed: boolean;
  showHiddenSessions: boolean;
  showHistory: boolean;
  showTerminal: boolean;
}

export const DEFAULT_SIDEBAR_AGENTS: ProjectedSidebarAgents = {
  showSection: true,
  showCounts: true,
  showPinnedChip: false,
  showDisplay: true,
  showAdd: true,
  showArchives: true,
  showMarkAllSeen: true,
  showSnoozed: false,
  showHiddenSessions: false,
  showHistory: false,
  showTerminal: true,
};
