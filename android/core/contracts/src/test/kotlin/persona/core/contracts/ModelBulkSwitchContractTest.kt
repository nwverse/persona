package persona.core.contracts

import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ModelBindingSummary
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelOverridesSummary
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelResetOverridesRequest
import persona.core.contracts.api.ModelResetOverridesResponse
import persona.core.contracts.api.ModelSwitchAllRequest
import persona.core.contracts.api.ModelSwitchAllResponse
import persona.core.contracts.api.ProviderModels
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.forManager

class ModelBulkSwitchContractTest {
    @Test fun decodesSwitchAllAndResetResponsesAndIgnoresUnknownFields() {
        val raw = """
            {
              "dry_run": true,
              "applied": false,
              "target": { "provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-sonnet-4-6", "effort": "high" },
              "active_profile_id": "perf",
              "active_profile_name": "Performance",
              "purposes": [
                {
                  "purpose_id": "assistant",
                  "name": "Main chat",
                  "sub_purpose": false,
                  "before": { "provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.4" },
                  "after": { "provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-sonnet-4-6", "effort": "high" }
                }
              ],
              "tiers": [
                {
                  "tier": "strong",
                  "before": { "provider": "launcher.codex", "model": "gpt-5.4" },
                  "after": { "provider": "launcher.claude", "model": "claude-sonnet-4-6", "effort": "high" }
                }
              ],
              "skipped": [
                {
                  "purpose_id": "inbox.triage",
                  "name": "Information screening",
                  "sub_purpose": false,
                  "code": "incompatible",
                  "reason": "Requires an API provider."
                }
              ],
              "conversation_picks": [
                {
                  "session_id": "sess-1",
                  "machine_id": "mac-1",
                  "title": "Design review",
                  "current": { "provider": "launcher.codex", "model": "gpt-5.4" },
                  "logical": false
                }
              ],
              "routine_overrides": [
                {
                  "task_id": "task-1",
                  "title": "Morning brief",
                  "current": { "provider": "launcher.claude", "model": "haiku" }
                }
              ],
              "rollback_id": "rb-42",
              "future_field": true
            }
        """.trimIndent()

        val resp = JsonCodec.decodeFromString<ModelSwitchAllResponse>(raw)
        assertTrue(resp.dryRun)
        assertFalse(resp.applied)
        assertEquals("Claude Code", resp.target.providerName)
        assertEquals("perf", resp.activeProfileId)
        assertEquals(1, resp.purposes.size)
        assertEquals("assistant", resp.purposes.first().purposeId)
        assertEquals(1, resp.tiers.size)
        assertEquals("strong", resp.tiers.first().tier)
        assertEquals(1, resp.skipped.size)
        assertEquals("incompatible", resp.skipped.first().code)
        assertEquals(1, resp.conversationPicks.size)
        assertEquals("sess-1", resp.conversationPicks.first().sessionId)
        assertEquals(1, resp.routineOverrides.size)
        assertEquals("task-1", resp.routineOverrides.first().taskId)
        assertEquals("rb-42", resp.rollbackId)

        val reqJson = ModelSwitchAllRequest(
            provider = "launcher.claude",
            model = "  claude-sonnet-4-6  ",
            effort = "",
            includeSubPurposes = true,
            includeTiers = false,
            clearConversationPicks = true,
            clearRoutineOverrides = false,
            dryRun = true,
        ).toJson().toString()
        assertTrue(reqJson.contains("\"provider\":\"launcher.claude\""))
        assertTrue(reqJson.contains("\"model\":\"claude-sonnet-4-6\""))
        assertFalse(reqJson.contains("\"effort\""))
        assertTrue(reqJson.contains("\"include_tiers\":false"))
        assertTrue(reqJson.contains("\"clear_conversation_picks\":true"))
        assertTrue(reqJson.contains("\"dry_run\":true"))

        val resetJson = ModelResetOverridesRequest(
            clearConversationPicks = true,
            clearRoutineOverrides = false,
            dryRun = false,
        ).toJson().toString()
        assertTrue(resetJson.contains("\"clear_conversation_picks\":true"))
        assertTrue(resetJson.contains("\"clear_routine_overrides\":false"))
        assertTrue(resetJson.contains("\"dry_run\":false"))
    }

    @Test fun forManagerForwardsBulkEndpointsWithRequestManagerContext() = runBlocking {
        val seenManagers = mutableListOf<String?>()
        val base = object : ModelConfiguration {
            override suspend fun catalog() = error("unused")
            override suspend fun purpose(id: String): ModelPurposeDetail = error("unused")
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft): ModelPurposeSave = error("unused")
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
            override suspend fun modelOverrides(): ModelOverridesSummary? {
                seenManagers += currentCoroutineContext()[RequestManager]?.id
                return ModelOverridesSummary()
            }
            override suspend fun switchAllModels(request: ModelSwitchAllRequest): ModelSwitchAllResponse {
                seenManagers += currentCoroutineContext()[RequestManager]?.id
                return ModelSwitchAllResponse(target = ModelBindingSummary(provider = request.provider))
            }
            override suspend fun resetModelOverrides(request: ModelResetOverridesRequest): ModelResetOverridesResponse {
                seenManagers += currentCoroutineContext()[RequestManager]?.id
                return ModelResetOverridesResponse(dryRun = request.dryRun, applied = !request.dryRun)
            }
        }
        val scoped = base.forManager("work")
        assertEquals(0, scoped.modelOverrides()?.totalCount)
        assertEquals("launcher.claude", scoped.switchAllModels(ModelSwitchAllRequest(provider = "launcher.claude")).target.provider)
        assertTrue(scoped.resetModelOverrides(ModelResetOverridesRequest(dryRun = false)).applied)
        assertEquals(listOf("work", "work", "work"), seenManagers)

    }
}
