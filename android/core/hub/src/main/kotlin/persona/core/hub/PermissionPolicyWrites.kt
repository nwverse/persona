package persona.core.hub

import kotlinx.coroutines.CancellationException
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.PermissionPolicy
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.api.permissionPresetPolicy

/** Outcome of one canonical 3+1 permission policy write through [PermissionPolicyWrites]. */
sealed interface PermissionPolicyWriteResult {
    /**
     * The server echoed the expected policy. [config] is the complete assistant view the hub returned, so
     * the caller replaces its whole cached settings state with it instead of patching fields locally.
     */
    data class Saved(val config: AssistantConfig) : PermissionPolicyWriteResult

    /** The write widens authority and needs the owner's explicit confirmation before it can be saved. */
    data class ConfirmationRequired(val write: PermissionPolicyWrite) : PermissionPolicyWriteResult

    /** The server refused the write or answered with a different policy; nothing is applied locally. */
    data class Failed(val code: String?) : PermissionPolicyWriteResult
}

/**
 * Single write entry for the canonical 3+1 permission policy (RFC #51621): save a preset, save a complete
 * policy document, reconcile a legacy projection, or downgrade to Strict control. Every call issues one
 * `PUT /api/v1/assistant` carrying only `permission_policy` (plus `confirm_autonomous` when the owner
 * confirmed an escalation) and returns the hub's complete assistant view so derived state stays in sync.
 *
 * [expectedManager] is the assistant whose settings were read. The write names it, the default one included: the server
 * refuses a permission write without an owner, so that a late save cannot follow a changed default or selection. When the
 * owner is unknown the request stays as [assistant] sends it; none is guessed.
 *
 * An older hub without the 3+1 projection answers without `permission_policy`; the echo check then fails
 * cleanly instead of pretending the policy was saved.
 */
class PermissionPolicyWrites(
    private val assistant: AssistantManagement,
    private val expectedManager: String? = null,
) {
    private val target: AssistantManagement =
        expectedManager?.takeIf(String::isNotBlank)?.let(assistant::forManager) ?: assistant

    /** Saves one of the three selectable presets as `{"preset": ...}`. */
    suspend fun savePreset(preset: PermissionPreset, confirmed: Boolean = false): PermissionPolicyWriteResult {
        if (!preset.selectable) return PermissionPolicyWriteResult.Failed(null)
        val preview = permissionPresetPolicy(preset) ?: return PermissionPolicyWriteResult.Failed(null)
        return write(PermissionPolicyWrite.Preset(preset), preview, preset, confirmed)
    }

    /** Saves a complete policy document; unknown members from a newer server travel back unchanged. */
    suspend fun savePolicy(policy: PermissionPolicy, confirmed: Boolean = false): PermissionPolicyWriteResult =
        write(PermissionPolicyWrite.Document(policy), policy, null, confirmed)

    /** Saves a prepared write, optionally with the owner's escalation confirmation. */
    suspend fun save(write: PermissionPolicyWrite, confirmed: Boolean = false): PermissionPolicyWriteResult = when (write) {
        is PermissionPolicyWrite.Preset -> savePreset(write.preset, confirmed)
        is PermissionPolicyWrite.Document -> savePolicy(write.policy, confirmed)
    }

    /**
     * Reconciles a legacy projection: writes the unchanged complete projected policy so the server persists
     * an explicit policy instead of leaving the legacy projection in place. Never escalates.
     */
    suspend fun reconfirm(projected: PermissionPolicy): PermissionPolicyWriteResult = savePolicy(projected, confirmed = false)

    /** Downgrades to the safest preset (Strict control). Never escalates. */
    suspend fun downgradeToStrictControl(): PermissionPolicyWriteResult =
        savePreset(PermissionPreset.StrictControl, confirmed = false)

    private suspend fun write(
        write: PermissionPolicyWrite,
        expected: PermissionPolicy,
        expectedPreset: PermissionPreset?,
        confirmed: Boolean,
    ): PermissionPolicyWriteResult {
        val update = AssistantConfigUpdate(
            permissionPolicy = write,
            confirmAutonomous = if (confirmed) true else null,
        )
        val answer = try {
            target.updateConfig(update)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Throwable) {
            val coded = hubCodedFailure(error)
            if (!confirmed && coded?.code == PERMISSION_POLICY_CONFIRMATION_REQUIRED) {
                return PermissionPolicyWriteResult.ConfirmationRequired(write)
            }
            return PermissionPolicyWriteResult.Failed(coded?.code)
        }
        val managerMatches = expectedManager.isNullOrBlank() || answer.manager == expectedManager
        val echoed = answer.permissionPolicy
        if (!managerMatches || echoed == null || echoed.policy != expected) {
            return PermissionPolicyWriteResult.Failed(PERMISSION_POLICY_UNCONFIRMED)
        }
        if (expectedPreset != null && echoed.preset != expectedPreset) {
            return PermissionPolicyWriteResult.Failed(PERMISSION_POLICY_UNCONFIRMED)
        }
        return PermissionPolicyWriteResult.Saved(answer)
    }

    companion object {
        /** Stable HTTP 400 code the hub returns when a 3+1 policy write widens authority without confirmation. */
        const val PERMISSION_POLICY_CONFIRMATION_REQUIRED = "permission_policy_confirmation_required"

        /** Client-side code when the assistant's answer did not echo the policy that was written. */
        const val PERMISSION_POLICY_UNCONFIRMED = "permission_policy_unconfirmed"
    }
}
