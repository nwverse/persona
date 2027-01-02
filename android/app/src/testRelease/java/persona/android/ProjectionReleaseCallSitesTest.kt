package persona.android

import java.io.File
import java.net.JarURLConnection
import org.junit.Assert.assertFalse
import org.junit.Test

class ProjectionReleaseCallSitesTest {
    @Test fun compileTimeStubsContainNoSyntheticCallbacks() {
        for (name in listOf("persona.core.data.ProjectionAdapters", "persona.android.ui.ShellLinkProjectionKt",
            "persona.android.DesignProjectionBindingKt", "persona.core.designsystem.DesignProjectionsKt",
            "persona.feature.agents.taskskernel.DueProjectionsKt",
            "persona.feature.chat.ChatProjectionsKt", "persona.feature.settings.SettingsProjectionsKt")) {
            val stub = Class.forName(name, false, javaClass.classLoader)
            assertFalse(name, stub.declaredMethods.any { it.isSynthetic || it.name.contains("\$lambda") })
            assertFalse(name, stub.declaredFields.any { it.isSynthetic || !it.type.isPrimitive && it.type != stub })
        }
    }

    @Test fun unshrunkReleaseContainsNoCallsToObservers() {
        for (name in listOf("persona/core/data/AnsweredSessionsKt", "persona/feature/assistant/AssistantFullSearchKt",
            "persona/core/data/KotlinAgentListAdapter", "persona/core/domain/answer/AnswerBuilder",
            "persona/core/domain/tasks/AssistantConversation", "persona/core/domain/tasks/BackgroundRoundsKt",
            "persona/feature/agents/AgentHistoryKt", "persona/feature/chat/ChatPageStateKt", "persona/feature/chat/ChildSessionCardsKt",
            "persona/core/domain/rewind/RewindEligibilityKt", "persona/core/domain/rewind/Rewind", "persona/core/domain/rewind/BranchView",
            "persona/feature/chat/InPlaceEditStateKt", "persona/feature/chat/BranchHistoryController",
            "persona/feature/chat/ChatLinkContext", "persona/feature/chat/ForwardMessage", "persona/feature/chat/ForwardKt",
            "persona/feature/chat/MessageExtrasKt", "persona/feature/agents/AgentsStateKt",
            "persona/feature/chat/InteractionPanelKt", "persona/feature/chat/ChatModelPillKt", "persona/feature/chat/ReplyModelLabelKt",
            "persona/android/PersonaApp", "persona/core/designsystem/StarPromptStore", "persona/core/designsystem/AgentMarkOfKt",
            "persona/core/domain/StarPromptKt", "persona/core/domain/InjectedMessagesKt", "persona/core/domain/lines/LineItem",
            "persona/feature/assistant/AssistantDataKt", "persona/feature/assistant/OrthogonalPinsProjectionKt",
            "persona/feature/files/FilesScreenKt", "persona/feature/chat/AttachedPhotosKt",
            "persona/feature/chat/ChatSearchKt", "persona/feature/chat/InjectedLineKt", "persona/feature/chat/ProgressAgentMetaKt",
            "persona/core/data/SidebarNavigationRepository", "persona/feature/settings/SidebarVisibilityKt",
            "persona/android/quota/QuotaSnapshotKt", "persona/core/domain/usage/UsageRulesKt",
            "persona/feature/chat/ReplyTranslationHost", "persona/feature/chat/ReplyTranslationManagerKt",
            "persona/core/data/CountsViewRepository", "persona/feature/chat/ChatLinks", "persona/feature/chat/ContentPresentationKt",
            "persona/feature/chat/PermissionApprovalPresentationKt",
            "persona/feature/settings/ExtensionGraphLayout", "persona/feature/settings/ExtensionGraphKt",
            "persona/feature/inbox/InboxSourceAvailabilityKt", "persona/android/di/ChatWiringModuleKt", "persona/android/di/GroupStack",
            "persona/feature/agents/AgentsBotsKt", "persona/feature/agents/AgentsViewModel",
            "persona/feature/agents/taskskernel/PersonalTodosController", "persona/feature/agents/taskskernel/TasksKernelFormat",
            "persona/platform/notify/NotificationPolicy", "persona/platform/notify/OngoingAction",
            "persona/core/domain/answer/ApprovalPolicy", "persona/core/contracts/TokenFormat",
            "persona/core/domain/tasks/TodoAnswerDeliveryTracker", "persona/core/data/TodoSendStateRepository",
            "persona/feature/agents/taskskernel/CoreTasksController", "persona/feature/machines/TodayTokensCardKt",
            "persona/feature/assistant/UsageCalendarKt", "persona/feature/assistant/overview/OverviewTilesKt",
            "persona/feature/chat/ContextUsage", "persona/core/domain/sort/AgentBotsKt",
            "persona/core/domain/tasks/TrayNeedsYouKt", "persona/core/domain/tasks/TodoDueGroupsKt",
            "persona/core/hub/HttpTasksApi", "persona/android/di/GroupAgentBotsKt",
            "persona/core/hub/HttpChatActions", "persona/core/hub/SessionInfoFallbackKt", "persona/core/data/HubChatRepository",
            "persona/feature/inbox/InboxScreenKt", "persona/feature/chat/AssistantTraysKt", "persona/android/ui/ShellLinksKt")) {
            val root = checkNotNull(javaClass.getResource("/$name.class")) { name }
            // Suspend blocks, remembered calculations and Compose lambdas can move into generated siblings.
            val siblings = when (root.protocol) {
                "jar" -> (root.openConnection() as JarURLConnection).jarFile.entries().asSequence().map { it.name }
                "file" -> File(root.toURI()).parentFile.listFiles()!!.asSequence().map { "${name.substringBeforeLast('/')}/${it.name}" }
                else -> error("Unexpected classpath protocol")
            }
            val classes = siblings.filter { it == "$name.class" || (it.startsWith("$name\$") && it.endsWith(".class")) }.toList()
            check("$name.class" in classes)
            for (file in classes) {
                val code = checkNotNull(javaClass.getResourceAsStream("/$file")).use { it.readBytes().toString(Charsets.ISO_8859_1) }
                for (ref in listOf("persona/core/data/ProjectionAdapters", "persona/core/rustcore/RustCoreProjections",
                    "persona/core/data/ShadowAnswerStepAdapter", "persona/core/data/ShadowBackgroundFoldAdapter",
                    "persona/core/data/ShadowSortOrderAdapter", "projectAnswer", "projectBackgroundFold", "projectSort",
                    "answerStep", "sortOrder", "persona/core/data/ShadowSidebarChatsAdapter", "persona/core/data/ShadowChatSearchAdapter",
                    "persona/core/data/ShadowFileKindsAdapter", "projectSidebarChats", "projectChatSearch", "projectFileKinds",
                    "observeChatSearch", "sidebarChats", "persona/core/data/ShadowEntriesAdapter", "persona/core/data/ShadowTriageAdapter",
                    "persona/core/data/ShadowDeepLinksAdapter", "persona/core/data/ShadowProjectionWorker",
                    "persona/core/data/ShadowSideFoldAdapter", "persona/core/data/ShadowCardActionsAdapter",
                    "persona/core/data/ShadowModelNamesAdapter", "projectSideFold", "projectCardActions", "projectModelNames",
                    "persona/core/data/ShadowCountsViewAdapter", "persona/core/data/ShadowToolNamesAdapter",
                    "persona/core/data/ShadowLinkPermissionAdapter", "persona/core/data/ObservedLink", "persona/core/data/ObservedTitle",
                    "projectCountsViews", "projectToolNames", "projectLinkRouting", "projectPermissionTitle",
                    "persona/core/data/ShadowNavigationAdapter", "persona/core/data/ObservedSidebar",
                    "persona/core/data/ShadowUsageWindowsAdapter", "persona/core/data/ShadowReplyLanguageAdapter",
                    "projectNavigation", "projectUsageWindows", "projectReplyLanguage", "sidebarAlias", "restoredSidebarKeys",
                    "persona/feature/settings/SettingsProjectionsKt", "observeSidebarVisibility", "observeReplyLanguage",
                    "persona/core/data/ShadowGraphLayoutAdapter", "persona/core/data/ObservedGraphLayout", "observeGraphLayout",
                    "persona/core/data/ShadowSessionActions", "persona/core/data/ShadowSessionInfoAdapter",
                    "persona/core/data/ShadowAgentBotsAdapter", "persona/core/data/ShadowPassedUpCardsAdapter",
                    "persona/core/data/ShadowDueGroupsAdapter", "persona/core/data/ShadowDueTasks", "observePersonalDue",
                    "persona/feature/chat/policy/ApprovalPolicy",
                    "persona/core/data/ShadowApprovalPolicyAdapter", "persona/core/data/ShadowTodoWritesAdapter",
                    "persona/core/data/ShadowTokenCountAdapter", "projectApprovalPolicy", "projectTodoWrites", "projectTokenCount",
                    "projectAgentBots", "projectPassedUpCards", "projectDueGroups", "taskskernel/DueProjectionsKt",
                    "persona/core/data/ShadowInboxSourcesAdapter", "projectGraphLayout", "projectSessionInfo", "projectInboxSources",
                    "persona/core/data/ShadowRewindAdapter", "persona/core/data/ShadowForwardAdapter", "persona/core/data/ShadowTimeRuleAdapter",
                    "persona/core/data/ObservedForward", "projectRewindEdit", "projectForward", "projectTimeRule",
                    "observeForwardRead", "observeForwardWrite",
                    "persona/core/data/ShadowInjectedAdapter", "persona/core/data/ShadowStarPromptAdapter",
                    "persona/core/data/ShadowAgentNamesAdapter", "projectInjected", "projectStarPrompt", "projectAgentNames",
                    "persona/core/designsystem/DesignProjections", "persona/android/DesignProjectionBindingKt", "installDesignProjections",
                    "observeDesignDecisions", "observeInjected", "observeStarPrompt", "observeExecutionName", "observeSessionName",
                    "persona/feature/chat/ChatProjectionsKt", "observeToolPresentation", "observeChatWebLink", "observePermissionTitle",
                    "persona/core/navigation/ShadowLinkDecisionKt", "shadowLinkDecision",
                    "persona/android/ui/ShellLinkProjectionKt", "observeShellLink")) {
                    assertFalse("$file -> $ref", code.contains(ref))
                }
            }
        }
    }
}
