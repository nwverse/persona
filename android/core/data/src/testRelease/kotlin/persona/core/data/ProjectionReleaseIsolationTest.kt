package persona.core.data

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ProjectionReleaseIsolationTest {
    @Test fun noWorkerAdaptersNativeWrappersOrRuntimeSwitch() {
        assertFalse(ProjectionAdapters.enabled)
        val stub = ProjectionAdapters::class.java.getResourceAsStream("ProjectionAdapters.class")!!.use { it.readBytes() }
        assertFalse(stub.toString(Charsets.ISO_8859_1).contains("persona/core/navigation/"))
        assertFalse(BuildConfig::class.java.declaredFields.any { it.name == "COMPARE_PROJECTIONS" })
        for (name in listOf("persona.core.data.ShadowNeedsYouAdapter", "persona.core.data.ShadowSessionSearchAdapter",
            "persona.core.data.ShadowInboxAdapter", "persona.core.data.ShadowEntriesAdapter",
            "persona.core.data.ShadowTriageAdapter", "persona.core.data.ShadowDeepLinksAdapter",
            "persona.core.data.ShadowSideFoldAdapter", "persona.core.data.ShadowCardActionsAdapter",
            "persona.core.data.ShadowModelNamesAdapter", "persona.core.data.ShadowModelNamesAdapter\$Sample",
            "persona.core.data.ShadowCountsViewAdapter", "persona.core.data.ShadowToolNamesAdapter",
            "persona.core.data.ShadowLinkPermissionAdapter", "persona.core.data.ObservedLink", "persona.core.data.ObservedTitle",
            "persona.core.data.ShadowNavigationAdapter", "persona.core.data.ObservedSidebar",
            "persona.core.data.ShadowUsageWindowsAdapter", "persona.core.data.ShadowReplyLanguageAdapter",
            "persona.core.data.ShadowInjectedAdapter", "persona.core.data.ShadowStarPromptAdapter",
            "persona.core.data.ShadowAgentNamesAdapter", "persona.core.data.ShadowAgentNamesAdapter\$Sample",
            "persona.core.data.ShadowRewindAdapter", "persona.core.data.ShadowForwardAdapter", "persona.core.data.ShadowTimeRuleAdapter",
            "persona.core.data.ObservedForwardBlock", "persona.core.data.ObservedForwardRead", "persona.core.data.ObservedForwardOrigin",
            "persona.core.data.ShadowSessionActions", "persona.core.data.ShadowSessionInfoAdapter",
            "persona.core.data.ShadowGraphLayoutAdapter", "persona.core.data.ObservedGraphLayout", "persona.core.data.ShadowInboxSourcesAdapter",
            "persona.core.data.ShadowAgentBotsAdapter", "persona.core.data.ShadowPassedUpCardsAdapter",
            "persona.core.data.ShadowDueGroupsAdapter", "persona.core.data.ShadowDueTasks",
            "persona.core.data.ShadowApprovalPolicyAdapter", "persona.core.data.ShadowTokenCountAdapter",
            "persona.core.data.ShadowTodoWritesAdapter", "persona.core.data.ShadowSidebarChatsAdapter",
            "persona.core.data.ShadowChatSearchAdapter", "persona.core.data.ShadowFileKindsAdapter",
            "persona.core.data.ShadowAnswerStepAdapter", "persona.core.data.ShadowBackgroundFoldAdapter",
            "persona.core.data.ShadowSortOrderAdapter", "persona.core.rustcore.RustCoreAnswer",
            "persona.core.data.ShadowTaskSnapshotKt", "persona.core.data.ShadowProjectionWorker",
            "persona.core.data.ProjectionKind", "persona.core.data.ProjectionRule",
            "persona.core.data.ProjectionDiagnostic", "persona.core.rustcore.RustCoreSort", "persona.core.rustcore.RustCoreProjections")) {
            assertTrue(name, runCatching { Class.forName(name, false, javaClass.classLoader) }.exceptionOrNull() is ClassNotFoundException)
        }
    }
}
