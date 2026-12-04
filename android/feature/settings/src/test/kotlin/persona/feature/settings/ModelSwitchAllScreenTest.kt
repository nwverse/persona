package persona.feature.settings

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ModelBinding
import persona.core.contracts.api.ModelBindingSummary
import persona.core.contracts.api.ModelBulkPurposeChange
import persona.core.contracts.api.ModelBulkSkippedItem
import persona.core.contracts.api.ModelCatalog
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelConversationPickOverride
import persona.core.contracts.api.ModelOverridesSummary
import persona.core.contracts.api.ModelProvider
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeNotFound
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelResetOverridesRequest
import persona.core.contracts.api.ModelResetOverridesResponse
import persona.core.contracts.api.ModelSwitchAllRequest
import persona.core.contracts.api.ModelSwitchAllResponse
import persona.core.contracts.api.ProviderModels
import persona.core.designsystem.AppStyle
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h2200dp-xhdpi")
class ModelSwitchAllScreenTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    @Before fun start() = AssistantManagerChoice.choose("example-hub", "assistant", "assistant")
    @After fun reset() = AssistantManagerChoice.reset()

    private val roster = ManagerRoster(
        listOf(HubManager("assistant", "Personal", online = true, isDefault = true)),
        "assistant",
    )

    private val catalog = ModelCatalog(
        purposes = listOf(
            ModelPurpose("assistant", "Main chat", "Everyday uses", effective = ModelBinding(provider = "launcher.codex", model = "gpt-5.4")),
            ModelPurpose("inbox.triage", "Information screening", "Everyday uses", kind = "api", effective = ModelBinding(provider = "api.fast", model = "gpt-5-mini")),
        ),
        providers = listOf(
            ModelProvider(id = "launcher.claude", name = "Claude Code", kind = "launcher", hidden = false),
            ModelProvider(id = "api.fast", name = "Fast API", kind = "api", hidden = false, model = "gpt-5-mini"),
        ),
    )

    @Test fun hidesBulkSectionOnOlderHub404() {
        val api = object : ModelConfiguration {
            override suspend fun catalog() = catalog
            override suspend fun purpose(id: String): ModelPurposeDetail = throw ModelPurposeNotFound(id)
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = ModelPurposeSave.Conflict
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
            override suspend fun modelOverrides(): ModelOverridesSummary? = null
        }
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    ModelConfigurationPage(api, onBack = {}, onPurpose = { _, _ -> })
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Main chat").assertIsDisplayed()
        rule.onNodeWithTag("model-switch-all-entry").assertDoesNotExist()
        rule.onNodeWithTag("model-reset-overrides-entry").assertDoesNotExist()
    }

    @Test fun previewDisplaysIncompatibleSkipsAndAppliesSwitchAndResetOverrides() {
        var appliedSwitch: ModelSwitchAllRequest? = null
        var appliedReset: ModelResetOverridesRequest? = null
        val pick = ModelConversationPickOverride(
            sessionId = "sess-42",
            title = "Refactor thread",
            current = ModelBindingSummary(provider = "launcher.codex", providerName = "Codex", model = "gpt-5.4"),
        )
        val api = object : ModelConfiguration {
            override suspend fun catalog() = catalog
            override suspend fun purpose(id: String): ModelPurposeDetail = throw ModelPurposeNotFound(id)
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = ModelPurposeSave.Conflict
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
            override suspend fun modelOverrides() = ModelOverridesSummary(conversationPicks = listOf(pick))
            override suspend fun switchAllModels(request: ModelSwitchAllRequest): ModelSwitchAllResponse {
                if (!request.dryRun) appliedSwitch = request
                return ModelSwitchAllResponse(
                    dryRun = request.dryRun,
                    applied = !request.dryRun,
                    target = ModelBindingSummary(provider = request.provider, providerName = "Claude Code", model = "sonnet"),
                    purposes = listOf(
                        ModelBulkPurposeChange(
                            purposeId = "assistant",
                            name = "Main chat",
                            before = ModelBindingSummary(providerName = "Codex", model = "gpt-5.4"),
                            after = ModelBindingSummary(providerName = "Claude Code", model = "sonnet"),
                        ),
                    ),
                    skipped = listOf(
                        ModelBulkSkippedItem(
                            purposeId = "inbox.triage",
                            name = "Information screening",
                            code = "incompatible",
                            reason = "Requires an API provider.",
                        ),
                    ),
                    rollbackId = if (!request.dryRun) "rb-1" else null,
                )
            }
            override suspend fun resetModelOverrides(request: ModelResetOverridesRequest): ModelResetOverridesResponse {
                if (!request.dryRun) appliedReset = request
                return ModelResetOverridesResponse(
                    dryRun = request.dryRun,
                    applied = !request.dryRun,
                    conversationPicks = if (request.clearConversationPicks) listOf(pick) else emptyList(),
                )
            }
        }

        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    ModelConfigurationPage(api, onBack = {}, onPurpose = { _, _ -> })
                }
            }
        }
        rule.waitForIdle()

        // 1. Open Switch all models, preview, verify incompatible skip shown, confirm apply.
        rule.onNodeWithTag("model-switch-all-entry").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("model-bulk-preview-button").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Information screening").assertIsDisplayed()
        rule.onNodeWithText("Requires an API provider.").assertIsDisplayed()
        rule.onNodeWithTag("model-bulk-apply-button").assertIsDisplayed().performClick()
        rule.waitForIdle()
        assertEquals("launcher.claude", appliedSwitch?.provider)

        // 2. Open Reset locked overrides, verify locked chat shown, confirm reset.
        rule.onNodeWithTag("model-reset-overrides-entry").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Refactor thread").assertIsDisplayed()
        rule.onNodeWithTag("model-bulk-reset-confirm-button").assertIsDisplayed().performClick()
        rule.waitForIdle()
        assertTrue(appliedReset?.clearConversationPicks == true)
    }
}
