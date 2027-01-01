export interface CoreHost {
  changed(version: number): void;
  changedChat?(chat: string, version: number): void;
  run(effect: Uint8Array): void;
}

export interface PersonaCoreNative {
  coreCreate(config: Uint8Array, changed: CoreHost['changed'], effects: CoreHost['run']): number;
  coreCreateWithChat(config: Uint8Array, changed: CoreHost['changed'], changedChat: NonNullable<CoreHost['changedChat']>, effects: CoreHost['run']): number;
  coreDispatch(handle: number, action: Uint8Array): boolean;
  coreDrain(handle: number, chat: string): Uint8Array;
  coreFlush(handle: number, timeoutMillis: number): boolean;
  coreClose(handle: number): void;
  coreConfig(): Uint8Array;
  coreSync(handle: number, command: Uint8Array): Uint8Array;
  coreDrainLaunch(handle: number, scope: string): Uint8Array;
  coreProjectSort(input: string): string;
  coreProjectAgentViews(input: string): string;
  coreProjectNeedsYou(input: string): string;
  coreProjectEntries(input: string): string;
  coreProjectTriage(input: string): string;
  coreProjectSidebarChats(input: string): string;
  coreProjectFoldChanges(input: string): string;
  coreProjectFoldSources(input: string): string;
  coreProjectBackgroundFold(input: string): string;
  coreProjectSessionSearch(input: string): string;
  coreProjectChatSearch(input: string): string;
  coreProjectInbox(input: string): string;
  coreProjectDeepLinks(input: string): string;
  coreProjectSideFold(input: string): string;
  coreProjectCardActions(input: string): string;
  coreProjectLinkRouting(input: string): string;
  coreProjectPermissionTitle(input: string): string;
  coreProjectInjected(input: string): string;
  coreProjectStarPrompt(input: string): string;
  coreProjectModelNames(input: string): string;
  coreProjectFileKinds(input: string): string;
  coreProjectCountsViews(input: string): string;
  coreProjectTokenCount(input: string): string;
  coreProjectToolNames(input: string): string;
  coreProjectReplyLanguage(input: string): string;
  coreProjectLookColors(rgba: Uint8Array): string;
  coreProjectNavigation(input: string): string;
  coreProjectUsageWindows(input: string): string;
  coreProjectAgentNames(input: string): string;
  coreProjectForward(input: string): string;
  coreProjectTimeRule(input: string): string;
  coreProjectInputClip(input: string): string;
  coreProjectTodoCounts(input: string): string;
  coreProjectPrefScope(input: string): string;
  coreProjectFileTypesExt(input: string): string;
  coreProjectFileTypes(head: Uint8Array): string;
  coreProjectTimelineHighlights(input: string): string;
  coreProjectTodoWait(input: string): string;
  coreProjectOnboarding(input: string): string;
  coreProjectAnswer(input: string): string;
  coreDisplayAnswer(label: string): string;
  coreProjectStreamChunks(input: string): string;
  coreProjectStreamRepair(input: string): string;
  coreProjectPlainOpenFence(input: string): string;
  coreProjectViewedImages(input: string): string;
  coreProjectRecents(input: string): string;
  coreProjectTaskIndex(input: string): string;
  coreProjectTurns(input: string): string;
  coreProjectMarkdown(input: string): string;
}

declare const native: PersonaCoreNative;
export default native;
