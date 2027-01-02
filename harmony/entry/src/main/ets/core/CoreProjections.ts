/**
 * Central zero-overhead registry for already-exported `libpersona_core_ohos.so` NAPI projections.
 *
 * Production binds native symbols once in `EntryAbility.onCreate()` via `platform/NativeCore.ets`.
 * Node host tests can bind either the real `host_replay` binary or leave hooks unbound to verify
 * 100% parity with pure-TS fallbacks.
 */

import type { BackgroundProjection } from './BackgroundProjection.ts';

export interface CoreProjectionHooks {
  coreProjectSort?: (input: string) => string;
  coreProjectAgentViews?: (input: string) => string;
  coreProjectNeedsYou?: (input: string) => string;
  /** Optional snapshot replay only. The manager's conversation tray remains authoritative. */
  coreProjectEntries?: (input: string) => string;
  /** Reuse verified related keys only. Never overrides the manager's To-do list or counts. */
  coreProjectTriage?: (input: string) => string;
  /** Background ordering of scoped Recent candidates. Never a synchronous replacement for sidebar state. */
  coreProjectSidebarChats?: (input: string) => string;
  /** Successful, unfolded file changes. The client checks equivalence before caching. */
  coreProjectFoldChanges?: (input: string) => string;
  /** Optional replay only. An empty string is failure, never a summary with no matches. */
  coreProjectFoldSources?: (input: string) => string;
  /** Fold eligibility for a settled raw round only, never range planning or server tallies. */
  coreProjectBackgroundFold?: (input: string) => string;
  /** Optional local ranking. Empty string is failure, not a successful search with no hits. */
  coreProjectSessionSearch?: (input: string) => string;
  /** Optional per-item replay. An empty string signals failure, not an item with no fields. */
  coreProjectChatSearch?: (input: string) => string;
  /** The section bar can consume this projection after client-specific filtering. */
  coreProjectInbox?: (input: string) => string;
  /** Verified extension page targets only. An empty string is not a rejected URL. */
  coreProjectDeepLinks?: (input: string) => string;
  /** Optional background reuse of validated side placements, paged states and card destinations. */
  coreProjectSideFold?: (input: string) => string;
  /** Validated secondary actions only; native never selects an answer or grants permission. */
  coreProjectCardActions?: (input: string) => string;
  /** Replay only. Failure is '', distinct from JSON "invalid". */
  coreProjectLinkRouting?: (input: string) => string;
  /** Background reuse of an equivalent local title spec, never a replacement for a hub summary. */
  coreProjectPermissionTitle?: (input: string) => string;
  /** Unmarked legacy text only. JSON null is ordinary text, not a missing or failed hook. */
  coreProjectInjected?: (input: string) => string;
  /** One caller-timed prompt event, without updating the device. */
  coreProjectStarPrompt?: (input: string) => string;
  /** Display only. A successful empty label or false comparison is still JSON. */
  coreProjectModelNames?: (input: string) => string;
  coreProjectFileKinds?: (input: string) => string;
  /** Repeat reads of a validated view or scoped badge. The client still owns the view store. */
  coreProjectCountsViews?: (input: string) => string;
  /** Validated binary64 labels for repeat reads. */
  coreProjectTokenCount?: (input: string) => string;
  /** Optional background tool naming. An empty string signals unavailability. */
  coreProjectToolNames?: (input: string) => string;
  /** A validated family must match the hub hint. A null language or a gray seed is not a failed call. */
  coreProjectReplyLanguage?: (input: string) => string;
  coreProjectLookColors?: (rgba: Uint8Array) => string;
  /** Background reuse of the effective visibility mask and of window indices, never UI state. */
  coreProjectNavigation?: (input: string) => string;
  coreProjectUsageWindows?: (input: string) => string;
  /** Only reuse a name that identifies the same local driver. */
  coreProjectAgentNames?: (input: string) => string;
  /** Optional background message readers. A missing hook leaves the pure-TS reader in control. */
  coreProjectForward?: (input: string) => string;
  coreProjectTimeRule?: (input: string) => string;
  coreProjectInputClip?: (input: string) => string;
  /** Background decisions must agree with the original local readers. The hub still authorizes execution. */
  coreProjectRewindEdit?: (input: string) => string;
  /** Optional off-thread replays. Graph and minute readers reuse only verified results. */
  coreProjectGraphLayout?: (input: string) => string;
  coreProjectMinutesWait?: (input: string) => string;
  coreProjectPromptCache?: (input: string) => string;
  /** Off-thread replays only. Provider requests and results can contain a pasted key. */
  coreProjectSessionInfo?: (input: string) => string;
  coreProjectProviderImportLink?: (input: string) => string;
  coreProjectInboxSources?: (input: string) => string;
  coreProjectBotSessions?: (input: string) => string;
  coreProjectPassedUpCards?: (input: string) => string;
  coreProjectChatExport?: (input: string) => string;
  /** Optional off-thread replays. These do not schedule, deliver notifications or send input. */
  coreProjectDueGroups?: (input: string) => string;
  coreProjectAttentionDecay?: (input: string) => string;
  coreProjectScreenInput?: (input: string) => string;
  /** Offline replays only. No authorization, session or media side effects. */
  coreProjectApprovalPolicy?: (input: string) => string;
  coreProjectScreenLink?: (input: string) => string;
  coreProjectScreenVideo?: (input: string) => string;
  coreProjectScreenTierLadder?: (input: string) => string;
  coreProjectScreenTierSignals?: (input: string) => string;
  coreProjectScreenTierPolicy?: (input: string) => string;
  /** Offline replay only. JSON null is a value, not an unavailable projection. */
  coreProjectTodoWrites?: (input: string) => string;
  coreProjectComments?: (input: string) => string;
  coreProjectMapTiles?: (input: string) => string;
  /** Optional offline replays only. The live transcript and readiness state remain authoritative. */
  coreProjectMeetingEcho?: (input: string) => string;
  coreProjectMeetingTranscriptionProblems?: (input: string) => string;
  coreProjectCapabilityMatrix?: (input: string) => string;
  /** Optional snapshot checks only. Never deliver or authorize from a replay. */
  coreProjectSpeakersAlign?: (input: string) => string;
  coreProjectAgentHighlights?: (input: string) => string;
  coreProjectTodoPush?: (input: string) => string;
  coreProjectPeopleLookupBounds?: (input: string) => string;
  /** Verified opening evidence, not permission to detach an entire transcript. */
  coreProjectMainChatBackground?: (input: string) => string;
  coreProjectOnboardPresets?: (input: string) => string;
  /** Optional off-thread checks only. Never open a link or replace a live count from a replay. */
  coreProjectPreviewHandoff?: ReplayHook;
  coreProjectPlanContinuation?: ReplayHook;
  coreProjectPersonaCards?: ReplayHook;
  /** Offline conformance only. No socket actions, list refreshes or live plan reconstruction. */
  coreProjectPortHalfclose?: ReplayHook;
  coreProjectHandoffTodoSync?: ReplayHook;
  coreProjectPlanSnapshot?: ReplayHook;
  /** Optional replays only. Keep the hub's counts, effective settings and MIME authoritative. */
  coreProjectTodoCounts?: (input: string) => string;
  coreProjectPrefScope?: (input: string) => string;
  coreProjectFileTypesExt?: (input: string) => string;
  coreProjectFileTypes?: (head: Uint8Array) => string;
  /** Off-thread replay only. These hooks do not replace live server projections or write settings. */
  coreProjectTimelineHighlights?: (input: string) => string;
  coreProjectTodoWait?: (input: string) => string;
  coreProjectOnboarding?: (input: string) => string;
  coreProjectAnswer?: (input: string) => string;
  coreDisplayAnswer?: (label: string) => string;
  coreProjectStreamChunks?: (input: string) => string;
  coreProjectStreamRepair?: (input: string) => string;
  coreProjectPlainOpenFence?: (input: string) => string;
  coreProjectViewedImages?: (input: string) => string;
  coreProjectRecents?: (input: string) => string;
  coreProjectTaskIndex?: (input: string) => string;
  coreProjectTurns?: (input: string) => string;
  coreProjectMarkdown?: (input: string) => string;
  /** Optional off-thread replays. The manager still supplies live rows and counts. */
  coreProjectAgentBots?: (input: string) => string;
  coreProjectAttention?: (input: string) => string;
}

export type CoreProjectionHookName = keyof CoreProjectionHooks;
export type CoreProjectionConsumer = (hooks: Readonly<CoreProjectionHooks>) => void;

const consumers: Set<CoreProjectionConsumer> = new Set<CoreProjectionConsumer>();
const cacheClearers: Set<() => void> = new Set<() => void>();

let activeHooks: CoreProjectionHooks = {};

function cloneHooks(source: CoreProjectionHooks): CoreProjectionHooks {
  const next: CoreProjectionHooks = {};
  if (source.coreProjectSort) next.coreProjectSort = source.coreProjectSort;
  if (source.coreProjectAgentViews) next.coreProjectAgentViews = source.coreProjectAgentViews;
  if (source.coreProjectNeedsYou) next.coreProjectNeedsYou = source.coreProjectNeedsYou;
  if (source.coreProjectEntries) next.coreProjectEntries = source.coreProjectEntries;
  if (source.coreProjectTriage) next.coreProjectTriage = source.coreProjectTriage;
  if (source.coreProjectSidebarChats) next.coreProjectSidebarChats = source.coreProjectSidebarChats;
  if (source.coreProjectFoldChanges) next.coreProjectFoldChanges = source.coreProjectFoldChanges;
  if (source.coreProjectFoldSources) next.coreProjectFoldSources = source.coreProjectFoldSources;
  if (source.coreProjectBackgroundFold) next.coreProjectBackgroundFold = source.coreProjectBackgroundFold;
  if (source.coreProjectSessionSearch) next.coreProjectSessionSearch = source.coreProjectSessionSearch;
  if (source.coreProjectChatSearch) next.coreProjectChatSearch = source.coreProjectChatSearch;
  if (source.coreProjectInbox) next.coreProjectInbox = source.coreProjectInbox;
  if (source.coreProjectDeepLinks) next.coreProjectDeepLinks = source.coreProjectDeepLinks;
  if (source.coreProjectSideFold) next.coreProjectSideFold = source.coreProjectSideFold;
  if (source.coreProjectCardActions) next.coreProjectCardActions = source.coreProjectCardActions;
  if (source.coreProjectLinkRouting) next.coreProjectLinkRouting = source.coreProjectLinkRouting;
  if (source.coreProjectPermissionTitle) next.coreProjectPermissionTitle = source.coreProjectPermissionTitle;
  if (source.coreProjectInjected) next.coreProjectInjected = source.coreProjectInjected;
  if (source.coreProjectStarPrompt) next.coreProjectStarPrompt = source.coreProjectStarPrompt;
  if (source.coreProjectModelNames) next.coreProjectModelNames = source.coreProjectModelNames;
  if (source.coreProjectFileKinds) next.coreProjectFileKinds = source.coreProjectFileKinds;
  if (source.coreProjectCountsViews) next.coreProjectCountsViews = source.coreProjectCountsViews;
  if (source.coreProjectTokenCount) next.coreProjectTokenCount = source.coreProjectTokenCount;
  if (source.coreProjectToolNames) next.coreProjectToolNames = source.coreProjectToolNames;
  if (source.coreProjectReplyLanguage) next.coreProjectReplyLanguage = source.coreProjectReplyLanguage;
  if (source.coreProjectLookColors) next.coreProjectLookColors = source.coreProjectLookColors;
  if (source.coreProjectNavigation) next.coreProjectNavigation = source.coreProjectNavigation;
  if (source.coreProjectUsageWindows) next.coreProjectUsageWindows = source.coreProjectUsageWindows;
  if (source.coreProjectAgentNames) next.coreProjectAgentNames = source.coreProjectAgentNames;
  if (source.coreProjectForward) next.coreProjectForward = source.coreProjectForward;
  if (source.coreProjectTimeRule) next.coreProjectTimeRule = source.coreProjectTimeRule;
  if (source.coreProjectInputClip) next.coreProjectInputClip = source.coreProjectInputClip;
  if (source.coreProjectRewindEdit) next.coreProjectRewindEdit = source.coreProjectRewindEdit;
  if (source.coreProjectGraphLayout) next.coreProjectGraphLayout = source.coreProjectGraphLayout;
  if (source.coreProjectMinutesWait) next.coreProjectMinutesWait = source.coreProjectMinutesWait;
  if (source.coreProjectPromptCache) next.coreProjectPromptCache = source.coreProjectPromptCache;
  if (source.coreProjectSessionInfo) next.coreProjectSessionInfo = source.coreProjectSessionInfo;
  if (source.coreProjectProviderImportLink) next.coreProjectProviderImportLink = source.coreProjectProviderImportLink;
  if (source.coreProjectInboxSources) next.coreProjectInboxSources = source.coreProjectInboxSources;
  if (source.coreProjectBotSessions) next.coreProjectBotSessions = source.coreProjectBotSessions;
  if (source.coreProjectPassedUpCards) next.coreProjectPassedUpCards = source.coreProjectPassedUpCards;
  if (source.coreProjectChatExport) next.coreProjectChatExport = source.coreProjectChatExport;
  if (source.coreProjectDueGroups) next.coreProjectDueGroups = source.coreProjectDueGroups;
  if (source.coreProjectAttentionDecay) next.coreProjectAttentionDecay = source.coreProjectAttentionDecay;
  if (source.coreProjectScreenInput) next.coreProjectScreenInput = source.coreProjectScreenInput;
  if (source.coreProjectApprovalPolicy) next.coreProjectApprovalPolicy = source.coreProjectApprovalPolicy;
  if (source.coreProjectScreenLink) next.coreProjectScreenLink = source.coreProjectScreenLink;
  if (source.coreProjectScreenVideo) next.coreProjectScreenVideo = source.coreProjectScreenVideo;
  if (source.coreProjectScreenTierLadder) next.coreProjectScreenTierLadder = source.coreProjectScreenTierLadder;
  if (source.coreProjectScreenTierSignals) next.coreProjectScreenTierSignals = source.coreProjectScreenTierSignals;
  if (source.coreProjectScreenTierPolicy) next.coreProjectScreenTierPolicy = source.coreProjectScreenTierPolicy;
  if (source.coreProjectTodoWrites) next.coreProjectTodoWrites = source.coreProjectTodoWrites;
  if (source.coreProjectComments) next.coreProjectComments = source.coreProjectComments;
  if (source.coreProjectMapTiles) next.coreProjectMapTiles = source.coreProjectMapTiles;
  if (source.coreProjectMeetingEcho) next.coreProjectMeetingEcho = source.coreProjectMeetingEcho;
  if (source.coreProjectMeetingTranscriptionProblems) {
    next.coreProjectMeetingTranscriptionProblems = source.coreProjectMeetingTranscriptionProblems;
  }
  if (source.coreProjectCapabilityMatrix) next.coreProjectCapabilityMatrix = source.coreProjectCapabilityMatrix;
  if (source.coreProjectSpeakersAlign) next.coreProjectSpeakersAlign = source.coreProjectSpeakersAlign;
  if (source.coreProjectAgentHighlights) next.coreProjectAgentHighlights = source.coreProjectAgentHighlights;
  if (source.coreProjectTodoPush) next.coreProjectTodoPush = source.coreProjectTodoPush;
  if (source.coreProjectPeopleLookupBounds) next.coreProjectPeopleLookupBounds = source.coreProjectPeopleLookupBounds;
  if (source.coreProjectMainChatBackground) next.coreProjectMainChatBackground = source.coreProjectMainChatBackground;
  if (source.coreProjectOnboardPresets) next.coreProjectOnboardPresets = source.coreProjectOnboardPresets;
  if (source.coreProjectPreviewHandoff) next.coreProjectPreviewHandoff = source.coreProjectPreviewHandoff;
  if (source.coreProjectPlanContinuation) next.coreProjectPlanContinuation = source.coreProjectPlanContinuation;
  if (source.coreProjectPersonaCards) next.coreProjectPersonaCards = source.coreProjectPersonaCards;
  if (source.coreProjectPortHalfclose) next.coreProjectPortHalfclose = source.coreProjectPortHalfclose;
  if (source.coreProjectHandoffTodoSync) next.coreProjectHandoffTodoSync = source.coreProjectHandoffTodoSync;
  if (source.coreProjectPlanSnapshot) next.coreProjectPlanSnapshot = source.coreProjectPlanSnapshot;
  if (source.coreProjectTodoCounts) next.coreProjectTodoCounts = source.coreProjectTodoCounts;
  if (source.coreProjectPrefScope) next.coreProjectPrefScope = source.coreProjectPrefScope;
  if (source.coreProjectFileTypesExt) next.coreProjectFileTypesExt = source.coreProjectFileTypesExt;
  if (source.coreProjectFileTypes) next.coreProjectFileTypes = source.coreProjectFileTypes;
  if (source.coreProjectTimelineHighlights) next.coreProjectTimelineHighlights = source.coreProjectTimelineHighlights;
  if (source.coreProjectTodoWait) next.coreProjectTodoWait = source.coreProjectTodoWait;
  if (source.coreProjectOnboarding) next.coreProjectOnboarding = source.coreProjectOnboarding;
  if (source.coreProjectAnswer) next.coreProjectAnswer = source.coreProjectAnswer;
  if (source.coreDisplayAnswer) next.coreDisplayAnswer = source.coreDisplayAnswer;
  if (source.coreProjectStreamChunks) next.coreProjectStreamChunks = source.coreProjectStreamChunks;
  if (source.coreProjectStreamRepair) next.coreProjectStreamRepair = source.coreProjectStreamRepair;
  if (source.coreProjectPlainOpenFence) next.coreProjectPlainOpenFence = source.coreProjectPlainOpenFence;
  if (source.coreProjectViewedImages) next.coreProjectViewedImages = source.coreProjectViewedImages;
  if (source.coreProjectRecents) next.coreProjectRecents = source.coreProjectRecents;
  if (source.coreProjectTaskIndex) next.coreProjectTaskIndex = source.coreProjectTaskIndex;
  if (source.coreProjectTurns) next.coreProjectTurns = source.coreProjectTurns;
  if (source.coreProjectMarkdown) next.coreProjectMarkdown = source.coreProjectMarkdown;
  if (source.coreProjectAgentBots) next.coreProjectAgentBots = source.coreProjectAgentBots;
  if (source.coreProjectAttention) next.coreProjectAttention = source.coreProjectAttention;
  return next;
}

// Keep the target attached after a failed bind. Other targets still receive the hooks and the next
// registration or reset can retry the failed target.
function notifyConsumer(consumer: CoreProjectionConsumer, snapshot: Readonly<CoreProjectionHooks>): void {
  try {
    consumer(snapshot);
  } catch (_) {
    return;
  }
}

function notifyConsumers(): void {
  const snapshot = getCoreProjections();
  consumers.forEach((consumer: CoreProjectionConsumer): void => notifyConsumer(consumer, snapshot));
}

// An optional native property can throw on lookup in an older library. Probe it once, separately from siblings.
type ReplayHook = (input: string) => string;
function optionalReplay(read: () => ReplayHook | undefined): ReplayHook | undefined {
  try {
    return read();
  } catch (_) {
    return undefined;
  }
}

/**
 * Registers native projection hooks into the central bridge and propagates them
 * to all attached module consumers.
 */
export function registerCoreProjections(hooks: CoreProjectionHooks): void {
  const merged = cloneHooks(activeHooks);
  if (hooks.coreProjectSort) merged.coreProjectSort = hooks.coreProjectSort;
  if (hooks.coreProjectAgentViews) merged.coreProjectAgentViews = hooks.coreProjectAgentViews;
  if (hooks.coreProjectNeedsYou) merged.coreProjectNeedsYou = hooks.coreProjectNeedsYou;
  if (hooks.coreProjectEntries) merged.coreProjectEntries = hooks.coreProjectEntries;
  if (hooks.coreProjectTriage) merged.coreProjectTriage = hooks.coreProjectTriage;
  if (hooks.coreProjectSidebarChats) merged.coreProjectSidebarChats = hooks.coreProjectSidebarChats;
  if (hooks.coreProjectFoldChanges) merged.coreProjectFoldChanges = hooks.coreProjectFoldChanges;
  if (hooks.coreProjectFoldSources) merged.coreProjectFoldSources = hooks.coreProjectFoldSources;
  if (hooks.coreProjectBackgroundFold) merged.coreProjectBackgroundFold = hooks.coreProjectBackgroundFold;
  if (hooks.coreProjectSessionSearch) merged.coreProjectSessionSearch = hooks.coreProjectSessionSearch;
  if (hooks.coreProjectChatSearch) merged.coreProjectChatSearch = hooks.coreProjectChatSearch;
  if (hooks.coreProjectInbox) merged.coreProjectInbox = hooks.coreProjectInbox;
  const pages = optionalReplay(() => hooks.coreProjectDeepLinks);
  if (pages) merged.coreProjectDeepLinks = pages;
  if (hooks.coreProjectSideFold) merged.coreProjectSideFold = hooks.coreProjectSideFold;
  if (hooks.coreProjectCardActions) merged.coreProjectCardActions = hooks.coreProjectCardActions;
  if (hooks.coreProjectLinkRouting) merged.coreProjectLinkRouting = hooks.coreProjectLinkRouting;
  if (hooks.coreProjectPermissionTitle) merged.coreProjectPermissionTitle = hooks.coreProjectPermissionTitle;
  const injected = optionalReplay(() => hooks.coreProjectInjected);
  if (injected) merged.coreProjectInjected = injected;
  if (hooks.coreProjectStarPrompt) merged.coreProjectStarPrompt = hooks.coreProjectStarPrompt;
  if (hooks.coreProjectModelNames) merged.coreProjectModelNames = hooks.coreProjectModelNames;
  if (hooks.coreProjectFileKinds) merged.coreProjectFileKinds = hooks.coreProjectFileKinds;
  if (hooks.coreProjectCountsViews) merged.coreProjectCountsViews = hooks.coreProjectCountsViews;
  if (hooks.coreProjectTokenCount) merged.coreProjectTokenCount = hooks.coreProjectTokenCount;
  if (hooks.coreProjectToolNames) merged.coreProjectToolNames = hooks.coreProjectToolNames;
  if (hooks.coreProjectReplyLanguage) merged.coreProjectReplyLanguage = hooks.coreProjectReplyLanguage;
  if (hooks.coreProjectLookColors) merged.coreProjectLookColors = hooks.coreProjectLookColors;
  if (hooks.coreProjectNavigation) merged.coreProjectNavigation = hooks.coreProjectNavigation;
  if (hooks.coreProjectUsageWindows) merged.coreProjectUsageWindows = hooks.coreProjectUsageWindows;
  if (hooks.coreProjectAgentNames) merged.coreProjectAgentNames = hooks.coreProjectAgentNames;
  if (hooks.coreProjectForward) merged.coreProjectForward = hooks.coreProjectForward;
  if (hooks.coreProjectTimeRule) merged.coreProjectTimeRule = hooks.coreProjectTimeRule;
  if (hooks.coreProjectInputClip) merged.coreProjectInputClip = hooks.coreProjectInputClip;
  if (hooks.coreProjectRewindEdit) merged.coreProjectRewindEdit = hooks.coreProjectRewindEdit;
  if (hooks.coreProjectGraphLayout) merged.coreProjectGraphLayout = hooks.coreProjectGraphLayout;
  if (hooks.coreProjectMinutesWait) merged.coreProjectMinutesWait = hooks.coreProjectMinutesWait;
  if (hooks.coreProjectPromptCache) merged.coreProjectPromptCache = hooks.coreProjectPromptCache;
  if (hooks.coreProjectSessionInfo) merged.coreProjectSessionInfo = hooks.coreProjectSessionInfo;
  if (hooks.coreProjectProviderImportLink) merged.coreProjectProviderImportLink = hooks.coreProjectProviderImportLink;
  if (hooks.coreProjectInboxSources) merged.coreProjectInboxSources = hooks.coreProjectInboxSources;
  if (hooks.coreProjectBotSessions) merged.coreProjectBotSessions = hooks.coreProjectBotSessions;
  if (hooks.coreProjectPassedUpCards) merged.coreProjectPassedUpCards = hooks.coreProjectPassedUpCards;
  if (hooks.coreProjectChatExport) merged.coreProjectChatExport = hooks.coreProjectChatExport;
  if (hooks.coreProjectDueGroups) merged.coreProjectDueGroups = hooks.coreProjectDueGroups;
  if (hooks.coreProjectAttentionDecay) merged.coreProjectAttentionDecay = hooks.coreProjectAttentionDecay;
  if (hooks.coreProjectScreenInput) merged.coreProjectScreenInput = hooks.coreProjectScreenInput;
  if (hooks.coreProjectApprovalPolicy) merged.coreProjectApprovalPolicy = hooks.coreProjectApprovalPolicy;
  if (hooks.coreProjectScreenLink) merged.coreProjectScreenLink = hooks.coreProjectScreenLink;
  if (hooks.coreProjectScreenVideo) merged.coreProjectScreenVideo = hooks.coreProjectScreenVideo;
  if (hooks.coreProjectScreenTierLadder) merged.coreProjectScreenTierLadder = hooks.coreProjectScreenTierLadder;
  if (hooks.coreProjectScreenTierSignals) merged.coreProjectScreenTierSignals = hooks.coreProjectScreenTierSignals;
  if (hooks.coreProjectScreenTierPolicy) merged.coreProjectScreenTierPolicy = hooks.coreProjectScreenTierPolicy;
  if (hooks.coreProjectTodoWrites) merged.coreProjectTodoWrites = hooks.coreProjectTodoWrites;
  if (hooks.coreProjectComments) merged.coreProjectComments = hooks.coreProjectComments;
  if (hooks.coreProjectMapTiles) merged.coreProjectMapTiles = hooks.coreProjectMapTiles;
  const echo = optionalReplay(() => hooks.coreProjectMeetingEcho);
  const problems = optionalReplay(() => hooks.coreProjectMeetingTranscriptionProblems);
  const capabilities = optionalReplay(() => hooks.coreProjectCapabilityMatrix);
  if (echo) merged.coreProjectMeetingEcho = echo;
  if (problems) merged.coreProjectMeetingTranscriptionProblems = problems;
  if (capabilities) merged.coreProjectCapabilityMatrix = capabilities;
  const speakers = optionalReplay(() => hooks.coreProjectSpeakersAlign);
  const highlights = optionalReplay(() => hooks.coreProjectAgentHighlights);
  const todoPush = optionalReplay(() => hooks.coreProjectTodoPush);
  if (speakers) merged.coreProjectSpeakersAlign = speakers;
  if (highlights) merged.coreProjectAgentHighlights = highlights;
  if (todoPush) merged.coreProjectTodoPush = todoPush;
  const people = optionalReplay(() => hooks.coreProjectPeopleLookupBounds);
  const background = optionalReplay(() => hooks.coreProjectMainChatBackground);
  const presets = optionalReplay(() => hooks.coreProjectOnboardPresets);
  if (people) merged.coreProjectPeopleLookupBounds = people;
  if (background) merged.coreProjectMainChatBackground = background;
  if (presets) merged.coreProjectOnboardPresets = presets;
  const handoff = optionalReplay(() => hooks.coreProjectPreviewHandoff);
  const continuation = optionalReplay(() => hooks.coreProjectPlanContinuation);
  const cards = optionalReplay(() => hooks.coreProjectPersonaCards);
  if (handoff) merged.coreProjectPreviewHandoff = handoff;
  if (continuation) merged.coreProjectPlanContinuation = continuation;
  if (cards) merged.coreProjectPersonaCards = cards;
  const halfclose = optionalReplay(() => hooks.coreProjectPortHalfclose);
  const handoffSync = optionalReplay(() => hooks.coreProjectHandoffTodoSync);
  const planSnapshot = optionalReplay(() => hooks.coreProjectPlanSnapshot);
  if (halfclose) merged.coreProjectPortHalfclose = halfclose;
  if (handoffSync) merged.coreProjectHandoffTodoSync = handoffSync;
  if (planSnapshot) merged.coreProjectPlanSnapshot = planSnapshot;
  if (hooks.coreProjectTodoCounts) merged.coreProjectTodoCounts = hooks.coreProjectTodoCounts;
  if (hooks.coreProjectPrefScope) merged.coreProjectPrefScope = hooks.coreProjectPrefScope;
  if (hooks.coreProjectFileTypesExt) merged.coreProjectFileTypesExt = hooks.coreProjectFileTypesExt;
  if (hooks.coreProjectFileTypes) merged.coreProjectFileTypes = hooks.coreProjectFileTypes;
  if (hooks.coreProjectTimelineHighlights) merged.coreProjectTimelineHighlights = hooks.coreProjectTimelineHighlights;
  if (hooks.coreProjectTodoWait) merged.coreProjectTodoWait = hooks.coreProjectTodoWait;
  if (hooks.coreProjectOnboarding) merged.coreProjectOnboarding = hooks.coreProjectOnboarding;
  if (hooks.coreProjectAnswer) merged.coreProjectAnswer = hooks.coreProjectAnswer;
  if (hooks.coreDisplayAnswer) merged.coreDisplayAnswer = hooks.coreDisplayAnswer;
  if (hooks.coreProjectStreamChunks) merged.coreProjectStreamChunks = hooks.coreProjectStreamChunks;
  if (hooks.coreProjectStreamRepair) merged.coreProjectStreamRepair = hooks.coreProjectStreamRepair;
  if (hooks.coreProjectPlainOpenFence) merged.coreProjectPlainOpenFence = hooks.coreProjectPlainOpenFence;
  if (hooks.coreProjectViewedImages) merged.coreProjectViewedImages = hooks.coreProjectViewedImages;
  if (hooks.coreProjectRecents) merged.coreProjectRecents = hooks.coreProjectRecents;
  if (hooks.coreProjectTaskIndex) merged.coreProjectTaskIndex = hooks.coreProjectTaskIndex;
  if (hooks.coreProjectTurns) merged.coreProjectTurns = hooks.coreProjectTurns;
  if (hooks.coreProjectMarkdown) merged.coreProjectMarkdown = hooks.coreProjectMarkdown;
  if (hooks.coreProjectAgentBots) merged.coreProjectAgentBots = hooks.coreProjectAgentBots;
  if (hooks.coreProjectAttention) merged.coreProjectAttention = hooks.coreProjectAttention;
  activeHooks = merged;
  clearCoreProjectionCaches();
  notifyConsumers();
}

/** Resets all registered native hooks so callers revert cleanly to pure-TS fallbacks. */
export function resetCoreProjections(): void {
  activeHooks = {};
  clearCoreProjectionCaches();
  notifyConsumers();
}

export function getCoreProjections(): Readonly<CoreProjectionHooks> {
  return activeHooks;
}

// Replay only. A caller's decoder can reject an unsupported result by returning undefined.
// Keep the pure-TS reader outside the try block so even a failing fallback runs only once.
function replayOrFallback<T, I>(project: ((input: I) => string) | undefined, input: I,
  decode: (json: string) => T | undefined, fallback: () => T): T {
  if (project) {
    try {
      const result = project(input);
      const decoded = result ? decode(result) : undefined;
      if (decoded !== undefined) return decoded;
    } catch (_) {
      return fallback();
    }
  }
  return fallback();
}

export function projectSideFoldOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectSideFold, input, decode, pureTS);
}

export function projectModelNamesOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectModelNames, input, decode, pureTS);
}

// Production readers may only decode a completed cache entry, even if the synchronous hook is bound.
// The three-argument form remains available for direct off-thread replays.
function reader(cache: BackgroundProjection | undefined, replay: ((input: string) => string) | undefined):
  ((input: string) => string) | undefined {
  return cache ? (key: string): string => cache.cached(key) : replay;
}

export function projectFileKindsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectFileKinds), input, decode, pureTS);
}

export function projectCountsViewsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectCountsViews), input, decode, pureTS);
}

export function projectTokenCountOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectTokenCount, input, decode, pureTS);
}

/** Replay only. A decoded null, empty subject or empty arguments array is a successful result. */
export function projectToolNamesOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectToolNames, input, decode, pureTS);
}

export function projectReplyLanguageOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectReplyLanguage), input, decode, pureTS);
}

export function projectForwardOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectForward), input, decode, pureTS);
}

export function projectTimeRuleOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectTimeRule), input, decode, pureTS);
}

export function projectInputClipOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectInputClip, input, decode, pureTS);
}

export function projectRewindEditOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectRewindEdit), input, decode, pureTS);
}

export function projectGraphLayoutOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectGraphLayout), input, decode, pureTS);
}

export function projectMinutesWaitOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectMinutesWait), input, decode, pureTS);
}

export function projectPromptCacheOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPromptCache, input, decode, pureTS);
}

export function projectSessionInfoOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectSessionInfo), input, decode, pureTS);
}

export function projectProviderImportLinkOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectProviderImportLink, input, decode, pureTS);
}

export function projectInboxSourcesOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectInboxSources), input, decode, pureTS);
}

export function projectBotSessionsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectBotSessions, input, decode, pureTS);
}

export function projectPassedUpCardsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPassedUpCards, input, decode, pureTS);
}

export function projectChatExportOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectChatExport), input, decode, pureTS);
}

export function projectDueGroupsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectDueGroups), input, decode, pureTS);
}

export function projectAttentionDecayOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectAttentionDecay, input, decode, pureTS);
}

export function projectScreenInputOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectScreenInput, input, decode, pureTS);
}

export function projectApprovalPolicyOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectApprovalPolicy, input, decode, pureTS);
}

export function projectScreenLinkOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectScreenLink, input, decode, pureTS);
}

export function projectScreenVideoOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectScreenVideo), input, decode, pureTS);
}

export function projectScreenTierLadderOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectScreenTierLadder), input, decode, pureTS);
}

export function projectScreenTierSignalsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectScreenTierSignals, input, decode, pureTS);
}

export function projectScreenTierPolicyOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectScreenTierPolicy, input, decode, pureTS);
}

export function projectTodoWritesOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectTodoWrites, input, decode, pureTS);
}

export function projectCommentsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectComments, input, decode, pureTS);
}

export function projectMapTilesOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectMapTiles, input, decode, pureTS);
}

export function projectMeetingEchoOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectMeetingEcho, input, decode, pureTS);
}

export function projectMeetingTranscriptionProblemsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectMeetingTranscriptionProblems, input, decode, pureTS);
}

export function projectCapabilityMatrixOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectCapabilityMatrix, input, decode, pureTS);
}

export function projectSpeakersAlignOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectSpeakersAlign, input, decode, pureTS);
}

export function projectAgentHighlightsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectAgentHighlights, input, decode, pureTS);
}

export function projectTodoPushOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectTodoPush, input, decode, pureTS);
}

export function projectPeopleLookupBoundsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPeopleLookupBounds, input, decode, pureTS);
}

export function projectMainChatBackgroundOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectMainChatBackground), input, decode, pureTS);
}

export function projectOnboardPresetsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectOnboardPresets, input, decode, pureTS);
}

export function projectPreviewHandoffOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPreviewHandoff, input, decode, pureTS);
}

export function projectPlanContinuationOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPlanContinuation, input, decode, pureTS);
}

export function projectPersonaCardsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPersonaCards, input, decode, pureTS);
}

export function projectPortHalfcloseOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPortHalfclose, input, decode, pureTS);
}

export function projectHandoffTodoSyncOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectHandoffTodoSync, input, decode, pureTS);
}

export function projectPlanSnapshotOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPlanSnapshot, input, decode, pureTS);
}

export function projectLookColorsOrFallback(rgba: Uint8Array, pureTS: () => string): string {
  return replayOrFallback(activeHooks.coreProjectLookColors, rgba, (json: string): string | undefined => {
    const seed = JSON.parse(json) as string;
    return typeof seed === 'string' && /^#[0-9A-F]{6}$/.test(seed) ? seed : undefined;
  }, pureTS);
}

export function projectNavigationOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectNavigation), input, decode, pureTS);
}

export function projectUsageWindowsOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectUsageWindows), input, decode, pureTS);
}

export function projectAgentNamesOrFallback<T>(input: string, decode: (json: string) => T | undefined,
  pureTS: () => T, cache?: BackgroundProjection): T {
  return replayOrFallback(reader(cache, activeHooks.coreProjectAgentNames), input, decode, pureTS);
}

export function projectTimelineHighlightsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectTimelineHighlights, input, decode, pureTS);
}

/** A decoded null means the row is not waiting. Only undefined asks for the caller's reader. */
export function projectTodoWaitOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectTodoWait, input, decode, pureTS);
}

export function projectOnboardingOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectOnboarding, input, decode, pureTS);
}

export function projectTodoCountsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectTodoCounts, input, decode, pureTS);
}

export function projectPrefScopeOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPrefScope, input, decode, pureTS);
}

export function projectFileTypesExtOrFallback(input: string, pureTS: () => boolean, cache?: BackgroundProjection): boolean {
  return replayOrFallback(reader(cache, activeHooks.coreProjectFileTypesExt), input, (json: string): boolean | undefined => {
    const matched = JSON.parse(json) as boolean;
    return typeof matched === 'boolean' ? matched : undefined;
  }, pureTS);
}

/** An empty MIME string is a successful unknown result, unlike an empty native return. */
export function projectFileTypesOrFallback(head: Uint8Array, pureTS: () => string,
  cache?: BackgroundProjection<Uint8Array>, key: string = ''): string {
  const read = cache ? (_: Uint8Array): string => cache.cached(key) : activeHooks.coreProjectFileTypes;
  return replayOrFallback(read, head, (json: string): string | undefined => {
    const mime = JSON.parse(json) as string;
    return mime === 'text/typescript' || mime === 'video/mp2t' || mime === '' ? mime : undefined;
  }, pureTS);
}

export type LinkUrlClass = 'public' | 'private' | 'metadata' | 'invalid';

// No TS classifier is available here. A missing or unknown class must never authorize a link.
export function projectLinkRoutingOrFallback(input: string): LinkUrlClass {
  return replayOrFallback<LinkUrlClass, string>(activeHooks.coreProjectLinkRouting, input, (json: string): LinkUrlClass | undefined => {
    const value = JSON.parse(json) as string;
    if (value === 'public' || value === 'private' || value === 'metadata' || value === 'invalid') return value;
    return undefined;
  }, (): LinkUrlClass => 'invalid');
}

/** Replay only. Readers with additional local routes must return undefined from decode for
 * permission_run_fallback so pureTS can still name those actions. Do not replace the Hub summary. */
export function projectPermissionTitleOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectPermissionTitle, input, decode, pureTS);
}

// An unrecognized message decodes to null. Only undefined requests the local reader.
export function projectInjectedOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectInjected, input, decode, pureTS);
}

export function projectStarPromptOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectStarPrompt, input, decode, pureTS);
}

export function projectAgentBotsOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectAgentBots, input, decode, pureTS);
}

export function projectAttentionOrFallback<T>(input: string, decode: (json: string) => T | undefined, pureTS: () => T): T {
  return replayOrFallback(activeHooks.coreProjectAttention, input, decode, pureTS);
}

/** Optional off-thread replay. Leave the existing pure-TS reader in charge if native is unavailable. */
export function projectBackgroundFoldOr(input: string, pureTS: () => string): string {
  const hook = activeHooks.coreProjectBackgroundFold;
  if (!hook) return pureTS();
  let result: string;
  try {
    result = hook(input);
  } catch (_) {
    return pureTS();
  }
  return result || pureTS();
}

export function hasCoreProjection(name: CoreProjectionHookName): boolean {
  return activeHooks[name] !== undefined;
}

/** Subscribes a module binder to hook registration/reset changes; returns an unsubscribe callback. */
export function attachCoreProjectionTarget(consumer: CoreProjectionConsumer): () => void {
  consumers.add(consumer);
  notifyConsumer(consumer, activeHooks);
  return (): void => {
    consumers.delete(consumer);
  };
}

/** Registers a disposable cache clearer invoked on memory pressure (`clearCoreProjectionCaches`). */
export function registerCoreProjectionCacheClearer(clearer: () => void): () => void {
  cacheClearers.add(clearer);
  return (): void => {
    cacheClearers.delete(clearer);
  };
}

/** Clears disposable projection memoization caches across all registered modules. */
export function clearCoreProjectionCaches(): void {
  cacheClearers.forEach((clearer: () => void): void => {
    try {
      clearer();
    } catch (_) {
      // A failed cache flush must not prevent the remaining hooks from resetting.
      return;
    }
  });
}

/**
 * Unwraps the `core_project_recents` payload from either:
 * - `libpersona_core_ohos.so` NAPI (`Result<Projection, String>` serialized as `{"Ok": ...}` / `{"Err": ...}`), or
 * - `host_replay` / unwrapped JSON (`{"after": ...}`, `{"shown": ...}`, `{"cards": ...}`, `{"model": ...}`).
 */
export function unwrapCoreRecentsPayload(raw: string): Record<string, Object> | undefined {
  if (!raw) return undefined;
  let parsed: Object;
  try {
    parsed = JSON.parse(raw) as Object;
  } catch (_) {
    return undefined;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
  const record = parsed as Record<string, Object>;
  const keys = Object.keys(record);
  if (keys.includes('Err')) return undefined;
  if (keys.includes('Ok')) {
    const inner = record['Ok'];
    if (!inner || typeof inner !== 'object' || Array.isArray(inner)) return undefined;
    return inner as Record<string, Object>;
  }
  return record;
}
