package persona.feature.settings

import android.content.res.Resources
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.PermissionAutomationTier
import persona.core.contracts.api.PermissionCredentialDomain
import persona.core.contracts.api.PermissionCredentialTier
import persona.core.contracts.api.PermissionExternalTier
import persona.core.contracts.api.PermissionMigrationNotice
import persona.core.contracts.api.PermissionMigrationView
import persona.core.contracts.api.PermissionPersonalDomain
import persona.core.contracts.api.PermissionPersonalTier
import persona.core.contracts.api.PermissionPolicy
import persona.core.contracts.api.PermissionPolicyProjection
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionTier
import persona.core.contracts.api.PermissionWorkspaceTier
import persona.core.contracts.api.permissionMatchingPreset
import persona.core.contracts.api.permissionMigrationNotice
import persona.core.contracts.api.permissionPolicyEscalates
import persona.core.contracts.api.permissionPresetPolicy
import persona.core.designsystem.AgentPermissionCopy
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRadio
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSwitchRow
import persona.core.designsystem.JTag
import persona.core.designsystem.PermissionPolicyCopy
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.R as DsR
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.pagePadding
import persona.core.designsystem.text
import persona.core.hub.PermissionPolicyWriteResult
import persona.core.hub.PermissionPolicyWrites

internal val SUPERVISION_SCOPES = listOf("main_only", "supervised", "all", "off")

internal data class AgentPermissionsUiState(
    val loading: Boolean = false,
    val saving: Boolean = false,
    val agentDefaultPurpose: ModelPurpose? = null,
    val catalogPermissionTier: PermissionTier? = null,
    val config: AssistantConfig? = null,
    val rolesView: ModelRolesView? = null,
    val notice: ResText? = null,
    val noticeError: Boolean = false,
    /** Set when the last refresh failed; cached values stay visible and the Reload action retries. */
    val loadError: ResText? = null,
) {
    private val modelConfigHasTier: Boolean
        get() = catalogPermissionTier?.wire?.isNotBlank() == true

    /**
     * Authoritative unified permission tier reported by this manager, preserving [PermissionTier.Unknown]
     * from newer managers without silently coercing it to [PermissionTier.Default]. Null on legacy managers.
     * [config] comes first: a save goes to the assistant it names. The catalog names none, so its tier only fills in.
     */
    val unifiedTier: PermissionTier?
        get() = config?.effectivePermissionTier
            ?: catalogPermissionTier?.takeUnless { it.wire.isBlank() }

    /** True when the answering manager supports Persona's unified global permission tier (`permission_tier`). */
    val unifiedTierSupported: Boolean
        get() = unifiedTier != null

    /** True once the global permission tier has been explicitly saved on the server. */
    val unifiedTierExplicit: Boolean
        get() = config?.permissionTierExplicit ?: modelConfigHasTier

    /** Canonical selectable tiers supported by this manager (4 tiers on current/intermediate managers; 3 on older 3-tier managers). */
    val unifiedTiers: List<PermissionTier>
        get() = PermissionTier.selectable(
            advertised = config?.permissionTiers,
            currentTier = unifiedTier,
            hasExplicitField = config?.permissionTierExplicit != null,
        )

    val agentDefaultMode: String
        get() = agentDefaultPurpose?.effectivePermission?.mode?.takeIf(String::isNotBlank)
            ?: agentDefaultPurpose?.override?.permissionMode?.takeIf(String::isNotBlank)
            ?: agentDefaultPurpose?.effective?.permissionMode?.takeIf(String::isNotBlank)
            ?: "default"

    val supportsAgentDefault: Boolean
        get() = agentDefaultPurpose?.supports("permission_mode") == true

    val supervisionScope: String?
        get() = config?.let { cfg ->
            cfg.agentCardSupervision?.takeIf(String::isNotBlank)
                ?: cfg.agentCardsToOwner?.let { if (it) "off" else "main_only" }
        }

    val workerRoles: List<Pair<String, ModelRole>>
        get() = rolesView?.roles.orEmpty()
            .filter { (id, role) -> !role.isSystem(id) }
            .entries
            .sortedBy { it.key }
            .map { it.key to it.value }

    val personaPermissionMode: String?
        get() = config?.defaultPermissionMode?.takeIf(String::isNotBlank)

    val personaPermissionUnset: Boolean
        get() = config != null && config.permissionDefaults != null && personaPermissionMode == null

    val hasAnySection: Boolean
        get() = unifiedTierSupported || supportsAgentDefault || supervisionScope != null || workerRoles.isNotEmpty() || config?.permissionDefaults != null
}

/**
 * Loads and updates Agent permission settings:
 * - On unified managers (`permission_tier` present): one authoritative global permission tier selector
 *   plus orthogonal confirmation-request routing (`agent_card_supervision` / legacy `agent_cards_to_owner`).
 * - On legacy managers (`permission_tier` absent): falls back to Agent default permission (`agent.new`),
 *   confirmation request routing, dispatch role exceptions, and Persona's own default permission.
 */
internal class AgentPermissionsModel(
    private val models: ModelConfiguration?,
    private val assistant: AssistantManagement?,
) {
    private val mutable = MutableStateFlow(AgentPermissionsUiState())
    val state: StateFlow<AgentPermissionsUiState> = mutable.asStateFlow()
    private var loadCounter = 0L

    val available: Boolean get() = models != null || assistant != null

    suspend fun load() {
        if (!available) return
        val request = ++loadCounter
        mutable.update { it.copy(loading = true, loadError = null) }
        val cached = mutable.value
        var purpose: ModelPurpose? = cached.agentDefaultPurpose
        var catalogTier: PermissionTier? = cached.catalogPermissionTier
        var config: AssistantConfig? = cached.config
        var roles: ModelRolesView? = cached.rolesView
        var failed = false
        try {
            if (models != null) {
                try {
                    val catalog = models.catalog()
                    purpose = catalog.purposes.firstOrNull { it.id == "agent.new" }
                    catalogTier = catalog.permissionTier?.takeUnless { it.wire.isBlank() }
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Throwable) {
                    failed = true
                }
            }
            if (assistant != null) {
                try {
                    config = assistant.config()
                    // The catalog could not be read again, and the last one was the previous assistant's.
                    if (failed && config.manager != cached.config?.manager) {
                        purpose = null
                        catalogTier = null
                    }
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Throwable) {
                    failed = true
                    // The catalog may already be the next assistant's. The settings still shown keep theirs.
                    if (config != null) {
                        purpose = cached.agentDefaultPurpose
                        catalogTier = cached.catalogPermissionTier
                    }
                }
                if (config?.supportsPermissionTier != true && config?.supportsPermissionPolicy != true && catalogTier == null) {
                    try {
                        roles = assistant.modelRoles()
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (_: Throwable) {
                        failed = true
                    }
                } else {
                    roles = null
                }
            }
            // Only the newest refresh counts: an older one may hold the previous assistant, or a tier from before a save.
            if (request != loadCounter) return
            mutable.update {
                // What the last save said was about the assistant shown then.
                val sameOwner = it.config?.manager == config?.manager
                it.copy(
                    agentDefaultPurpose = purpose,
                    catalogPermissionTier = catalogTier,
                    config = config,
                    rolesView = roles,
                    notice = it.notice.takeIf { sameOwner },
                    noticeError = it.noticeError && sameOwner,
                    loadError = if (failed) ResText.of(persona.core.designsystem.R.string.designsystem_perm_refresh_failed) else null,
                )
            }
        } finally {
            if (request == loadCounter) mutable.update { it.copy(loading = false) }
        }
    }

    /** Saves [tier], chosen on a page that showed [shown], for the assistant those settings belong to. */
    suspend fun saveUnifiedTier(
        tier: PermissionTier,
        confirmFullAccess: Boolean,
        shown: AgentPermissionsUiState = mutable.value,
    ) {
        val api = assistant ?: return
        val currentState = mutable.value
        // A switch or a refresh can replace the settings before the page is redrawn. A choice made for another
        // assistant is not saved here.
        if (shown.config?.manager != currentState.config?.manager) return
        if (currentState.saving || tier !in currentState.unifiedTiers) return
        if (currentState.config == null) {
            // Only the catalog has loaded, and it does not say whose it is.
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
            return
        }
        // A manager that projects the canonical 3+1 policy only accepts writes through the policy flow.
        if (currentState.config.supportsPermissionPolicy) return
        if (currentState.unifiedTierExplicit && tier == currentState.unifiedTier) return
        if (tier == PermissionTier.FullAccess && !confirmFullAccess) return
        val expectedManager = currentState.config.manager?.takeIf(String::isNotBlank)
        // The server refuses a tier write that names no assistant, and the default one's client names none.
        val target = expectedManager?.let(api::forManager) ?: api
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val updated = try {
                target.updateConfig(PermissionTier.updateFor(tier, confirmFullAccess))
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Throwable) {
                null
            }
            // A refresh may have brought in another assistant meanwhile. This answer belongs to the previous one.
            if (mutable.value.config?.manager != currentState.config.manager) return
            if (updated == null) {
                mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
                return
            }
            val ownerMatches = expectedManager == null || updated.manager == expectedManager
            if (!ownerMatches || updated.permissionTier != tier) {
                mutable.update {
                    it.copy(
                        notice = ResText.of(R.string.settings_agent_perm_unified_unconfirmed),
                        noticeError = true,
                    )
                }
                return
            }
            mutable.update {
                it.copy(
                    config = updated.copy(permissionTierExplicit = updated.permissionTierExplicit ?: true),
                    catalogPermissionTier = updated.permissionTier,
                    notice = ResText.of(R.string.settings_agent_perm_unified_saved),
                    noticeError = false,
                )
            }
            load()
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun saveAgentDefaultMode(mode: String) {
        val api = models ?: return
        val purpose = mutable.value.agentDefaultPurpose ?: return
        if (mutable.value.saving) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val draft = ModelConfigurationDraft.from(purpose).copy(permissionMode = mode)
            when (val result = api.save(purpose, draft)) {
                is ModelPurposeSave.Saved -> {
                    mutable.update { it.copy(agentDefaultPurpose = result.detail.purpose) }
                }
                ModelPurposeSave.Conflict -> {
                    mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_conflict), noticeError = true) }
                    load()
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    /**
     * Saves [scope], chosen on a page that showed [shown], for the assistant those settings belong to. The answer holds all
     * of its settings, the permission included, so it is dropped once a refresh has brought in another assistant.
     */
    suspend fun saveSupervisionScope(scope: String, shown: AgentPermissionsUiState = mutable.value) {
        val api = assistant ?: return
        val config = mutable.value.config ?: return
        if (shown.config?.manager != config.manager) return
        if (mutable.value.saving || scope !in SUPERVISION_SCOPES) return
        val target = config.manager?.takeIf(String::isNotBlank)?.let(api::forManager) ?: api
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val update = if (config.agentCardSupervision != null) {
                AssistantConfigUpdate(agentCardSupervision = scope)
            } else {
                AssistantConfigUpdate(agentCardsToOwner = scope == "off")
            }
            val updated = target.updateConfig(update)
            if (mutable.value.config?.manager != config.manager) return
            mutable.update { it.copy(config = updated) }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            if (mutable.value.config?.manager != config.manager) return
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun savePersonaDefaultMode(mode: String) {
        val api = assistant ?: return
        if (mutable.value.saving) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val updated = api.updateConfig(AssistantConfigUpdate(defaultPermissionMode = mode))
            mutable.update { it.copy(config = updated) }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun saveRolePermission(roleId: String, mode: String?) {
        val api = assistant ?: return
        val view = mutable.value.rolesView ?: return
        val role = view.roles[roleId] ?: return
        if (mutable.value.saving || role.tier.readonly == true) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val updatedTier = role.tier.copy(permissionMode = mode?.takeIf(String::isNotBlank))
            when (val result = api.saveModelRole(roleId, ModelRoleSaveInput(revision = view.revision, tier = updatedTier))) {
                is ModelRoleSave.Saved -> mutable.update { it.copy(rolesView = result.view) }
                ModelRoleSave.Conflict -> {
                    mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_conflict), noticeError = true) }
                    load()
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }
}

internal fun unifiedPermissionTierLabel(tier: PermissionTier, res: Resources): String = when (tier) {
    PermissionTier.Default -> res.getString(R.string.settings_agent_perm_unified_tier_default)
    PermissionTier.AcceptEdits -> res.getString(R.string.settings_agent_perm_unified_tier_accept_edits)
    PermissionTier.Auto -> res.getString(R.string.settings_agent_perm_unified_tier_auto)
    PermissionTier.FullAccess -> res.getString(R.string.settings_agent_perm_unified_tier_full)
    is PermissionTier.Unknown -> tier.wire
}

@Composable
internal fun unifiedPermissionTierLabel(tier: PermissionTier): String = when (tier) {
    PermissionTier.Default -> stringResource(R.string.settings_agent_perm_unified_tier_default)
    PermissionTier.AcceptEdits -> stringResource(R.string.settings_agent_perm_unified_tier_accept_edits)
    PermissionTier.Auto -> stringResource(R.string.settings_agent_perm_unified_tier_auto)
    PermissionTier.FullAccess -> stringResource(R.string.settings_agent_perm_unified_tier_full)
    is PermissionTier.Unknown -> tier.wire
}

@Composable
internal fun unifiedPermissionTierDetail(tier: PermissionTier): String = when (tier) {
    PermissionTier.Default -> stringResource(R.string.settings_agent_perm_unified_ask_detail)
    PermissionTier.AcceptEdits -> stringResource(R.string.settings_agent_perm_unified_accept_edits_detail)
    PermissionTier.Auto -> stringResource(R.string.settings_agent_perm_unified_auto_detail)
    PermissionTier.FullAccess -> stringResource(R.string.settings_agent_perm_unified_full_detail)
    is PermissionTier.Unknown -> stringResource(R.string.settings_agent_perm_unified_unknown_notice, tier.wire)
}

internal fun supervisionScopeLabel(scope: String, res: Resources): String = when (scope) {
    "supervised" -> res.getString(R.string.settings_agent_perm_supervision_supervised)
    "all" -> res.getString(R.string.settings_agent_perm_supervision_all)
    "off" -> res.getString(R.string.settings_agent_perm_supervision_off)
    else -> res.getString(R.string.settings_agent_perm_supervision_main_only)
}

internal fun roleDisplayName(roleId: String, role: ModelRole): String =
    role.tier.displayName?.takeIf(String::isNotBlank) ?: roleId

internal fun LazyListScope.agentPermissionsSections(
    state: AgentPermissionsUiState,
    personaExpanded: Boolean,
    onTogglePersonaExpanded: () -> Unit,
    onPickAgentDefault: () -> Unit,
    onPickSupervision: () -> Unit,
    onPickRole: (String) -> Unit,
    onResetRole: (String) -> Unit,
    onPickPersonaDefault: () -> Unit,
    onSelectUnifiedTier: (PermissionTier) -> Unit = {},
    policyState: PermissionPolicyUiState? = null,
    policyActions: PermissionPolicyActions = PermissionPolicyActions(),
    onReloadAgentPermissions: () -> Unit = {},
) {
    val policySupported = policyState?.supported == true
    // The manager's own config can already carry the canonical 3+1 policy even when the policy
    // model's separate config read failed; never fall back to legacy tier writes in that case.
    val canonicalPolicyPresent = policySupported || (policyState != null && state.config?.supportsPermissionPolicy == true)
    if (!state.hasAnySection && !canonicalPolicyPresent && state.loadError == null) return
    val enabled = !state.saving

    state.loadError?.let { error ->
        item("agent-perm-load-error") {
            JNotice(
                text = error.text(),
                status = Status.NeedsYou,
                actionLabel = stringResource(persona.core.designsystem.R.string.designsystem_perm_reload),
                onAction = onReloadAgentPermissions,
                modifier = Modifier.testTag("agent-perm-load-error"),
            )
        }
    }

    state.notice?.let { notice ->
        item("agent-perm-notice") {
            JNotice(
                notice.text(),
                status = if (state.noticeError) Status.NeedsYou else Status.Unknown,
                modifier = Modifier.testTag("agent-perm-notice"),
            )
        }
    }

    if (policyState != null && canonicalPolicyPresent) {
        // Unsupported policy state renders its own load error and Reload action; legacy tier
        // controls stay hidden so the owner cannot write a legacy tier over a canonical policy.
        permissionPolicySections(policyState, policyActions)
        state.supervisionScope?.let { scope ->
            supervisionScopeSection(scope, enabled, onPickSupervision)
        }
        return
    }

    val currentTier = state.unifiedTier
    if (currentTier != null) {
        val tiers = state.unifiedTiers
        val explicit = state.unifiedTierExplicit
        item("unified-perm-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_unified_title))
        }
        item("unified-perm-scope") {
            SettingsCaption(
                stringResource(R.string.settings_agent_perm_unified_scope),
                modifier = Modifier.testTag("unified-permission-tier"),
            )
        }
        if (currentTier is PermissionTier.Unknown) {
            item("unified-perm-unknown") {
                Spacer(Modifier.height(Tokens.Space.s))
                JNotice(
                    text = stringResource(R.string.settings_agent_perm_unified_unknown_notice, currentTier.wire),
                    status = Status.NeedsYou,
                    modifier = Modifier.testTag("unified-permission-tier-unknown"),
                )
            }
        } else if (!explicit) {
            item("unified-perm-unpersisted") {
                Spacer(Modifier.height(Tokens.Space.s))
                val label = unifiedPermissionTierLabel(currentTier)
                JNotice(
                    text = stringResource(R.string.settings_agent_perm_unified_unpersisted_hint),
                    status = Status.Unknown,
                    actionLabel = stringResource(R.string.settings_agent_perm_unified_unpersisted_action, label),
                    onAction = if (enabled) ({ onSelectUnifiedTier(currentTier) }) else null,
                    modifier = Modifier.testTag("unified-permission-tier-unpersisted"),
                )
            }
        }
        tiers.forEachIndexed { index, option ->
            val selected = option == currentTier
            val canTap = enabled && (!explicit || !selected)
            item("unified-perm-tier-${option.wire}") {
                JGroupItem(
                    GroupPosition.of(index, tiers.size),
                    modifier = Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush),
                ) {
                    JRow(
                        title = unifiedPermissionTierLabel(option),
                        subtitle = unifiedPermissionTierDetail(option),
                        subtitleLines = Int.MAX_VALUE,
                        titleLines = 2,
                        leading = { JRadio(selected = selected, onClick = null, enabled = enabled) },
                        chevron = false,
                        selected = selected,
                        enabled = enabled,
                        role = Role.RadioButton,
                        modifier = Modifier.testTag("unified-permission-tier-${option.wire}"),
                        onClick = if (canTap) ({ onSelectUnifiedTier(option) }) else null,
                    )
                }
            }
        }
        if (currentTier == PermissionTier.FullAccess) {
            item("unified-perm-full-warning") {
                Spacer(Modifier.height(Tokens.Space.s))
                JNotice(
                    text = stringResource(R.string.settings_agent_perm_unified_full_warning),
                    status = Status.NeedsYou,
                    modifier = Modifier.testTag("unified-permission-tier-full-warning"),
                )
            }
        }

        state.supervisionScope?.let { scope ->
            supervisionScopeSection(scope, enabled, onPickSupervision)
        }
        return
    }

    if (state.supportsAgentDefault) {
        item("agent-perm-default-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_default_header))
        }
        item("agent-perm-default-row") {
            JGroupItem(GroupPosition.Single) {
                JRow(
                    title = stringResource(R.string.settings_agent_perm_default_row),
                    value = AgentPermissionCopy.modeLabel(state.agentDefaultMode),
                    subtitle = AgentPermissionCopy.modeDescription(state.agentDefaultMode),
                    leadingIcon = PersonaIcons.privacy,
                    enabled = enabled,
                    modifier = Modifier.testTag("agent-perm-default"),
                    onClick = onPickAgentDefault,
                )
            }
        }
        item("agent-perm-default-caption") {
            SettingsCaption(stringResource(R.string.settings_agent_perm_default_caption))
        }
    }

    state.supervisionScope?.let { scope ->
        supervisionScopeSection(scope, enabled, onPickSupervision)
    }

    val roles = state.workerRoles
    if (roles.isNotEmpty()) {
        item("agent-perm-roles-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_roles_header))
        }
        roles.forEachIndexed { index, (roleId, role) ->
            item("agent-perm-role-$roleId") {
                val readonly = role.tier.readonly == true
                val overrideMode = role.tier.permissionMode?.takeIf(String::isNotBlank)
                val isException = !readonly && overrideMode != null && overrideMode != state.agentDefaultMode
                val isStricter = isException && AgentPermissionCopy.isStricterThanDefault(overrideMode, state.agentDefaultMode)
                val effectiveMode = overrideMode ?: state.agentDefaultMode
                val defaultLabel = AgentPermissionCopy.modeLabel(state.agentDefaultMode)
                val subtitleText = when {
                    readonly -> stringResource(R.string.settings_agent_perm_role_readonly)
                    overrideMode == null -> stringResource(R.string.settings_agent_perm_role_follows, defaultLabel)
                    isStricter -> stringResource(R.string.settings_agent_perm_role_stricter)
                    else -> AgentPermissionCopy.modeDescription(effectiveMode)
                }
                JGroupItem(GroupPosition.of(index, roles.size)) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                        JRow(
                            title = roleDisplayName(roleId, role),
                            value = AgentPermissionCopy.modeLabel(effectiveMode),
                            subtitle = subtitleText,
                            leadingIcon = PersonaIcons.agents,
                            enabled = enabled && !readonly,
                            chevron = !readonly,
                            modifier = Modifier.testTag("agent-perm-role-$roleId"),
                            onClick = if (!readonly) ({ onPickRole(roleId) }) else null,
                        )
                        if (isException) {
                            Row(
                                modifier = Modifier.padding(start = Tokens.Space.l, end = Tokens.Space.m, bottom = Tokens.Space.s),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                            ) {
                                JTag(
                                    stringResource(R.string.settings_agent_perm_role_exception),
                                    status = if (isStricter) Status.Unknown else Status.NeedsYou,
                                )
                                JButton(
                                    text = stringResource(R.string.settings_agent_perm_role_follow_default),
                                    onClick = { onResetRole(roleId) },
                                    kind = JButtonKind.Quiet,
                                    size = JButtonSize.Small,
                                    enabled = enabled,
                                    modifier = Modifier.testTag("agent-perm-role-reset-$roleId"),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    if (state.config?.permissionDefaults != null) {
        val unset = state.personaPermissionUnset
        val expanded = personaExpanded || unset
        item("agent-perm-persona-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_persona_header))
        }
        item("agent-perm-persona-toggle") {
            val modeLabel = state.personaPermissionMode?.let { AgentPermissionCopy.modeLabel(it) }
                ?: stringResource(R.string.settings_agent_perm_persona_unset)
            JGroupItem(GroupPosition.Single) {
                JRow(
                    title = stringResource(R.string.settings_agent_perm_persona_row),
                    value = modeLabel,
                    subtitle = if (expanded) stringResource(R.string.settings_agent_perm_persona_caption) else null,
                    leadingIcon = PersonaIcons.ai,
                    enabled = enabled,
                    modifier = Modifier.testTag("agent-perm-persona"),
                    onClick = if (expanded) onPickPersonaDefault else onTogglePersonaExpanded,
                )
            }
        }
        if (expanded && unset) {
            item("agent-perm-persona-unset") {
                Spacer(Modifier.height(Tokens.Space.xs))
                JNotice(
                    stringResource(R.string.settings_agent_perm_persona_unset_warning),
                    status = Status.NeedsYou,
                    modifier = Modifier.testTag("agent-perm-persona-warning"),
                )
            }
        }
    }
}

private fun LazyListScope.supervisionScopeSection(
    scope: String,
    enabled: Boolean,
    onPickSupervision: () -> Unit,
) {
    item("agent-perm-supervision-header") {
        JSectionHeader(stringResource(R.string.settings_agent_perm_supervision_header))
    }
    item("agent-perm-supervision-row") {
        val resources = LocalResources.current
        JGroupItem(GroupPosition.Single) {
            JRow(
                title = stringResource(R.string.settings_agent_perm_supervision_row),
                subtitle = supervisionScopeLabel(scope, resources),
                leadingIcon = PersonaIcons.askFirst,
                enabled = enabled,
                modifier = Modifier.testTag("agent-perm-supervision"),
                onClick = onPickSupervision,
            )
        }
    }
    item("agent-perm-supervision-caption") {
        SettingsCaption(stringResource(R.string.settings_agent_perm_supervision_caption))
    }
}

/** Second-step owner confirmation required before escalating the unified permission tier to Full access. */
@Composable
internal fun UnifiedFullAccessConfirmDialog(
    busy: Boolean,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.settings_agent_perm_unified_full_confirm_title),
        text = stringResource(R.string.settings_agent_perm_unified_full_confirm_intro),
        confirm = stringResource(R.string.settings_agent_perm_unified_full_confirm_action) to onConfirm,
        confirmEnabled = !busy,
        confirmLoading = busy,
    ) {
        Column(
            modifier = Modifier.testTag("unified-full-access-confirm"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                stringResource(R.string.settings_agent_perm_unified_full_confirm_boundary_secrets),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
            Text(
                stringResource(R.string.settings_agent_perm_unified_full_confirm_boundary_readonly),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
            Text(
                stringResource(R.string.settings_agent_perm_unified_full_confirm_boundary_downgrade),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
        }
    }
}

internal sealed interface AgentPermissionSheet {
    data object AgentDefault : AgentPermissionSheet
    data object Supervision : AgentPermissionSheet
    data object PersonaDefault : AgentPermissionSheet
    data class Role(val id: String, val label: String) : AgentPermissionSheet
}

@Composable
internal fun AgentPermissionActionSheets(
    sheet: AgentPermissionSheet?,
    state: AgentPermissionsUiState,
    onDismiss: () -> Unit,
    onSelectAgentDefault: (String) -> Unit,
    onSelectSupervision: (String) -> Unit,
    onSelectRole: (String, String?) -> Unit,
    onSelectPersonaDefault: (String) -> Unit,
) {
    val resources = LocalResources.current
    when (sheet) {
        null -> Unit
        AgentPermissionSheet.AgentDefault -> {
            val actions = AgentPermissionCopy.standardModes.map { mode ->
                JAction(
                    AgentPermissionCopy.modeLabel(mode, resources),
                    subtitle = AgentPermissionCopy.modeDescription(mode, resources),
                ) { onSelectAgentDefault(mode) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_sheet_default_title))
        }
        AgentPermissionSheet.Supervision -> {
            val scopes = if (state.config?.agentCardSupervision != null) SUPERVISION_SCOPES else listOf("main_only", "off")
            val actions = scopes.map { scope ->
                JAction(supervisionScopeLabel(scope, resources)) { onSelectSupervision(scope) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_supervision_header))
        }
        AgentPermissionSheet.PersonaDefault -> {
            val actions = AgentPermissionCopy.standardModes.map { mode ->
                JAction(
                    AgentPermissionCopy.modeLabel(mode, resources),
                    subtitle = AgentPermissionCopy.modeDescription(mode, resources),
                ) { onSelectPersonaDefault(mode) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_sheet_persona_title))
        }
        is AgentPermissionSheet.Role -> {
            val actions = listOf(
                JAction(
                    stringResource(R.string.settings_agent_perm_role_follow_default),
                    subtitle = stringResource(
                        R.string.settings_agent_perm_role_follows,
                        AgentPermissionCopy.modeLabel(state.agentDefaultMode, resources),
                    ),
                ) { onSelectRole(sheet.id, null) },
            ) + AgentPermissionCopy.standardModes.map { mode ->
                JAction(
                    AgentPermissionCopy.modeLabel(mode, resources),
                    subtitle = AgentPermissionCopy.modeDescription(mode, resources),
                ) { onSelectRole(sheet.id, mode) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_sheet_role_title, sheet.label))
        }
    }
}

internal enum class PermissionPolicyBlock { Workspace, Personal, Credentials, Trigger }

/** What the server has versus what the owner has selected in the unsaved draft. */
internal enum class PermissionPolicySaveStatus { Saved, Unsaved, NeedsConfirmation }

/**
 * State of the canonical 3+1 Permissions home. [saved] is the server's projection (or null on an
 * older hub without one), [draft] is the owner's unsaved edit. The draft is only ever shown as
 * saved after the server echoes it back; untouched legacy/unmigrated state is never marked modified.
 */
internal data class PermissionPolicyUiState(
    val loading: Boolean = false,
    val saving: Boolean = false,
    val loaded: Boolean = false,
    val saved: PermissionPolicyProjection? = null,
    val migration: PermissionMigrationView? = null,
    val draft: PermissionPolicy? = null,
    val draftPreset: PermissionPreset? = null,
    val loadError: ResText? = null,
    val notice: ResText? = null,
    val noticeError: Boolean = false,
    val pendingConfirmation: PermissionPolicyWrite? = null,
    val manager: String? = null,
) {
    /** True when the hub projects the 3+1 policy and the home can render it. */
    val supported: Boolean get() = saved != null && draft != null

    val savedPolicy: PermissionPolicy? get() = saved?.policy
    val savedPreset: PermissionPreset? get() = saved?.preset

    /** True only after the owner changed the draft; untouched legacy projections stay clean. */
    val dirty: Boolean get() = supported && draft != savedPolicy

    val migrationNotice: PermissionMigrationNotice get() = permissionMigrationNotice(migration)

    /** True when the server asks for a one-time confirmation of legacy/unmigrated settings. */
    val reconciliationPending: Boolean get() = supported && migrationNotice != PermissionMigrationNotice.None

    val status: PermissionPolicySaveStatus
        get() = when {
            dirty -> PermissionPolicySaveStatus.Unsaved
            reconciliationPending -> PermissionPolicySaveStatus.NeedsConfirmation
            else -> PermissionPolicySaveStatus.Saved
        }

    /** The preset the draft currently represents: the tapped preset, else the one its axes match. */
    val selectedPreset: PermissionPreset
        get() = draftPreset ?: draft?.let(::permissionMatchingPreset) ?: PermissionPreset.Custom

    val saveEnabled: Boolean get() = supported && !saving && (dirty || reconciliationPending)
    val discardEnabled: Boolean get() = supported && !saving && dirty
    val confirming: Boolean get() = pendingConfirmation != null
}

/**
 * Model behind the 3+1 Permissions home. One write entry: [save], [reconfirmMigration] and
 * [downgradeToStrictControl] all go through [PermissionPolicyWrites] and adopt the hub's complete
 * echoed assistant view, then refresh the rest of the store so derived views stay consistent.
 *
 * Refresh preserves unsaved work: after the network read returns, dirtiness is rechecked against
 * the live state, so edits made while Reload is in flight are kept, unless it answers for another
 * assistant. Discard resets the
 * draft to the saved policy, so a refresh that returns a newer hub policy adopts it for both saved
 * and draft. A failed refresh keeps the cached server projection and draft, and exposes
 * [PermissionPolicyUiState.loadError] with a working Reload action.
 */
internal class PermissionPolicyModel(
    private val assistant: AssistantManagement,
    private val expectedManager: String? = null,
) {
    private val mutable = MutableStateFlow(PermissionPolicyUiState())
    val state: StateFlow<PermissionPolicyUiState> = mutable.asStateFlow()
    private var loadCounter = 0L

    /** The assistant an answer names, else the one this model is bound to. An earlier answer's owner is not a guide. */
    private fun ownerOf(config: AssistantConfig): String? = config.manager?.takeIf(String::isNotBlank) ?: expectedManager

    suspend fun load() {
        val request = ++loadCounter
        mutable.update { it.copy(loading = true) }
        val config = try {
            assistant.config()
        } catch (cancelled: CancellationException) {
            if (request == loadCounter) mutable.update { it.copy(loading = false) }
            throw cancelled
        } catch (_: Throwable) {
            if (request == loadCounter) {
                mutable.update { it.copy(loading = false, loadError = ResText.of(DsR.string.designsystem_perm_refresh_failed)) }
            }
            return
        }
        if (request != loadCounter) return
        mutable.update { current ->
            val projection = config.permissionPolicy
            val migration = config.permissionMigration
            val manager = ownerOf(config)
            if (projection == null) {
                // N-1 hub without the 3+1 projection: the legacy sections take over again.
                return@update current.copy(
                    loading = false,
                    loaded = true,
                    saved = null,
                    migration = null,
                    draft = null,
                    draftPreset = null,
                    loadError = null,
                    pendingConfirmation = null,
                    manager = manager,
                )
            }
            // Recheck after the refresh completes instead of trusting only what was captured before
            // the await: a draft that still holds unsaved changes wins. Discard resets the draft to
            // the saved policy, so a discarded draft is not preserved and adopts the newer hub
            // projection; edits made after a discard differ from the saved policy again and win.
            // A draft, an open confirmation and the last save's notice are for the owner they were made under. An
            // answer from another one, or one that starts or stops naming its owner, drops them.
            val sameOwner = current.manager == manager
            val keepDraft = sameOwner && current.draft != null && current.draft != current.savedPolicy
            current.copy(
                loading = false,
                loaded = true,
                saved = projection,
                migration = migration,
                draft = if (keepDraft) current.draft else projection.policy,
                draftPreset = if (keepDraft) current.draftPreset else projection.preset,
                pendingConfirmation = current.pendingConfirmation.takeIf { sameOwner },
                notice = current.notice.takeIf { sameOwner },
                noticeError = current.noticeError && sameOwner,
                loadError = null,
                manager = manager,
            )
        }
    }

    private fun edit(transform: (PermissionPolicy) -> PermissionPolicy) {
        mutable.update { current ->
            val draft = current.draft ?: return@update current
            if (current.saving || !current.supported) return@update current
            val next = transform(draft)
            if (next == draft) return@update current
            current.copy(
                draft = next,
                draftPreset = permissionMatchingPreset(next),
                pendingConfirmation = null,
                notice = null,
                noticeError = false,
            )
        }
    }

    fun selectPreset(preset: PermissionPreset) {
        if (!preset.selectable) return
        val preview = permissionPresetPolicy(preset) ?: return
        mutable.update { current ->
            if (!current.supported || current.saving) return@update current
            if (current.draft == preview && current.draftPreset == preset) return@update current
            current.copy(
                draft = preview,
                draftPreset = preset,
                pendingConfirmation = null,
                notice = null,
                noticeError = false,
            )
        }
    }

    fun setWorkspaceTier(tier: PermissionWorkspaceTier) = edit { policy ->
        val workspace = policy.workspace
        val confirm = if (tier == PermissionWorkspaceTier.FullAccess) workspace.confirmHighRiskChanges else true
        if (workspace.tier == tier && workspace.confirmHighRiskChanges == confirm) return@edit policy
        policy.copy(workspace = workspace.copy(tier = tier, confirmHighRiskChanges = confirm))
    }

    /** High-risk confirmation only applies under Full access; other tiers ignore the change. */
    fun setConfirmHighRisk(enabled: Boolean) = edit { policy ->
        if (policy.workspace.tier != PermissionWorkspaceTier.FullAccess) return@edit policy
        if (policy.workspace.confirmHighRiskChanges == enabled) return@edit policy
        policy.copy(workspace = policy.workspace.copy(confirmHighRiskChanges = enabled))
    }

    fun setPersonalTier(domain: PermissionPersonalDomain, tier: PermissionPersonalTier) =
        edit { domain.withTier(it, tier) }

    fun setCredentialTier(domain: PermissionCredentialDomain, tier: PermissionCredentialTier) =
        edit { domain.withTier(it, tier) }

    fun setAutomationTier(tier: PermissionAutomationTier) = edit { policy ->
        if (policy.trigger.automationTier == tier) return@edit policy
        policy.copy(trigger = policy.trigger.copy(automationTier = tier))
    }

    fun setExternalTier(tier: PermissionExternalTier) = edit { policy ->
        if (policy.trigger.externalTier == tier) return@edit policy
        policy.copy(trigger = policy.trigger.copy(externalTier = tier))
    }

    fun discard() {
        mutable.update { current ->
            val saved = current.saved ?: return@update current
            if (current.saving || !current.dirty) return@update current
            current.copy(
                draft = saved.policy,
                draftPreset = saved.preset,
                pendingConfirmation = null,
                notice = null,
                noticeError = false,
            )
        }
    }

    /**
     * What a button pressed on a page that showed [shown] acts on; null when nothing can be saved now, or when a refresh
     * has brought in another assistant that the page does not show yet.
     */
    private fun savable(shown: PermissionPolicyUiState): PermissionPolicyUiState? =
        mutable.value.takeIf { it.supported && !it.saving && it.manager == shown.manager }

    /**
     * Saves the draft (or, for an untouched legacy projection that needs reconciliation, the
     * unchanged complete document). An escalation opens [PermissionPolicyUiState.pendingConfirmation]
     * instead of writing; the hub's own confirmation-required refusal is handled the same way.
     */
    suspend fun save(shown: PermissionPolicyUiState = mutable.value) {
        val current = savable(shown) ?: return
        val draft = current.draft ?: return
        val saved = current.saved ?: return
        val write: PermissionPolicyWrite
        val target: PermissionPolicy
        if (!current.dirty) {
            if (!current.reconciliationPending) return
            write = PermissionPolicyWrite.Document(saved.policy)
            target = saved.policy
        } else {
            val matched = current.draftPreset?.takeIf { it.selectable && permissionPresetPolicy(it) == draft }
                ?: permissionMatchingPreset(draft).takeIf { it.selectable }
            val presetPolicy = matched?.let(::permissionPresetPolicy)
            if (matched != null && presetPolicy != null && presetPolicy == draft) {
                write = PermissionPolicyWrite.Preset(matched)
                target = presetPolicy
            } else {
                write = PermissionPolicyWrite.Document(draft)
                target = draft
            }
        }
        if (permissionPolicyEscalates(current = saved.policy, next = target)) {
            mutable.update { it.copy(pendingConfirmation = write, notice = null, noticeError = false) }
            return
        }
        send(write, confirmed = false)
    }

    /** One-tap reconciliation of an untouched legacy/unmigrated projection; never escalates. */
    suspend fun reconfirmMigration(shown: PermissionPolicyUiState = mutable.value) {
        val current = savable(shown) ?: return
        if (current.dirty || !current.reconciliationPending) return
        val saved = current.saved ?: return
        send(PermissionPolicyWrite.Document(saved.policy), confirmed = false)
    }

    /** One-tap downgrade to the safest preset (Strict control). */
    suspend fun downgradeToStrictControl(shown: PermissionPolicyUiState = mutable.value) {
        savable(shown) ?: return
        send(PermissionPolicyWrite.Preset(PermissionPreset.StrictControl), confirmed = false)
    }

    suspend fun confirmEscalation() {
        val pending = mutable.value.pendingConfirmation ?: return
        if (mutable.value.saving) return
        send(pending, confirmed = true)
    }

    fun cancelEscalation() {
        mutable.update { if (it.saving) it else it.copy(pendingConfirmation = null) }
    }

    private suspend fun send(write: PermissionPolicyWrite, confirmed: Boolean) {
        val current = mutable.value
        if (!current.supported || current.saving) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val writes = PermissionPolicyWrites(assistant, expectedManager = current.manager ?: expectedManager)
            val result = writes.save(write, confirmed)
            // A refresh may have brought in another assistant meanwhile. This answer, and any confirmation it asks
            // for, belongs to the previous one.
            if (mutable.value.manager != current.manager) return
            when (result) {
                is PermissionPolicyWriteResult.Saved -> {
                    adopt(result.config)
                    // Refresh the rest of the settings store so derived badges and views stay consistent.
                    load()
                }
                is PermissionPolicyWriteResult.ConfirmationRequired -> mutable.update {
                    if (confirmed) {
                        it.copy(
                            saving = false,
                            pendingConfirmation = null,
                            notice = ResText.of(DsR.string.designsystem_perm_save_unconfirmed),
                            noticeError = true,
                        )
                    } else {
                        it.copy(saving = false, pendingConfirmation = result.write)
                    }
                }
                is PermissionPolicyWriteResult.Failed -> mutable.update {
                    val unconfirmed = result.code == PermissionPolicyWrites.PERMISSION_POLICY_UNCONFIRMED
                    it.copy(
                        saving = false,
                        pendingConfirmation = null,
                        notice = ResText.of(
                            if (unconfirmed) DsR.string.designsystem_perm_save_unconfirmed else DsR.string.designsystem_perm_save_failed,
                        ),
                        noticeError = true,
                    )
                }
            }
        } catch (cancelled: CancellationException) {
            mutable.update { it.copy(saving = false) }
            throw cancelled
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    private fun adopt(config: AssistantConfig) {
        val projection = config.permissionPolicy ?: return
        mutable.update { current ->
            current.copy(
                loaded = true,
                saved = projection,
                migration = config.permissionMigration,
                draft = projection.policy,
                draftPreset = projection.preset,
                loadError = null,
                pendingConfirmation = null,
                manager = ownerOf(config),
                notice = ResText.of(DsR.string.designsystem_perm_saved_toast),
                noticeError = false,
            )
        }
    }
}

/** Callbacks the Permissions home hands to [permissionPolicySections]. */
internal data class PermissionPolicyActions(
    val onReload: () -> Unit = {},
    val onSelectPreset: (PermissionPreset) -> Unit = {},
    val onSetWorkspaceTier: (PermissionWorkspaceTier) -> Unit = {},
    val onSetConfirmHighRisk: (Boolean) -> Unit = {},
    val onSetPersonalTier: (PermissionPersonalDomain, PermissionPersonalTier) -> Unit = { _, _ -> },
    val onSetCredentialTier: (PermissionCredentialDomain, PermissionCredentialTier) -> Unit = { _, _ -> },
    val onSetAutomationTier: (PermissionAutomationTier) -> Unit = {},
    val onSetExternalTier: (PermissionExternalTier) -> Unit = {},
    val onSave: () -> Unit = {},
    val onDiscard: () -> Unit = {},
    val onReconfirm: () -> Unit = {},
    val onDowngrade: () -> Unit = {},
    val onOpenSheet: (PermissionPolicySheet) -> Unit = {},
)

internal sealed interface PermissionPolicySheet {
    data object AutomationTier : PermissionPolicySheet
    data object ExternalTier : PermissionPolicySheet
    data class Personal(val domain: PermissionPersonalDomain) : PermissionPolicySheet
    data class Credential(val domain: PermissionCredentialDomain) : PermissionPolicySheet
}

/**
 * The unified 3+1 Permissions home sections: saved/selected preset status, unsaved banner, legacy
 * migration banner with one-tap reconfirm/downgrade, the three presets, the four orthogonal blocks
 * (Workspace & Device, Outward & Personal Domains, Credentials & Sovereignty, Trigger Trust &
 * Automation), hard boundaries, the five-boolean copy boundary, and what each scope covers.
 */
internal fun LazyListScope.permissionPolicySections(
    state: PermissionPolicyUiState,
    actions: PermissionPolicyActions,
) {
    if (!state.supported) {
        state.loadError?.let { error ->
            item("permission-policy-refresh-error") {
                JNotice(
                    text = error.text(),
                    status = Status.NeedsYou,
                    actionLabel = stringResource(DsR.string.designsystem_perm_reload),
                    onAction = actions.onReload,
                    modifier = Modifier.testTag("permission-policy-refresh-error"),
                )
            }
        }
        if (state.loading && !state.loaded) {
            item("permission-policy-loading") { JLoading(text = stringResource(DsR.string.designsystem_perm_loading)) }
        }
        return
    }
    val draft = state.draft ?: return
    val savedPreset = state.savedPreset ?: PermissionPreset.Custom
    val enabled = !state.saving

    state.loadError?.let { error ->
        item("permission-policy-refresh-error") {
            JNotice(
                text = error.text(),
                status = Status.NeedsYou,
                actionLabel = stringResource(DsR.string.designsystem_perm_reload),
                onAction = actions.onReload,
                modifier = Modifier.testTag("permission-policy-refresh-error"),
            )
        }
    }
    state.notice?.let { notice ->
        item("permission-policy-notice") {
            JNotice(
                text = notice.text(),
                status = if (state.noticeError) Status.NeedsYou else Status.Unknown,
                modifier = Modifier.testTag("permission-policy-notice"),
            )
        }
    }

    // Saved server state versus the unsaved draft: the saved preset is always named explicitly.
    item("permission-policy-status") {
        val statusLabel = when (state.status) {
            PermissionPolicySaveStatus.Saved -> stringResource(DsR.string.designsystem_perm_status_saved)
            PermissionPolicySaveStatus.Unsaved -> stringResource(DsR.string.designsystem_perm_status_unsaved)
            PermissionPolicySaveStatus.NeedsConfirmation -> stringResource(DsR.string.designsystem_perm_status_needs_confirmation)
        }
        val headline = if (state.dirty) {
            stringResource(DsR.string.designsystem_perm_selected_preset, PermissionPolicyCopy.presetTitle(state.selectedPreset))
        } else {
            stringResource(DsR.string.designsystem_perm_saved_preset, PermissionPolicyCopy.presetTitle(savedPreset))
        }
        val subtitle = if (state.dirty) {
            stringResource(DsR.string.designsystem_perm_saved_preset, PermissionPolicyCopy.presetTitle(savedPreset))
        } else {
            stringResource(DsR.string.designsystem_perm_home_intro)
        }
        JGroupItem(GroupPosition.Single, Modifier.testTag("permission-policy-status")) {
            JRow(
                title = headline,
                subtitle = subtitle,
                subtitleLines = Int.MAX_VALUE,
                titleLines = 2,
                chevron = false,
                trailing = {
                    JTag(
                        statusLabel,
                        status = if (state.status == PermissionPolicySaveStatus.Saved) Status.Unknown else Status.NeedsYou,
                        modifier = Modifier.testTag("permission-policy-status-tag"),
                    )
                },
            )
        }
    }

    if (state.dirty) {
        item("permission-policy-unsaved-banner") {
            Spacer(Modifier.height(Tokens.Space.s))
            JNotice(
                text = stringResource(DsR.string.designsystem_perm_unsaved_banner),
                status = Status.NeedsYou,
                modifier = Modifier.testTag("permission-policy-unsaved-banner"),
            )
        }
    }

    if (state.reconciliationPending) {
        item("permission-policy-migration") {
            Spacer(Modifier.height(Tokens.Space.s))
            JNotice(
                title = PermissionPolicyCopy.migrationTitle(state.migrationNotice),
                text = PermissionPolicyCopy.migrationMessage(state.migrationNotice),
                status = Status.NeedsYou,
                modifier = Modifier.testTag("permission-policy-migration"),
            )
        }
        item("permission-policy-migration-actions") {
            Row(
                modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.s),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JButton(
                    text = stringResource(DsR.string.designsystem_perm_migration_reconfirm),
                    onClick = actions.onReconfirm,
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    enabled = enabled && !state.dirty,
                    modifier = Modifier.testTag("permission-policy-reconfirm"),
                )
                JButton(
                    text = stringResource(DsR.string.designsystem_perm_migration_downgrade),
                    onClick = actions.onDowngrade,
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Medium,
                    enabled = enabled,
                    modifier = Modifier.testTag("permission-policy-downgrade"),
                )
            }
        }
    }

    // Presets
    item("permission-policy-presets-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_presets_title)) }
    item("permission-policy-presets-hint") { SettingsCaption(stringResource(DsR.string.designsystem_perm_presets_hint)) }
    val presets = PermissionPreset.SELECTABLE
    presets.forEachIndexed { index, preset ->
        item("permission-policy-preset-${preset.wire}") {
            val selected = state.selectedPreset == preset
            val isSaved = savedPreset == preset
            val isUnsaved = state.dirty && selected && !isSaved
            JGroupItem(
                GroupPosition.of(index, presets.size),
                Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush),
            ) {
                JRow(
                    title = PermissionPolicyCopy.presetTitle(preset),
                    subtitle = PermissionPolicyCopy.presetDetail(preset),
                    subtitleLines = Int.MAX_VALUE,
                    titleLines = 2,
                    leading = { JRadio(selected = selected, onClick = null, enabled = enabled) },
                    chevron = false,
                    selected = selected,
                    enabled = enabled,
                    role = Role.RadioButton,
                    titleAccessory = {
                        Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs), verticalAlignment = Alignment.CenterVertically) {
                            // The server defines Developer velocity as RecommendedPreset; keep the
                            // recommendation visible alongside the saved/unsaved state tags.
                            if (preset == PermissionPreset.DeveloperVelocity) {
                                JTag(stringResource(DsR.string.designsystem_perm_preset_recommended), status = Status.Unknown)
                            }
                            if (isSaved) JTag(stringResource(DsR.string.designsystem_perm_saved), status = Status.Unknown)
                            if (isUnsaved) JTag(stringResource(DsR.string.designsystem_perm_unsaved), status = Status.NeedsYou)
                        }
                    },
                    modifier = Modifier.testTag("permission-policy-preset-${preset.wire}"),
                    onClick = if (enabled) ({ actions.onSelectPreset(preset) }) else null,
                )
            }
        }
    }
    item("permission-policy-save-actions") {
        Row(
            modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.m),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JButton(
                text = stringResource(DsR.string.designsystem_perm_save_changes),
                onClick = actions.onSave,
                kind = JButtonKind.Primary,
                size = JButtonSize.Medium,
                enabled = state.saveEnabled,
                loading = state.saving,
                loadingText = stringResource(DsR.string.designsystem_perm_saving),
                modifier = Modifier.testTag("permission-policy-save"),
            )
            JButton(
                text = stringResource(DsR.string.designsystem_perm_discard_changes),
                onClick = actions.onDiscard,
                kind = JButtonKind.Quiet,
                size = JButtonSize.Medium,
                enabled = state.discardEnabled,
                modifier = Modifier.testTag("permission-policy-discard"),
            )
        }
    }

    // Block 1: Workspace & Device
    item("permission-policy-workspace-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_workspace_title)) }
    item("permission-policy-workspace-hint") { SettingsCaption(stringResource(DsR.string.designsystem_perm_workspace_hint)) }
    val workspaceTiers = PermissionWorkspaceTier.ALL
    workspaceTiers.forEachIndexed { index, tier ->
        item("permission-policy-workspace-${tier.wire}") {
            val selected = draft.workspace.tier == tier
            JGroupItem(
                GroupPosition.of(index, workspaceTiers.size),
                Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush),
            ) {
                JRow(
                    title = PermissionPolicyCopy.workspaceTierTitle(tier),
                    subtitle = PermissionPolicyCopy.workspaceTierDetail(tier),
                    subtitleLines = Int.MAX_VALUE,
                    titleLines = 2,
                    leading = { JRadio(selected = selected, onClick = null, enabled = enabled) },
                    chevron = false,
                    selected = selected,
                    enabled = enabled,
                    role = Role.RadioButton,
                    modifier = Modifier.testTag("permission-policy-workspace-${tier.wire}"),
                    onClick = if (enabled) ({ actions.onSetWorkspaceTier(tier) }) else null,
                )
            }
        }
    }
    item("permission-policy-confirm-high-risk") {
        val fullAccess = draft.workspace.tier == PermissionWorkspaceTier.FullAccess
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
            JSwitchRow(
                title = stringResource(DsR.string.designsystem_perm_confirm_high_risk),
                checked = draft.workspace.confirmHighRiskChanges,
                onCheckedChange = { actions.onSetConfirmHighRisk(it) },
                subtitle = if (fullAccess) {
                    stringResource(DsR.string.designsystem_perm_confirm_high_risk_hint)
                } else {
                    stringResource(DsR.string.designsystem_perm_confirm_high_risk_full_access_only)
                },
                subtitleLines = Int.MAX_VALUE,
                titleLines = 2,
                enabled = enabled && fullAccess,
                modifier = Modifier.testTag("permission-policy-confirm-high-risk"),
            )
        }
    }

    // Block 2: Outward & Personal Domains
    item("permission-policy-personal-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_personal_title)) }
    item("permission-policy-personal-hint") { SettingsCaption(stringResource(DsR.string.designsystem_perm_personal_hint)) }
    val personalDomains = PermissionPersonalDomain.ALL
    personalDomains.forEachIndexed { index, domain ->
        item("permission-policy-personal-${domain.wire}") {
            val resources = LocalResources.current
            val domainPolicy = domain.policyIn(draft)
            val scopeSummary = if (domainPolicy.tier == PermissionPersonalTier.AutoWithinScope) {
                PermissionPolicyCopy.personalScopeSummary(domain, domainPolicy.scope, resources)
            } else {
                null
            }
            val subtitle = listOfNotNull(
                resources.getString(PermissionPolicyCopy.personalDomainHintRes(domain)),
                scopeSummary,
            ).joinToString("\n")
            JGroupItem(
                GroupPosition.of(index, personalDomains.size),
                Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush),
            ) {
                JRow(
                    title = resources.getString(PermissionPolicyCopy.personalDomainTitleRes(domain)),
                    value = PermissionPolicyCopy.personalTierTitle(domainPolicy.tier),
                    subtitle = subtitle,
                    subtitleLines = Int.MAX_VALUE,
                    titleLines = 2,
                    enabled = enabled,
                    modifier = Modifier.testTag("permission-policy-personal-${domain.wire}"),
                    onClick = if (enabled) ({ actions.onOpenSheet(PermissionPolicySheet.Personal(domain)) }) else null,
                )
            }
        }
    }

    // Block 3: Credentials & Sovereignty
    item("permission-policy-credentials-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_credentials_title)) }
    item("permission-policy-credentials-hint") { SettingsCaption(stringResource(DsR.string.designsystem_perm_credentials_hint)) }
    val credentialDomains = PermissionCredentialDomain.ALL
    credentialDomains.forEachIndexed { index, domain ->
        item("permission-policy-credential-${domain.wire}") {
            val resources = LocalResources.current
            val domainPolicy = domain.policyIn(draft)
            val vaultSummary = if (domainPolicy.tier == PermissionCredentialTier.ManagedVaultAutoFill) {
                PermissionPolicyCopy.vaultTargetsSummary(domainPolicy.allowedVaultTargets, resources)
            } else {
                null
            }
            val subtitle = listOfNotNull(
                resources.getString(PermissionPolicyCopy.credentialDomainHintRes(domain)),
                vaultSummary,
            ).joinToString("\n")
            JGroupItem(
                GroupPosition.of(index, credentialDomains.size),
                Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush),
            ) {
                JRow(
                    title = resources.getString(PermissionPolicyCopy.credentialDomainTitleRes(domain)),
                    value = PermissionPolicyCopy.credentialTierTitle(domainPolicy.tier),
                    subtitle = subtitle,
                    subtitleLines = Int.MAX_VALUE,
                    titleLines = 2,
                    enabled = enabled,
                    modifier = Modifier.testTag("permission-policy-credential-${domain.wire}"),
                    onClick = if (enabled) ({ actions.onOpenSheet(PermissionPolicySheet.Credential(domain)) }) else null,
                )
            }
        }
    }

    // Block 4: Trigger Trust & Automation
    item("permission-policy-trigger-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_trigger_title)) }
    item("permission-policy-trigger-hint") { SettingsCaption(stringResource(DsR.string.designsystem_perm_trigger_hint)) }
    item("permission-policy-owner-direct") {
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
            JRow(
                title = stringResource(DsR.string.designsystem_perm_trigger_owner_direct),
                subtitle = stringResource(DsR.string.designsystem_perm_trigger_owner_direct_desc),
                subtitleLines = Int.MAX_VALUE,
                titleLines = 2,
                chevron = false,
                modifier = Modifier.testTag("permission-policy-owner-direct"),
            )
        }
    }
    item("permission-policy-automation-tier") {
        val resources = LocalResources.current
        val trigger = draft.trigger
        val subtitle = listOf(
            resources.getString(PermissionPolicyCopy.automationTierDetailRes(trigger.automationTier)),
            resources.getString(DsR.string.designsystem_perm_trigger_automation_rules_hint),
            PermissionPolicyCopy.automationRulesSummary(trigger.automationRules, resources),
        ).joinToString("\n")
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
            JRow(
                title = resources.getString(DsR.string.designsystem_perm_trigger_automation_rules),
                value = PermissionPolicyCopy.automationTierTitle(trigger.automationTier, resources),
                subtitle = subtitle,
                subtitleLines = Int.MAX_VALUE,
                titleLines = 2,
                enabled = enabled,
                modifier = Modifier.testTag("permission-policy-automation-tier"),
                onClick = if (enabled) ({ actions.onOpenSheet(PermissionPolicySheet.AutomationTier) }) else null,
            )
        }
    }
    item("permission-policy-external-tier") {
        val resources = LocalResources.current
        val trigger = draft.trigger
        val subtitle = listOf(
            resources.getString(PermissionPolicyCopy.externalTierDetailRes(trigger.externalTier)),
            resources.getString(DsR.string.designsystem_perm_trigger_external_input_hint),
            PermissionPolicyCopy.externalAllowedActionsSummary(trigger.externalAllowedActions, resources),
        ).joinToString("\n")
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
            JRow(
                title = resources.getString(DsR.string.designsystem_perm_trigger_external_input),
                value = PermissionPolicyCopy.externalTierTitle(trigger.externalTier, resources),
                subtitle = subtitle,
                subtitleLines = Int.MAX_VALUE,
                titleLines = 2,
                enabled = enabled,
                modifier = Modifier.testTag("permission-policy-external-tier"),
                onClick = if (enabled) ({ actions.onOpenSheet(PermissionPolicySheet.ExternalTier) }) else null,
            )
        }
    }

    // Hard boundaries
    item("permission-policy-hard-boundaries-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_boundaries_title)) }
    item("permission-policy-hard-boundaries") {
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s).testTag("permission-policy-hard-boundaries")) {
            Column(
                modifier = Modifier.fillMaxWidth().padding(horizontal = pagePadding, vertical = Tokens.Space.m),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                PermissionPolicyCopy.hardBoundaryResources.forEach { res ->
                    Text(stringResource(res), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                }
            }
        }
    }
    item("permission-policy-copy-boundary") {
        SettingsCaption(
            stringResource(PermissionPolicyCopy.copyBoundaryResource),
            Modifier.padding(horizontal = pagePadding, vertical = Tokens.Space.s).testTag("permission-policy-copy-boundary"),
        )
    }

    // What each scope covers
    item("permission-policy-scopes-header") { JSectionHeader(stringResource(DsR.string.designsystem_perm_scopes_title)) }
    item("permission-policy-scopes") {
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s).testTag("permission-policy-scopes")) {
            Column(Modifier.fillMaxWidth()) {
                PermissionPolicyCopy.scopeNoteResources.forEachIndexed { index, (titleRes, detailRes) ->
                    JRow(
                        title = stringResource(titleRes),
                        subtitle = stringResource(detailRes),
                        subtitleLines = Int.MAX_VALUE,
                        titleLines = 2,
                        chevron = false,
                        modifier = Modifier.testTag("permission-policy-scope-$index"),
                    )
                }
            }
        }
    }
}

/** Option sheets for the four-tier personal/credential domains and the two trigger tiers. */
@Composable
internal fun PermissionPolicyActionSheets(
    sheet: PermissionPolicySheet?,
    state: PermissionPolicyUiState,
    onDismiss: () -> Unit,
    onSelectPersonalTier: (PermissionPersonalDomain, PermissionPersonalTier) -> Unit,
    onSelectCredentialTier: (PermissionCredentialDomain, PermissionCredentialTier) -> Unit,
    onSelectAutomationTier: (PermissionAutomationTier) -> Unit,
    onSelectExternalTier: (PermissionExternalTier) -> Unit,
) {
    val draft = state.draft
    when (sheet) {
        null -> Unit
        is PermissionPolicySheet.Personal -> {
            if (draft == null) return
            val current = sheet.domain.policyIn(draft).tier
            val actions = PermissionPersonalTier.ALL.map { tier ->
                JAction(
                    PermissionPolicyCopy.personalTierTitle(tier),
                    subtitle = PermissionPolicyCopy.personalTierDetail(tier),
                    checked = current == tier,
                ) { onSelectPersonalTier(sheet.domain, tier) }
            }
            JActionSheet(
                actions,
                onDismiss,
                title = stringResource(PermissionPolicyCopy.personalDomainTitleRes(sheet.domain)),
                multilineActions = true,
            )
        }
        is PermissionPolicySheet.Credential -> {
            if (draft == null) return
            val current = sheet.domain.policyIn(draft).tier
            val actions = PermissionCredentialTier.ALL.map { tier ->
                JAction(
                    PermissionPolicyCopy.credentialTierTitle(tier),
                    subtitle = PermissionPolicyCopy.credentialTierDetail(tier),
                    checked = current == tier,
                ) { onSelectCredentialTier(sheet.domain, tier) }
            }
            JActionSheet(
                actions,
                onDismiss,
                title = stringResource(PermissionPolicyCopy.credentialDomainTitleRes(sheet.domain)),
                multilineActions = true,
            )
        }
        PermissionPolicySheet.AutomationTier -> {
            if (draft == null) return
            val current = draft.trigger.automationTier
            val actions = PermissionAutomationTier.ALL.map { tier ->
                JAction(
                    PermissionPolicyCopy.automationTierTitle(tier),
                    subtitle = PermissionPolicyCopy.automationTierDetail(tier),
                    checked = current == tier,
                ) { onSelectAutomationTier(tier) }
            }
            JActionSheet(
                actions,
                onDismiss,
                title = stringResource(DsR.string.designsystem_perm_trigger_automation_rules),
                multilineActions = true,
            )
        }
        PermissionPolicySheet.ExternalTier -> {
            if (draft == null) return
            val current = draft.trigger.externalTier
            val actions = PermissionExternalTier.ALL.map { tier ->
                JAction(
                    PermissionPolicyCopy.externalTierTitle(tier),
                    subtitle = PermissionPolicyCopy.externalTierDetail(tier),
                    checked = current == tier,
                ) { onSelectExternalTier(tier) }
            }
            JActionSheet(
                actions,
                onDismiss,
                title = stringResource(DsR.string.designsystem_perm_trigger_external_input),
                multilineActions = true,
            )
        }
    }
}

/** Second-step owner confirmation shown before a write that widens authority is sent. */
@Composable
internal fun PermissionPolicyConfirmDialog(
    state: PermissionPolicyUiState,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    if (!state.confirming) return
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(DsR.string.designsystem_perm_confirm_title),
        text = stringResource(DsR.string.designsystem_perm_confirm_intro),
        confirm = stringResource(DsR.string.designsystem_perm_confirm_allow_action) to onConfirm,
        confirmEnabled = !state.saving,
        confirmLoading = state.saving,
        dismissEnabled = !state.saving,
    ) {
        Column(
            modifier = Modifier.testTag("permission-policy-confirm-dialog"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                stringResource(DsR.string.designsystem_perm_confirm_boundary_secrets),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
            Text(
                stringResource(DsR.string.designsystem_perm_confirm_boundary_copy),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
        }
    }
}
