package persona.feature.settings

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ModelBindingSummary
import persona.core.contracts.api.ModelBulkPurposeChange
import persona.core.contracts.api.ModelBulkSkippedItem
import persona.core.contracts.api.ModelCatalog
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelConfigurationUnsupported
import persona.core.contracts.api.ModelConversationPickOverride
import persona.core.contracts.api.ModelOverridesSummary
import persona.core.contracts.api.ModelProvider
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeNotFound
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelResetOverridesRequest
import persona.core.contracts.api.ModelResetOverridesResponse
import persona.core.contracts.api.ModelRoutineOverride
import persona.core.contracts.api.ModelSwitchAllRequest
import persona.core.contracts.api.ModelSwitchAllResponse
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.ProviderModels

class ModelSwitchAllStateTest {
    private val providers = listOf(
        ModelProvider(id = "launcher.claude", name = "Claude Code", kind = "launcher", hidden = false),
        ModelProvider(id = "api.openai", name = "OpenAI", kind = "api", hidden = false, model = "gpt-5.4"),
        ModelProvider(id = "launcher.hidden", name = "Hidden", kind = "launcher", hidden = true),
    )

    private val sampleOverrides = ModelOverridesSummary(
        conversationPicks = listOf(
            ModelConversationPickOverride(
                sessionId = "sess-1",
                title = "Backend work",
                current = ModelBindingSummary(provider = "launcher.codex", providerName = "Codex", model = "gpt-5.4"),
            ),
        ),
        routineOverrides = listOf(
            ModelRoutineOverride(
                taskId = "task-1",
                title = "Daily digest",
                current = ModelBindingSummary(provider = "launcher.claude", providerName = "Claude Code", model = "haiku"),
            ),
        ),
    )

    private fun fakeApi(
        onOverrides: suspend () -> ModelOverridesSummary? = { sampleOverrides },
        onSwitchAll: suspend (ModelSwitchAllRequest) -> ModelSwitchAllResponse = { req ->
            ModelSwitchAllResponse(
                dryRun = req.dryRun,
                applied = !req.dryRun,
                target = ModelBindingSummary(provider = req.provider, providerName = "Claude Code", model = req.model, effort = req.effort),
                purposes = listOf(
                    ModelBulkPurposeChange(
                        purposeId = "assistant",
                        name = "Main chat",
                        before = ModelBindingSummary(providerName = "Codex", model = "gpt-5.4"),
                        after = ModelBindingSummary(providerName = "Claude Code", model = req.model),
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
                conversationPicks = if (req.clearConversationPicks) sampleOverrides.conversationPicks else emptyList(),
                routineOverrides = if (req.clearRoutineOverrides) sampleOverrides.routineOverrides else emptyList(),
                rollbackId = if (!req.dryRun) "rb-1" else null,
            )
        },
        onReset: suspend (ModelResetOverridesRequest) -> ModelResetOverridesResponse = { req ->
            ModelResetOverridesResponse(
                dryRun = req.dryRun,
                applied = !req.dryRun,
                conversationPicks = if (req.clearConversationPicks) sampleOverrides.conversationPicks else emptyList(),
                routineOverrides = if (req.clearRoutineOverrides) sampleOverrides.routineOverrides else emptyList(),
            )
        },
        onProviderModels: suspend (String) -> ProviderModels? = {
            ProviderModels(
                models = listOf(
                    AgentModel(id = "sonnet", name = "Claude Sonnet"),
                ),
            )
        },
    ) = object : ModelConfiguration {
        override suspend fun catalog() = ModelCatalog(providers = providers)
        override suspend fun purpose(id: String): ModelPurposeDetail = throw ModelPurposeNotFound(id)
        override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = ModelPurposeSave.Conflict
        override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?) = onProviderModels(provider)
        override suspend fun modelOverrides() = onOverrides()
        override suspend fun switchAllModels(request: ModelSwitchAllRequest) = onSwitchAll(request)
        override suspend fun resetModelOverrides(request: ModelResetOverridesRequest) = onReset(request)
    }

    @Test fun hidesGracefullyWhenHubReturns404() = runBlocking {
        val model = ModelSwitchAllModel(fakeApi(onOverrides = { null }))
        model.loadOverrides()
        assertEquals(false, model.state.value.supported)
    }

    @Test fun previewAndApplyFlowTracksOptionsAndClearsPreviewOnEdit() = runBlocking {
        val requests = mutableListOf<ModelSwitchAllRequest>()
        var currentOverrides = sampleOverrides
        val model = ModelSwitchAllModel(
            fakeApi(
                onOverrides = { currentOverrides },
                onSwitchAll = { req ->
                    requests += req
                    if (!req.dryRun && req.clearConversationPicks) {
                        currentOverrides = currentOverrides.copy(conversationPicks = emptyList())
                    }
                    ModelSwitchAllResponse(
                        dryRun = req.dryRun,
                        applied = !req.dryRun,
                        target = ModelBindingSummary(provider = req.provider, model = req.model, effort = req.effort),
                        purposes = listOf(ModelBulkPurposeChange(purposeId = "assistant", name = "Main chat")),
                        skipped = listOf(ModelBulkSkippedItem(purposeId = "inbox.triage", name = "Screening", code = "incompatible", reason = "API only")),
                        conversationPicks = if (req.clearConversationPicks) sampleOverrides.conversationPicks else emptyList(),
                        rollbackId = if (!req.dryRun) "rb-9" else null,
                    )
                },
            ),
        )
        model.loadOverrides()
        assertEquals(true, model.state.value.supported)
        assertEquals(2, model.state.value.overrides.totalCount)

        model.syncDefaults(providers, hasActiveProfile = true)
        assertEquals("launcher.claude", model.state.value.providerId)
        model.loadModelsForProvider(providers.first())
        assertEquals(1, model.state.value.listedModels.size)

        model.selectModel("sonnet")
        model.selectEffort("high")
        model.setClearConversationPicks(true)

        val preview = model.previewSwitch()
        assertNotNull(preview)
        assertTrue(preview!!.dryRun)
        assertEquals(1, preview.skipped.size)
        assertNotNull(model.state.value.preview)

        // Changing any option invalidates stale preview.
        model.setIncludeTiers(false)
        assertNull(model.state.value.preview)

        val applied = model.applySwitch()
        assertNotNull(applied)
        assertTrue(applied!!.applied)
        assertEquals("rb-9", applied.rollbackId)
        assertEquals(2, requests.size)
        assertTrue(requests[0].dryRun)
        assertFalse(requests[1].dryRun)
        assertFalse(requests[1].includeTiers)
        assertTrue(requests[1].clearConversationPicks)
        assertEquals(0, model.state.value.overrides.conversationPicks.size)
    }

    @Test fun resetOverridesPreviewAndApplyFlowAnd404Handling() = runBlocking {
        val resetReqs = mutableListOf<ModelResetOverridesRequest>()
        val model = ModelSwitchAllModel(
            fakeApi(
                onReset = { req ->
                    resetReqs += req
                    ModelResetOverridesResponse(
                        dryRun = req.dryRun,
                        applied = !req.dryRun,
                        conversationPicks = if (req.clearConversationPicks) sampleOverrides.conversationPicks else emptyList(),
                        routineOverrides = if (req.clearRoutineOverrides) sampleOverrides.routineOverrides else emptyList(),
                    )
                },
            ),
        )
        model.loadResetPreview()
        assertNotNull(model.state.value.resetPreview)
        assertTrue(model.state.value.resetPicks)
        assertTrue(model.state.value.resetRoutines)

        model.setResetRoutines(false)
        val applied = model.applyResetOverrides()
        assertNotNull(applied)
        assertTrue(applied!!.applied)
        assertEquals(1, applied.conversationPicks.size)
        assertEquals(0, applied.routineOverrides.size)
        assertEquals(2, resetReqs.size)
        assertTrue(resetReqs[0].dryRun)
        assertFalse(resetReqs[1].dryRun)
        assertFalse(resetReqs[1].clearRoutineOverrides)

        // 404 from switch-all marks unsupported gracefully.
        val legacyModel = ModelSwitchAllModel(
            fakeApi(onSwitchAll = { throw ModelConfigurationUnsupported() }),
        )
        legacyModel.syncDefaults(providers, hasActiveProfile = false)
        assertNull(legacyModel.previewSwitch())
        assertEquals(false, legacyModel.state.value.supported)
    }
}
