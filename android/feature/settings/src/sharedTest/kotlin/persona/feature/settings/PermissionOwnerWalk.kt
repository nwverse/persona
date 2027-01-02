package persona.feature.settings

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.isSelected
import androidx.compose.ui.test.junit4.ComposeContentTestRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToIndex
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeDown
import androidx.test.platform.app.InstrumentationRegistry
import java.lang.reflect.Proxy
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import org.junit.Assert.assertEquals
import persona.core.contracts.StandingAuthorizationList
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.PermissionMigrationSource
import persona.core.contracts.api.PermissionMigrationView
import persona.core.contracts.api.PermissionPolicyProjection
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionTier
import persona.core.contracts.api.StandingAuthorizationsSource
import persona.core.contracts.api.permissionPresetPolicy
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.R as DsR
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/** The two pages that save an assistant's permission, by the tags of what [walk] presses on them. */
internal enum class PermissionPage(
    val settings: (String) -> AssistantConfig,
    val initial: String,
    val other: String,
    val full: String,
    /** Null: choosing a row saves it. */
    val save: String?,
    val dialog: String,
    @StringRes val confirm: Int,
) {
    FourTiers(
        settings = ::tierSettings,
        initial = "unified-permission-tier-default",
        other = "unified-permission-tier-auto",
        full = "unified-permission-tier-bypassPermissions",
        save = null,
        dialog = "unified-full-access-confirm",
        confirm = R.string.settings_agent_perm_unified_full_confirm_action,
    ),
    ThreePlusOne(
        settings = { policySettings(it) },
        initial = "permission-policy-preset-strict_control",
        other = "permission-policy-preset-developer_velocity",
        full = "permission-policy-preset-full_custody",
        save = "permission-policy-save",
        dialog = "permission-policy-confirm-dialog",
        confirm = DsR.string.designsystem_perm_confirm_allow_action,
    ),
}

/**
 * The page as its owner uses it with the default assistant: cancel Full access, confirm it, come back to the page, and have
 * the default change while a save is out. The unit test and the device test take the same walk; [shot] names each picture.
 */
internal fun ComposeContentTestRule.walk(page: PermissionPage, dark: Boolean = false, shot: (String) -> Unit = {}) {
    val hub = TwoAssistants(page.settings)
    val management = hub.client()
    var visit by mutableIntStateOf(1)
    setContent {
        PersonaTheme(darkTheme = dark, reduceMotion = true) {
            Box(Modifier.fillMaxSize()) {
                key(visit) { StandingAuthorizationsPage(NoGrants, emptyList(), onBack = {}, assistantManagement = management) }
            }
        }
    }
    fun reach(tag: String) = onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(tag))
    fun choose(row: String) = listOfNotNull(row, page.save).forEach { tag ->
        reach(tag)
        onNodeWithTag(tag).performClick()
    }
    fun shows(row: String, picture: String) {
        // Settings arrive above what the page shows first, so the row can be out of view.
        waitUntil(10_000) {
            runCatching { reach(row) }.isSuccess && onAllNodes(hasTestTag(row) and isSelected()).fetchSemanticsNodes().isNotEmpty()
        }
        shot(picture)
    }
    fun press(@StringRes button: Int) =
        onNodeWithText(InstrumentationRegistry.getInstrumentation().targetContext.getString(button)).performClick()
    fun savedTo(vararg owners: String) = runOnIdle { assertEquals(owners.toList(), hub.writes.map { it.first }) }

    shows(page.initial, "1-opened")
    choose(page.full)
    onNodeWithTag(page.dialog).assertIsDisplayed()
    shot("2-asks-first")
    press(DsR.string.designsystem_cancel)
    onAllNodesWithTag(page.dialog).assertCountEquals(0)
    savedTo()

    choose(page.full)
    press(page.confirm)
    savedTo("assistant")
    shows(page.full, "3-saved")
    runOnIdle { visit++ }
    shows(page.full, "4-opened-again")

    // The default changes while a save is out. The answer comes when the page already shows the next assistant.
    val answer = CompletableDeferred<Unit>()
    runOnIdle { hub.duringWrite = { answer.await() } }
    choose(page.other)
    savedTo("assistant", "assistant")
    runOnIdle {
        hub.duringWrite = {}
        hub.default = "work"
    }
    pullToRefresh()
    shows(page.initial, "5-next-assistant")
    runOnIdle { answer.complete(Unit) }
    shows(page.initial, "6-after-the-late-answer")

    choose(page.full)
    onNodeWithTag(page.dialog).assertIsDisplayed()
    savedTo("assistant", "assistant")
    press(page.confirm)
    savedTo("assistant", "assistant", "work")
    shows(page.full, "7-next-assistant-saved")
}

internal fun tierSettings(owner: String) = AssistantConfig(
    manager = owner,
    permissionTier = PermissionTier.Default,
    permissionTierExplicit = true,
    permissionTiers = PermissionTier.ALL,
)

internal fun policySettings(
    owner: String,
    preset: PermissionPreset = PermissionPreset.StrictControl,
    reconcile: Boolean = false,
) = AssistantConfig(
    manager = owner,
    permissionPolicy = projection(preset),
    permissionMigration = PermissionMigrationView(
        source = if (reconcile) PermissionMigrationSource.LegacyMigration else PermissionMigrationSource.ExplicitPolicy,
        legacyMixed = false, reconciliationRequired = reconcile,
    ),
)

private fun projection(preset: PermissionPreset) =
    PermissionPolicyProjection(preset, checkNotNull(permissionPresetPolicy(preset)))

/** Refreshes the page the way its owner does. */
internal fun ComposeContentTestRule.pullToRefresh() {
    onNode(hasScrollToNodeAction()).performScrollToIndex(0)
        .performTouchInput { swipeDown(startY = height * 0.3f, endY = height * 0.9f) }
}

/**
 * Two assistants behind one hub that refuses, as the server does, a permission write that names neither. It saves any other
 * such write to the default one.
 */
internal class TwoAssistants(settings: (String) -> AssistantConfig) {
    val saved = listOf("assistant", "work").associateWith(settings).toMutableMap()
    val writes = mutableListOf<Pair<String?, AssistantConfigUpdate>>()
    var default = "assistant"
    var beforeRead: suspend () -> Unit = {}

    /** Runs once the hub has answered a read, before the answer arrives. */
    var afterRead: suspend () -> Unit = {}

    /** Runs once a write has reached the hub, before its answer arrives. */
    var duringWrite: suspend () -> Unit = {}

    /** What the hub answers to a write, from the settings it saved. */
    var echo: (AssistantConfig) -> AssistantConfig = { it }

    /** False: an older hub, which saves a write that names no assistant to the default one. */
    var ownerRequired = true

    fun savedByOther(owner: String): AssistantConfig = saved.entries.single { it.key != owner }.value

    /** What Settings holds for the picked assistant; the default's names none. */
    fun client(named: String? = null): AssistantManagement = Client(named)

    private inner class Client(private val named: String?) : AssistantManagement by unexpected() {
        override fun forManager(manager: String?): AssistantManagement = Client(manager?.takeIf(String::isNotBlank))

        override suspend fun config(): AssistantConfig {
            beforeRead()
            return saved.getValue(named ?: default).also { afterRead() }
        }

        override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
            writes += named to update
            val permission = update.permissionTier != null || update.permissionPolicy != null
            val owner = named ?: default.takeUnless { permission && ownerRequired }
                ?: throw HubFailure(HubError.Server, status = 400)
            val policy = update.permissionPolicy as PermissionPolicyWrite.Preset?
            val answer = saved.getValue(owner).let { current ->
                current.copy(
                    permissionTier = update.permissionTier ?: current.permissionTier,
                    permissionPolicy = policy?.let { projection(it.preset) } ?: current.permissionPolicy,
                    agentCardSupervision = update.agentCardSupervision ?: current.agentCardSupervision,
                )
            }
            duringWrite()
            saved[owner] = answer
            return echo(answer)
        }
    }
}

internal inline fun <reified T : Any> unexpected(): T = Proxy.newProxyInstance(
    T::class.java.classLoader, arrayOf(T::class.java),
) { _, method, _ -> error("unexpected ${method.name}") } as T

internal object NoGrants : StandingAuthorizationsSource {
    override val hubIdentity: StateFlow<String> = MutableStateFlow("hub")
    override fun pinned(): StandingAuthorizationsSource = this
    override suspend fun list() = StandingAuthorizationList(1, emptyList())
    override suspend fun revoke(id: String) = error("unexpected revoke")
}
