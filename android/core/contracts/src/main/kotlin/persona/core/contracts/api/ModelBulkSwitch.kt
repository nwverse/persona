@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts.api

import kotlinx.serialization.KeepGeneratedSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.WireSerializer

@KeepGeneratedSerializer
@Serializable(with = ModelBindingSummarySerializer::class)
data class ModelBindingSummary(
    @SerialName("provider") val provider: String? = null,
    @SerialName("provider_name") val providerName: String? = null,
    @SerialName("model") val model: String? = null,
    @SerialName("effort") val effort: String? = null,
)

data class ModelSwitchAllRequest(
    val provider: String,
    val model: String? = null,
    val effort: String? = null,
    val includeSubPurposes: Boolean = true,
    val includeTiers: Boolean = true,
    val clearConversationPicks: Boolean = false,
    val clearRoutineOverrides: Boolean = false,
    val dryRun: Boolean = true,
) {
    fun toJson(): JsonObject = buildJsonObject {
        put("provider", provider)
        model?.trim()?.takeIf(String::isNotEmpty)?.let { put("model", it) }
        effort?.trim()?.takeIf(String::isNotEmpty)?.let { put("effort", it) }
        put("include_sub_purposes", includeSubPurposes)
        put("include_tiers", includeTiers)
        put("clear_conversation_picks", clearConversationPicks)
        put("clear_routine_overrides", clearRoutineOverrides)
        put("dry_run", dryRun)
    }
}

@KeepGeneratedSerializer
@Serializable(with = ModelBulkPurposeChangeSerializer::class)
data class ModelBulkPurposeChange(
    @SerialName("purpose_id") val purposeId: String = "",
    @SerialName("name") val name: String = "",
    @SerialName("sub_purpose") val subPurpose: Boolean = false,
    @SerialName("before") val before: ModelBindingSummary = ModelBindingSummary(),
    @SerialName("after") val after: ModelBindingSummary = ModelBindingSummary(),
)

@KeepGeneratedSerializer
@Serializable(with = ModelBulkTierChangeSerializer::class)
data class ModelBulkTierChange(
    @SerialName("tier") val tier: String = "",
    @SerialName("before") val before: ModelBindingSummary = ModelBindingSummary(),
    @SerialName("after") val after: ModelBindingSummary = ModelBindingSummary(),
)

@KeepGeneratedSerializer
@Serializable(with = ModelBulkSkippedItemSerializer::class)
data class ModelBulkSkippedItem(
    @SerialName("purpose_id") val purposeId: String? = null,
    @SerialName("tier") val tier: String? = null,
    @SerialName("name") val name: String = "",
    @SerialName("sub_purpose") val subPurpose: Boolean = false,
    @SerialName("code") val code: String = "",
    @SerialName("reason") val reason: String = "",
)

@KeepGeneratedSerializer
@Serializable(with = ModelConversationPickOverrideSerializer::class)
data class ModelConversationPickOverride(
    @SerialName("session_id") val sessionId: String = "",
    @SerialName("machine_id") val machineId: String? = null,
    @SerialName("title") val title: String = "",
    @SerialName("current") val current: ModelBindingSummary = ModelBindingSummary(),
    @SerialName("logical") val logical: Boolean = false,
)

@KeepGeneratedSerializer
@Serializable(with = ModelRoutineOverrideSerializer::class)
data class ModelRoutineOverride(
    @SerialName("task_id") val taskId: String = "",
    @SerialName("title") val title: String = "",
    @SerialName("current") val current: ModelBindingSummary = ModelBindingSummary(),
)

@KeepGeneratedSerializer
@Serializable(with = ModelOverridesSummarySerializer::class)
data class ModelOverridesSummary(
    @SerialName("conversation_picks") val conversationPicks: List<ModelConversationPickOverride> = emptyList(),
    @SerialName("routine_overrides") val routineOverrides: List<ModelRoutineOverride> = emptyList(),
) {
    val totalCount: Int get() = conversationPicks.size + routineOverrides.size
}

@KeepGeneratedSerializer
@Serializable(with = ModelSwitchAllResponseSerializer::class)
data class ModelSwitchAllResponse(
    @SerialName("dry_run") val dryRun: Boolean = true,
    @SerialName("applied") val applied: Boolean = false,
    @SerialName("target") val target: ModelBindingSummary = ModelBindingSummary(),
    @SerialName("active_profile_id") val activeProfileId: String? = null,
    @SerialName("active_profile_name") val activeProfileName: String? = null,
    @SerialName("purposes") val purposes: List<ModelBulkPurposeChange> = emptyList(),
    @SerialName("tiers") val tiers: List<ModelBulkTierChange> = emptyList(),
    @SerialName("skipped") val skipped: List<ModelBulkSkippedItem> = emptyList(),
    @SerialName("conversation_picks") val conversationPicks: List<ModelConversationPickOverride> = emptyList(),
    @SerialName("routine_overrides") val routineOverrides: List<ModelRoutineOverride> = emptyList(),
    @SerialName("rollback_available") val rollbackAvailable: Boolean = false,
    @SerialName("rollback_id") val rollbackId: String? = null,
) {
    val totalChangeCount: Int
        get() = purposes.size + tiers.size + conversationPicks.size + routineOverrides.size
}

data class ModelResetOverridesRequest(
    val clearConversationPicks: Boolean = true,
    val clearRoutineOverrides: Boolean = true,
    val dryRun: Boolean = true,
) {
    fun toJson(): JsonObject = buildJsonObject {
        put("clear_conversation_picks", clearConversationPicks)
        put("clear_routine_overrides", clearRoutineOverrides)
        put("dry_run", dryRun)
    }
}

@KeepGeneratedSerializer
@Serializable(with = ModelResetOverridesResponseSerializer::class)
data class ModelResetOverridesResponse(
    @SerialName("dry_run") val dryRun: Boolean = true,
    @SerialName("applied") val applied: Boolean = false,
    @SerialName("conversation_picks") val conversationPicks: List<ModelConversationPickOverride> = emptyList(),
    @SerialName("routine_overrides") val routineOverrides: List<ModelRoutineOverride> = emptyList(),
)

object ModelBindingSummarySerializer : WireSerializer<ModelBindingSummary>(ModelBindingSummary.generatedSerializer())
object ModelBulkPurposeChangeSerializer : WireSerializer<ModelBulkPurposeChange>(ModelBulkPurposeChange.generatedSerializer())
object ModelBulkTierChangeSerializer : WireSerializer<ModelBulkTierChange>(ModelBulkTierChange.generatedSerializer())
object ModelBulkSkippedItemSerializer : WireSerializer<ModelBulkSkippedItem>(ModelBulkSkippedItem.generatedSerializer())
object ModelConversationPickOverrideSerializer : WireSerializer<ModelConversationPickOverride>(ModelConversationPickOverride.generatedSerializer())
object ModelRoutineOverrideSerializer : WireSerializer<ModelRoutineOverride>(ModelRoutineOverride.generatedSerializer())
object ModelOverridesSummarySerializer : WireSerializer<ModelOverridesSummary>(ModelOverridesSummary.generatedSerializer())
object ModelSwitchAllResponseSerializer : WireSerializer<ModelSwitchAllResponse>(ModelSwitchAllResponse.generatedSerializer())
object ModelResetOverridesResponseSerializer : WireSerializer<ModelResetOverridesResponse>(ModelResetOverridesResponse.generatedSerializer())
