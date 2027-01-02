import native from 'libpersona_core_ohos.so';
import { systemDateTime } from '@kit.BasicServicesKit';
import { taskpool } from '@kit.ArkTS';
import { registerSyncCoreFactory } from '../core/CoreSyncDriver';
import type { SyncCoreClient } from '../core/CoreSyncDriver';
import type { SyncCommand, SyncReply } from '../core/rustcore/WireTypes';
import {
  hasContinuityCoreFactory,
  registerContinuityCoreFactory
} from '../core/CoreContinuityDriver';
import type { ContinuityCoreClient } from '../core/CoreContinuityDriver';
import { PersonaCore } from '../core/PersonaCore';
import { registerStorageCoreFactory, storageDiagnostic } from '../core/CoreStorageDriver';
import { NativeStorage, eraseCoreDirectory } from './NativeStorage';
import {
  attachCoreProjectionTarget,
  clearCoreProjectionCaches,
  registerCoreProjectionCacheClearer,
  registerCoreProjections,
  resetCoreProjections
} from '../core/CoreProjections';
import type { CoreProjectionHooks } from '../core/CoreProjections';
import { bindMarkdownCoreHooks } from '../core/Markdown';
import { bindStreamMarkdownCoreHooks } from '../core/StreamMarkdown';
import { bindViewedImagesCoreHooks } from '../core/MessageImageGallery';
import { bindDomainCoreHooks } from '../core/Domain';
import {
  bindInteractionAnswerCoreHooks,
  clearInteractionDecisionCaches
} from '../models/InteractionDecision';
import { bindRecentsCoreHooks } from '../models/AssistantRecentChats';
import { bindAgentSetupCoreHooks } from '../models/AgentLaunchChoices';
import { AgentViewCore } from '../models/AgentViews';
import { bindAgentNeedsYouCore } from '../models/AgentAttention';
import { bindSessionSearchCore, clearSessionSearchCore } from '../core/AssistantSearch';
import { bindInboxCore, clearInboxCore } from '../core/InboxSectionProjection';
import { bindSidebarChatsCore, clearSidebarChatsCore } from '../core/SidebarChatProjection';
import { bindFoldChangesCore, clearFoldChangesCore } from '../core/FoldChangesProjection';
import { bindSideFoldCore, clearSideFoldCore } from '../core/SideFoldProjection';
import { bindModelNamesCore, clearModelNamesCore } from '../core/ModelNamesProjection';
import { bindPermissionTitleCore, clearPermissionTitleCore } from '../core/PermissionTitleProjection';
import { bindTokenFormatCore, clearTokenFormatCore } from '../core/TokenFormatProjection';
import { bindToolNamesCore, clearToolNamesCore } from '../core/ToolNamesProjection';
import { bindNavigationCore, clearNavigationCore } from '../core/NavigationProjection';
import { bindUsageWindowsCore, clearUsageWindowsCore } from '../core/UsageWindowsProjection';
import { bindFileKindsCore, clearFileKindsCore } from '../core/FileKindsProjection';
import { bindForwardCore, clearForwardCore } from '../core/ForwardProjection';
import { bindTimeRuleCore, clearTimeRuleCore } from '../core/TimeRuleProjection';
import { bindAgentNamesCore, clearAgentNamesCore } from '../core/AgentNamesProjection';
import { bindRewindEditCore, clearRewindEditCore } from '../core/RewindEditProjection';
import { bindReplyLanguageCore, clearReplyLanguageCore } from '../core/ReplyLanguageProjection';
import { bindFileTypesCore, clearFileTypesCore } from '../core/FileTypesProjection';
import { bindBackgroundFoldCore, clearBackgroundFoldCore } from '../core/BackgroundFoldProjection';
import { bindCardActionsCore, clearCardActionsCore } from '../core/CardActionsProjection';
import { bindTriageCore, clearTriageCore } from '../core/TriageProjection';
import { bindScreenTierLadderCore, clearScreenTierLadderCore } from '../core/ScreenTierLadderProjection';
import { bindScreenVideoCore, clearScreenVideoCore } from '../core/ScreenVideoProjection';
import { bindSessionInfoCore, clearSessionInfoCore } from '../core/SessionInfoProjection';
import { bindMainChatBackgroundCore, clearMainChatBackgroundCore } from '../core/MainChatBackgroundProjection';
import { bindDeepLinksCore, clearDeepLinksCore } from '../core/DeepLinksProjection';
import { bindInjectedCore, clearInjectedCore } from '../core/InjectedProjection';
import { bindChatExportCore, clearChatExportCore } from '../core/ChatExportProjection';
import { bindDueGroupsCore, clearDueGroupsCore } from '../core/DueGroupsProjection';
import { bindGraphLayoutCore, clearGraphLayoutCore } from '../core/GraphLayoutProjection';
import { bindMinutesWaitCore, clearMinutesWaitCore } from '../core/MinutesWaitProjection';
import { bindInboxSourcesCore, clearInboxSourcesCore } from '../core/InboxSourcesProjection';
import { bindCountsViewsCore, clearCountsViewsCore } from '../core/CountsViewProjection';
import type { ProjectionWorker } from '../core/BackgroundProjection';

// Keep the registered functions themselves transferable. Never send the registry, model or a closure to another isolate.
@Concurrent
function projectSessionSearch(input: string): string {
  try {
    return native.coreProjectSessionSearch(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectInbox(input: string): string {
  try {
    return native.coreProjectInbox(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectSidebarChats(input: string): string {
  try {
    return native.coreProjectSidebarChats(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectFoldChanges(input: string): string {
  try {
    return native.coreProjectFoldChanges(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectSideFold(input: string): string {
  try {
    return native.coreProjectSideFold(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectModelNames(input: string): string {
  try {
    return native.coreProjectModelNames(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectPermissionTitle(input: string): string {
  try {
    return native.coreProjectPermissionTitle(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectTokenCount(input: string): string {
  try {
    return native.coreProjectTokenCount(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectToolNames(input: string): string {
  try {
    return native.coreProjectToolNames(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectNavigation(input: string): string {
  try {
    return native.coreProjectNavigation(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectUsageWindows(input: string): string {
  try {
    return native.coreProjectUsageWindows(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectFileKinds(input: string): string {
  try {
    return native.coreProjectFileKinds(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectForward(input: string): string {
  try {
    return native.coreProjectForward(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectTimeRule(input: string): string {
  try {
    return native.coreProjectTimeRule(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectAgentNames(input: string): string {
  try {
    return native.coreProjectAgentNames(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectRewindEdit(input: string): string {
  try {
    return native.coreProjectRewindEdit(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectReplyLanguage(input: string): string {
  try {
    return native.coreProjectReplyLanguage(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectGraphLayout(input: string): string {
  try {
    return native.coreProjectGraphLayout(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectBackgroundFold(input: string): string {
  try {
    return native.coreProjectBackgroundFold(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectCardActions(input: string): string {
  try {
    return native.coreProjectCardActions(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectTriage(input: string): string {
  try {
    return native.coreProjectTriage(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectScreenTierLadder(input: string): string {
  try {
    return native.coreProjectScreenTierLadder(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectScreenVideo(input: string): string {
  try {
    return native.coreProjectScreenVideo(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectSessionInfo(input: string): string {
  try {
    return native.coreProjectSessionInfo(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectMainChatBackground(input: string): string {
  try {
    return native.coreProjectMainChatBackground(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectDeepLinks(input: string): string {
  try {
    return native.coreProjectDeepLinks(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectInjected(input: string): string {
  try {
    return native.coreProjectInjected(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectChatExport(input: string): string {
  try {
    return native.coreProjectChatExport(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectDueGroups(input: string): string {
  try {
    return native.coreProjectDueGroups(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectMinutesWait(input: string): string {
  try {
    return native.coreProjectMinutesWait(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectInboxSources(input: string): string {
  try {
    return native.coreProjectInboxSources(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectCountsViews(input: string): string {
  try {
    return native.coreProjectCountsViews(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectFileTypesExt(input: string): string {
  try {
    return native.coreProjectFileTypesExt(input);
  } catch (_) {
    return '';
  }
}

@Concurrent
function projectFileTypes(head: Uint8Array): string {
  try {
    return native.coreProjectFileTypes(head);
  } catch (_) {
    return '';
  }
}

function optionalWorker<I>(available: () => boolean, project: (input: I) => string): ((input: I) => string) | undefined {
  try {
    return available() ? project : undefined;
  } catch (_) {
    return undefined;
  }
}

function projectionWorker(hook: ((input: string) => string) | undefined): ProjectionWorker | undefined {
  if (!hook) return undefined;
  return async (input: string): Promise<string> => {
    return await taskpool.execute(new taskpool.Task(hook, input)) as string;
  };
}

function byteWorker(hook: ((head: Uint8Array) => string) | undefined): ((head: Uint8Array) => Promise<string>) | undefined {
  if (!hook) return undefined;
  return async (head: Uint8Array): Promise<string> => {
    return await taskpool.execute(new taskpool.Task(hook, head)) as string;
  };
}

let targetsAttached: boolean = false;

function ensureProjectionTargetsAttached(): void {
  if (targetsAttached) return;
  targetsAttached = true;
  attachCoreProjectionTarget((hooks: Readonly<CoreProjectionHooks>): void => {
    bindStreamMarkdownCoreHooks({
      projectStreamChunks: hooks.coreProjectStreamChunks,
      projectStreamRepair: hooks.coreProjectStreamRepair,
      projectPlainOpenFence: hooks.coreProjectPlainOpenFence
    });
    bindMarkdownCoreHooks({
      projectMarkdown: hooks.coreProjectMarkdown
    });
    bindInteractionAnswerCoreHooks({
      projectAnswer: hooks.coreProjectAnswer,
      displayAnswer: hooks.coreDisplayAnswer
    });
    bindRecentsCoreHooks({
      projectRecents: hooks.coreProjectRecents
    });
    bindAgentSetupCoreHooks({
      projectRecents: hooks.coreProjectRecents
    });
    bindViewedImagesCoreHooks({
      projectViewedImages: hooks.coreProjectViewedImages
    });
    bindDomainCoreHooks({
      projectTurns: hooks.coreProjectTurns,
      projectTaskIndex: hooks.coreProjectTaskIndex
    });
    bindAgentNeedsYouCore(hooks.coreProjectNeedsYou);
    bindSessionSearchCore(projectionWorker(hooks.coreProjectSessionSearch));
    bindInboxCore(projectionWorker(hooks.coreProjectInbox));
    bindSidebarChatsCore(projectionWorker(hooks.coreProjectSidebarChats));
    bindFoldChangesCore(projectionWorker(hooks.coreProjectFoldChanges));
    bindSideFoldCore(projectionWorker(hooks.coreProjectSideFold));
    bindModelNamesCore(projectionWorker(hooks.coreProjectModelNames));
    bindPermissionTitleCore(projectionWorker(hooks.coreProjectPermissionTitle));
    bindTokenFormatCore(projectionWorker(hooks.coreProjectTokenCount));
    bindToolNamesCore(projectionWorker(hooks.coreProjectToolNames));
    bindNavigationCore(projectionWorker(hooks.coreProjectNavigation));
    bindUsageWindowsCore(projectionWorker(hooks.coreProjectUsageWindows));
    bindFileKindsCore(projectionWorker(hooks.coreProjectFileKinds));
    bindForwardCore(projectionWorker(hooks.coreProjectForward));
    bindTimeRuleCore(projectionWorker(hooks.coreProjectTimeRule));
    bindAgentNamesCore(projectionWorker(hooks.coreProjectAgentNames));
    bindRewindEditCore(projectionWorker(hooks.coreProjectRewindEdit));
    bindReplyLanguageCore(projectionWorker(hooks.coreProjectReplyLanguage));
    bindFileTypesCore(projectionWorker(hooks.coreProjectFileTypesExt), byteWorker(hooks.coreProjectFileTypes));
    bindBackgroundFoldCore(projectionWorker(hooks.coreProjectBackgroundFold));
    bindCardActionsCore(projectionWorker(hooks.coreProjectCardActions));
    bindTriageCore(projectionWorker(hooks.coreProjectTriage));
    bindScreenTierLadderCore(projectionWorker(hooks.coreProjectScreenTierLadder));
    bindScreenVideoCore(projectionWorker(hooks.coreProjectScreenVideo));
    bindSessionInfoCore(projectionWorker(hooks.coreProjectSessionInfo));
    bindMainChatBackgroundCore(projectionWorker(hooks.coreProjectMainChatBackground));
    bindDeepLinksCore(projectionWorker(hooks.coreProjectDeepLinks));
    bindInjectedCore(projectionWorker(hooks.coreProjectInjected));
    bindChatExportCore(projectionWorker(hooks.coreProjectChatExport));
    bindDueGroupsCore(projectionWorker(hooks.coreProjectDueGroups));
    bindGraphLayoutCore(projectionWorker(hooks.coreProjectGraphLayout));
    bindMinutesWaitCore(projectionWorker(hooks.coreProjectMinutesWait));
    bindInboxSourcesCore(projectionWorker(hooks.coreProjectInboxSources));
    bindCountsViewsCore(projectionWorker(hooks.coreProjectCountsViews));
    if (hooks.coreProjectAgentViews) {
      AgentViewCore.fallback = hooks.coreProjectAgentViews;
    }
  });
  registerCoreProjectionCacheClearer((): void => {
    clearInteractionDecisionCaches();
    clearSessionSearchCore();
    clearInboxCore();
    clearSidebarChatsCore();
    clearFoldChangesCore();
    clearSideFoldCore();
    clearModelNamesCore();
    clearPermissionTitleCore();
    clearTokenFormatCore();
    clearToolNamesCore();
    clearNavigationCore();
    clearUsageWindowsCore();
    clearFileKindsCore();
    clearForwardCore();
    clearTimeRuleCore();
    clearAgentNamesCore();
    clearRewindEditCore();
    clearReplyLanguageCore();
    clearFileTypesCore();
    clearBackgroundFoldCore();
    clearCardActionsCore();
    clearTriageCore();
    clearScreenTierLadderCore();
    clearScreenVideoCore();
    clearSessionInfoCore();
    clearMainChatBackgroundCore();
    clearDeepLinksCore();
    clearInjectedCore();
    clearChatExportCore();
    clearDueGroupsCore();
    clearGraphLayoutCore();
    clearMinutesWaitCore();
    clearInboxSourcesCore();
    clearCountsViewsCore();
  });
}

// Probe each optional export separately. An older module can throw on lookup as well as on call.
function displayReplay<I>(available: () => boolean, project: (input: I) => string): ((input: I) => string) | undefined {
  try {
    if (!available()) return undefined;
  } catch (_) {
    return undefined;
  }
  return (input: I): string => {
    try {
      return project(input);
    } catch (_) {
      return '';
    }
  };
}

function buildNativeCoreHooks(): CoreProjectionHooks {
  const hooks: CoreProjectionHooks = {};
  hooks.coreProjectBackgroundFold = optionalWorker(() => typeof native.coreProjectBackgroundFold === 'function', projectBackgroundFold);
  hooks.coreProjectCardActions = optionalWorker(() => typeof native.coreProjectCardActions === 'function', projectCardActions);
  hooks.coreProjectTriage = optionalWorker(() => typeof native.coreProjectTriage === 'function', projectTriage);
  // Probe each replay separately. Neither older symbols nor these new ones may hide a sibling.
  bindLinkRouting(hooks);
  // Register the transferable functions themselves, not the replay wrapper's capturing closure.
  hooks.coreProjectPermissionTitle = optionalWorker(() => typeof native.coreProjectPermissionTitle === 'function', projectPermissionTitle);
  hooks.coreProjectTokenCount = optionalWorker(() => typeof native.coreProjectTokenCount === 'function', projectTokenCount);
  hooks.coreProjectToolNames = optionalWorker(() => typeof native.coreProjectToolNames === 'function', projectToolNames);
  hooks.coreProjectSideFold = optionalWorker(() => typeof native.coreProjectSideFold === 'function', projectSideFold);
  hooks.coreProjectModelNames = optionalWorker(() => typeof native.coreProjectModelNames === 'function', projectModelNames);
  hooks.coreProjectMainChatBackground = optionalWorker(() => typeof native.coreProjectMainChatBackground === 'function', projectMainChatBackground);
  hooks.coreProjectDeepLinks = optionalWorker(() => typeof native.coreProjectDeepLinks === 'function', projectDeepLinks);
  hooks.coreProjectInjected = optionalWorker(() => typeof native.coreProjectInjected === 'function', projectInjected);
  hooks.coreProjectStarPrompt = displayReplay(() => typeof native.coreProjectStarPrompt === 'function',
    (input: string): string => native.coreProjectStarPrompt(input));
  hooks.coreProjectFileKinds = optionalWorker(() => typeof native.coreProjectFileKinds === 'function', projectFileKinds);
  hooks.coreProjectCountsViews = optionalWorker(() => typeof native.coreProjectCountsViews === 'function', projectCountsViews);
  hooks.coreProjectReplyLanguage = optionalWorker(() => typeof native.coreProjectReplyLanguage === 'function', projectReplyLanguage);
  hooks.coreProjectLookColors = displayReplay(() => typeof native.coreProjectLookColors === 'function',
    (rgba: Uint8Array): string => native.coreProjectLookColors(rgba));
  hooks.coreProjectNavigation = optionalWorker(() => typeof native.coreProjectNavigation === 'function', projectNavigation);
  hooks.coreProjectUsageWindows = optionalWorker(() => typeof native.coreProjectUsageWindows === 'function', projectUsageWindows);
  hooks.coreProjectAgentNames = optionalWorker(() => typeof native.coreProjectAgentNames === 'function', projectAgentNames);
  hooks.coreProjectForward = optionalWorker(() => typeof native.coreProjectForward === 'function', projectForward);
  hooks.coreProjectTimeRule = optionalWorker(() => typeof native.coreProjectTimeRule === 'function', projectTimeRule);
  hooks.coreProjectInputClip = displayReplay(() => typeof native.coreProjectInputClip === 'function',
    (input: string): string => native.coreProjectInputClip(input));
  hooks.coreProjectRewindEdit = optionalWorker(() => typeof native.coreProjectRewindEdit === 'function', projectRewindEdit);
  hooks.coreProjectGraphLayout = optionalWorker(() => typeof native.coreProjectGraphLayout === 'function', projectGraphLayout);
  hooks.coreProjectMinutesWait = optionalWorker(() => typeof native.coreProjectMinutesWait === 'function', projectMinutesWait);
  hooks.coreProjectPromptCache = displayReplay(() => typeof native.coreProjectPromptCache === 'function',
    (input: string): string => native.coreProjectPromptCache(input));
  hooks.coreProjectSessionInfo = optionalWorker(() => typeof native.coreProjectSessionInfo === 'function', projectSessionInfo);
  hooks.coreProjectProviderImportLink = displayReplay(() => typeof native.coreProjectProviderImportLink === 'function',
    (input: string): string => native.coreProjectProviderImportLink(input));
  hooks.coreProjectInboxSources = optionalWorker(() => typeof native.coreProjectInboxSources === 'function', projectInboxSources);
  hooks.coreProjectBotSessions = displayReplay(() => typeof native.coreProjectBotSessions === 'function',
    (input: string): string => native.coreProjectBotSessions(input));
  hooks.coreProjectPassedUpCards = displayReplay(() => typeof native.coreProjectPassedUpCards === 'function',
    (input: string): string => native.coreProjectPassedUpCards(input));
  hooks.coreProjectChatExport = optionalWorker(() => typeof native.coreProjectChatExport === 'function', projectChatExport);
  hooks.coreProjectDueGroups = optionalWorker(() => typeof native.coreProjectDueGroups === 'function', projectDueGroups);
  hooks.coreProjectAttentionDecay = displayReplay(() => typeof native.coreProjectAttentionDecay === 'function',
    (input: string): string => native.coreProjectAttentionDecay(input));
  hooks.coreProjectScreenInput = displayReplay(() => typeof native.coreProjectScreenInput === 'function',
    (input: string): string => native.coreProjectScreenInput(input));
  hooks.coreProjectApprovalPolicy = displayReplay(() => typeof native.coreProjectApprovalPolicy === 'function',
    (input: string): string => native.coreProjectApprovalPolicy(input));
  hooks.coreProjectScreenLink = displayReplay(() => typeof native.coreProjectScreenLink === 'function',
    (input: string): string => native.coreProjectScreenLink(input));
  hooks.coreProjectScreenVideo = optionalWorker(() => typeof native.coreProjectScreenVideo === 'function', projectScreenVideo);
  hooks.coreProjectScreenTierLadder = optionalWorker(() => typeof native.coreProjectScreenTierLadder === 'function', projectScreenTierLadder);
  hooks.coreProjectScreenTierSignals = displayReplay(() => typeof native.coreProjectScreenTierSignals === 'function',
    (input: string): string => native.coreProjectScreenTierSignals(input));
  hooks.coreProjectScreenTierPolicy = displayReplay(() => typeof native.coreProjectScreenTierPolicy === 'function',
    (input: string): string => native.coreProjectScreenTierPolicy(input));
  hooks.coreProjectTodoWrites = displayReplay(() => typeof native.coreProjectTodoWrites === 'function',
    (input: string): string => native.coreProjectTodoWrites(input));
  hooks.coreProjectComments = displayReplay(() => typeof native.coreProjectComments === 'function',
    (input: string): string => native.coreProjectComments(input));
  hooks.coreProjectMapTiles = displayReplay(() => typeof native.coreProjectMapTiles === 'function',
    (input: string): string => native.coreProjectMapTiles(input));
  hooks.coreProjectSpeakersAlign = displayReplay(() => typeof native.coreProjectSpeakersAlign === 'function',
    (input: string): string => native.coreProjectSpeakersAlign(input));
  hooks.coreProjectAgentHighlights = displayReplay(() => typeof native.coreProjectAgentHighlights === 'function',
    (input: string): string => native.coreProjectAgentHighlights(input));
  hooks.coreProjectTodoPush = displayReplay(() => typeof native.coreProjectTodoPush === 'function',
    (input: string): string => native.coreProjectTodoPush(input));
  hooks.coreProjectSpeakersNames = displayReplay(() => typeof native.coreProjectSpeakersNames === 'function',
    (input: string): string => native.coreProjectSpeakersNames(input));
  hooks.coreProjectMinutesOverview = displayReplay(() => typeof native.coreProjectMinutesOverview === 'function',
    (input: string): string => native.coreProjectMinutesOverview(input));
  hooks.coreProjectMinutesDebates = displayReplay(() => typeof native.coreProjectMinutesDebates === 'function',
    (input: string): string => native.coreProjectMinutesDebates(input));
  hooks.coreProjectTodoCounts = displayReplay(() => typeof native.coreProjectTodoCounts === 'function',
    (input: string): string => native.coreProjectTodoCounts(input));
  hooks.coreProjectPrefScope = displayReplay(() => typeof native.coreProjectPrefScope === 'function',
    (input: string): string => native.coreProjectPrefScope(input));
  hooks.coreProjectFileTypesExt = optionalWorker(() => typeof native.coreProjectFileTypesExt === 'function', projectFileTypesExt);
  hooks.coreProjectFileTypes = optionalWorker(() => typeof native.coreProjectFileTypes === 'function', projectFileTypes);
  hooks.coreProjectAgentBots = displayReplay(() => typeof native.coreProjectAgentBots === 'function',
    (input: string): string => native.coreProjectAgentBots(input));
  hooks.coreProjectAttention = displayReplay(() => typeof native.coreProjectAttention === 'function',
    (input: string): string => native.coreProjectAttention(input));
  try {
    if (typeof native.coreProjectSort === 'function') {
      hooks.coreProjectSort = (input: string): string => native.coreProjectSort(input);
    }
    if (typeof native.coreProjectAgentViews === 'function') {
      hooks.coreProjectAgentViews = (input: string): string => native.coreProjectAgentViews(input);
    }
    if (typeof native.coreProjectNeedsYou === 'function') {
      hooks.coreProjectNeedsYou = (input: string): string => native.coreProjectNeedsYou(input);
    }
    if (typeof native.coreProjectAnswer === 'function') {
      hooks.coreProjectAnswer = (input: string): string => native.coreProjectAnswer(input);
    }
    if (typeof native.coreDisplayAnswer === 'function') {
      hooks.coreDisplayAnswer = (label: string): string => native.coreDisplayAnswer(label);
    }
    if (typeof native.coreProjectStreamChunks === 'function') {
      hooks.coreProjectStreamChunks = (input: string): string => native.coreProjectStreamChunks(input);
    }
    if (typeof native.coreProjectStreamRepair === 'function') {
      hooks.coreProjectStreamRepair = (input: string): string => native.coreProjectStreamRepair(input);
    }
    if (typeof native.coreProjectPlainOpenFence === 'function') {
      hooks.coreProjectPlainOpenFence = (input: string): string => native.coreProjectPlainOpenFence(input);
    }
    if (typeof native.coreProjectViewedImages === 'function') {
      hooks.coreProjectViewedImages = (input: string): string => native.coreProjectViewedImages(input);
    }
    if (typeof native.coreProjectRecents === 'function') {
      hooks.coreProjectRecents = (input: string): string => native.coreProjectRecents(input);
    }
    if (typeof native.coreProjectTaskIndex === 'function') {
      hooks.coreProjectTaskIndex = (input: string): string => native.coreProjectTaskIndex(input);
    }
    if (typeof native.coreProjectTurns === 'function') {
      hooks.coreProjectTurns = (input: string): string => native.coreProjectTurns(input);
    }
    if (typeof native.coreProjectMarkdown === 'function') {
      hooks.coreProjectMarkdown = (input: string): string => native.coreProjectMarkdown(input);
    }
    // Probe optional replays last. A failed call must not replace a valid result with a zero tray.
    if (typeof native.coreProjectEntries === 'function') {
      hooks.coreProjectEntries = (input: string): string => {
        try {
          return native.coreProjectEntries(input);
        } catch (_) {
          return '';
        }
      };
    }
    if (typeof native.coreProjectSidebarChats === 'function') {
      hooks.coreProjectSidebarChats = projectSidebarChats;
    }
    if (typeof native.coreProjectSessionSearch === 'function') {
      hooks.coreProjectSessionSearch = projectSessionSearch;
    }
    if (typeof native.coreProjectChatSearch === 'function') {
      hooks.coreProjectChatSearch = (input: string): string => {
        try {
          return native.coreProjectChatSearch(input);
        } catch (_) {
          // No projection available. A successful item with no searchable fields still returns JSON.
          return '';
        }
      };
    }
    if (typeof native.coreProjectInbox === 'function') {
      hooks.coreProjectInbox = projectInbox;
    }
    if (typeof native.coreProjectFoldChanges === 'function') {
      hooks.coreProjectFoldChanges = projectFoldChanges;
    }
    // Replay only. Keep optional probes after the hooks used on production paths.
    if (typeof native.coreProjectFoldSources === 'function') {
      hooks.coreProjectFoldSources = (input: string): string => {
        try {
          return native.coreProjectFoldSources(input);
        } catch (_) {
          return '';
        }
      };
    }
  } catch (_) {
    return hooks;
  }
  return hooks;
}

function bindLinkRouting(hooks: CoreProjectionHooks): void {
  try {
    if (typeof native.coreProjectLinkRouting !== 'function') return;
    hooks.coreProjectLinkRouting = (input: string): string => {
      try {
        return native.coreProjectLinkRouting(input);
      } catch (_) {
        return '';
      }
    };
  } catch (_) {
    return;
  }
}

/**
 * Registers all already-exported `libpersona_core_ohos.so` projection symbols once into `CoreProjections`
 * and propagates them to `StreamMarkdown`, `InteractionDecision`, `AssistantRecentChats`,
 * `AgentLaunchChoices`, `MessageImageGallery`, `Domain`, `AgentAttention`, `AssistantSearch`, Inbox and `AgentViewCore`.
 */
export function registerNativeCoreProjections(): string[] {
  ensureProjectionTargetsAttached();
  const hooks = buildNativeCoreHooks();
  registerCoreProjections(hooks);
  return nativeCoreExportNames(hooks);
}

/** Unbinds native projection hooks and restores pure-TS fallbacks (used by parity tests). */
export function resetNativeCoreProjections(): void {
  ensureProjectionTargetsAttached();
  resetCoreProjections();
}

export function clearNativeCoreCaches(): void {
  clearCoreProjectionCaches();
}

export function nativeCoreAvailable(): boolean {
  return nativeCoreExportNames(buildNativeCoreHooks()).length > 0;
}

export function nativeCoreExportNames(hooks: CoreProjectionHooks = buildNativeCoreHooks()): string[] {
  const names: string[] = [];
  if (hooks.coreProjectSort) names.push('coreProjectSort');
  if (hooks.coreProjectAgentViews) names.push('coreProjectAgentViews');
  if (hooks.coreProjectNeedsYou) names.push('coreProjectNeedsYou');
  if (hooks.coreProjectEntries) names.push('coreProjectEntries');
  if (hooks.coreProjectTriage) names.push('coreProjectTriage');
  if (hooks.coreProjectSidebarChats) names.push('coreProjectSidebarChats');
  if (hooks.coreProjectFoldChanges) names.push('coreProjectFoldChanges');
  if (hooks.coreProjectFoldSources) names.push('coreProjectFoldSources');
  if (hooks.coreProjectBackgroundFold) names.push('coreProjectBackgroundFold');
  if (hooks.coreProjectMainChatBackground) names.push('coreProjectMainChatBackground');
  if (hooks.coreProjectSessionSearch) names.push('coreProjectSessionSearch');
  if (hooks.coreProjectChatSearch) names.push('coreProjectChatSearch');
  if (hooks.coreProjectInbox) names.push('coreProjectInbox');
  if (hooks.coreProjectDeepLinks) names.push('coreProjectDeepLinks');
  if (hooks.coreProjectSideFold) names.push('coreProjectSideFold');
  if (hooks.coreProjectCardActions) names.push('coreProjectCardActions');
  if (hooks.coreProjectLinkRouting) names.push('coreProjectLinkRouting');
  if (hooks.coreProjectPermissionTitle) names.push('coreProjectPermissionTitle');
  if (hooks.coreProjectInjected) names.push('coreProjectInjected');
  if (hooks.coreProjectStarPrompt) names.push('coreProjectStarPrompt');
  if (hooks.coreProjectModelNames) names.push('coreProjectModelNames');
  if (hooks.coreProjectFileKinds) names.push('coreProjectFileKinds');
  if (hooks.coreProjectCountsViews) names.push('coreProjectCountsViews');
  if (hooks.coreProjectTokenCount) names.push('coreProjectTokenCount');
  if (hooks.coreProjectToolNames) names.push('coreProjectToolNames');
  if (hooks.coreProjectReplyLanguage) names.push('coreProjectReplyLanguage');
  if (hooks.coreProjectLookColors) names.push('coreProjectLookColors');
  if (hooks.coreProjectNavigation) names.push('coreProjectNavigation');
  if (hooks.coreProjectUsageWindows) names.push('coreProjectUsageWindows');
  if (hooks.coreProjectAgentNames) names.push('coreProjectAgentNames');
  if (hooks.coreProjectForward) names.push('coreProjectForward');
  if (hooks.coreProjectTimeRule) names.push('coreProjectTimeRule');
  if (hooks.coreProjectInputClip) names.push('coreProjectInputClip');
  if (hooks.coreProjectRewindEdit) names.push('coreProjectRewindEdit');
  if (hooks.coreProjectGraphLayout) names.push('coreProjectGraphLayout');
  if (hooks.coreProjectMinutesWait) names.push('coreProjectMinutesWait');
  if (hooks.coreProjectPromptCache) names.push('coreProjectPromptCache');
  if (hooks.coreProjectSessionInfo) names.push('coreProjectSessionInfo');
  if (hooks.coreProjectProviderImportLink) names.push('coreProjectProviderImportLink');
  if (hooks.coreProjectInboxSources) names.push('coreProjectInboxSources');
  if (hooks.coreProjectBotSessions) names.push('coreProjectBotSessions');
  if (hooks.coreProjectPassedUpCards) names.push('coreProjectPassedUpCards');
  if (hooks.coreProjectChatExport) names.push('coreProjectChatExport');
  if (hooks.coreProjectDueGroups) names.push('coreProjectDueGroups');
  if (hooks.coreProjectAttentionDecay) names.push('coreProjectAttentionDecay');
  if (hooks.coreProjectScreenInput) names.push('coreProjectScreenInput');
  if (hooks.coreProjectApprovalPolicy) names.push('coreProjectApprovalPolicy');
  if (hooks.coreProjectScreenLink) names.push('coreProjectScreenLink');
  if (hooks.coreProjectScreenVideo) names.push('coreProjectScreenVideo');
  if (hooks.coreProjectScreenTierLadder) names.push('coreProjectScreenTierLadder');
  if (hooks.coreProjectScreenTierSignals) names.push('coreProjectScreenTierSignals');
  if (hooks.coreProjectScreenTierPolicy) names.push('coreProjectScreenTierPolicy');
  if (hooks.coreProjectTodoWrites) names.push('coreProjectTodoWrites');
  if (hooks.coreProjectComments) names.push('coreProjectComments');
  if (hooks.coreProjectMapTiles) names.push('coreProjectMapTiles');
  if (hooks.coreProjectSpeakersAlign) names.push('coreProjectSpeakersAlign');
  if (hooks.coreProjectAgentHighlights) names.push('coreProjectAgentHighlights');
  if (hooks.coreProjectTodoPush) names.push('coreProjectTodoPush');
  if (hooks.coreProjectSpeakersNames) names.push('coreProjectSpeakersNames');
  if (hooks.coreProjectMinutesOverview) names.push('coreProjectMinutesOverview');
  if (hooks.coreProjectMinutesDebates) names.push('coreProjectMinutesDebates');
  if (hooks.coreProjectTodoCounts) names.push('coreProjectTodoCounts');
  if (hooks.coreProjectPrefScope) names.push('coreProjectPrefScope');
  if (hooks.coreProjectFileTypesExt) names.push('coreProjectFileTypesExt');
  if (hooks.coreProjectFileTypes) names.push('coreProjectFileTypes');
  if (hooks.coreProjectAnswer) names.push('coreProjectAnswer');
  if (hooks.coreDisplayAnswer) names.push('coreDisplayAnswer');
  if (hooks.coreProjectStreamChunks) names.push('coreProjectStreamChunks');
  if (hooks.coreProjectStreamRepair) names.push('coreProjectStreamRepair');
  if (hooks.coreProjectPlainOpenFence) names.push('coreProjectPlainOpenFence');
  if (hooks.coreProjectViewedImages) names.push('coreProjectViewedImages');
  if (hooks.coreProjectRecents) names.push('coreProjectRecents');
  if (hooks.coreProjectTaskIndex) names.push('coreProjectTaskIndex');
  if (hooks.coreProjectTurns) names.push('coreProjectTurns');
  if (hooks.coreProjectMarkdown) names.push('coreProjectMarkdown');
  if (hooks.coreProjectAgentBots) names.push('coreProjectAgentBots');
  if (hooks.coreProjectAttention) names.push('coreProjectAttention');
  return names;
}

/**
 * Registers the production `PersonaCore` (`libpersona_core_ohos.so`) factory once
 * so `CoreContinuityDriver` / `TranscriptModel` runs chat continuity in the shared Rust core.
 */
export function registerNativeCoreContinuity(): boolean {
  try {
    if (
      typeof native.coreCreateWithChat === 'function' ||
      typeof native.coreCreate === 'function'
    ) {
      registerContinuityCoreFactory((): ContinuityCoreClient => new PersonaCore());
      return true;
    }
  } catch (_) {
    return false;
  }
  return false;
}

/** Unbinds the native continuity factory (tests / fallback parity). */
export function resetNativeCoreContinuity(): void {
  registerContinuityCoreFactory(null);
}

export function nativeCoreContinuityAvailable(): boolean {
  return hasContinuityCoreFactory();
}

/** Older bindings keep continuity and the relational cache. Erasure must still work without a runtime. */
export function registerNativeCoreStorage(): boolean {
  try {
    if (typeof native.coreConfig === 'function' && typeof native.coreCreate === 'function' &&
      typeof native.coreDispatch === 'function' && typeof native.coreDrain === 'function' &&
      typeof native.coreDrainLaunch === 'function' && typeof native.coreFlush === 'function' &&
      typeof native.coreClose === 'function') {
      registerStorageCoreFactory((): NativeStorage => new NativeStorage(), eraseCoreDirectory);
      return true;
    }
  } catch (_) {
    storageDiagnostic('probe');
  }
  registerStorageCoreFactory(null, eraseCoreDirectory);
  storageDiagnostic('unavailable');
  return false;
}

// Only the handle and owned command bytes cross isolates. The runtime registry is process-wide.
@Concurrent
function runSync(handle: number, bytes: Uint8Array): Uint8Array {
  return native.coreSync(handle, bytes);
}

async function executeSync(handle: number, bytes: Uint8Array): Promise<Uint8Array> {
  return await taskpool.execute(new taskpool.Task(runSync, handle, bytes)) as Uint8Array;
}

class NativeSyncClient implements SyncCoreClient {
  private readonly core = new PersonaCore();

  open(): void {
    // A sync-only runtime never dispatches chat actions or receives wakes.
    this.core.open({ changed: (): void => {}, run: (): void => {} });
  }

  now(): number { return systemDateTime.getUptime(systemDateTime.TimeType.STARTUP); }
  sync(command: SyncCommand): Promise<SyncReply> { return this.core.sync(command, executeSync); }
  close(): void { this.core.close(); }
}

export function registerNativeCoreSync(): boolean {
  registerSyncCoreFactory(null);
  try {
    if (typeof native.coreSync !== 'function' || typeof native.coreCreate !== 'function' ||
      typeof native.coreConfig !== 'function' || typeof native.coreClose !== 'function') return false;
    registerSyncCoreFactory((): SyncCoreClient => new NativeSyncClient());
    return true;
  } catch (_) {
    return false;
  }
}
