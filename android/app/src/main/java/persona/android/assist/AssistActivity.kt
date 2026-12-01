package persona.android.assist

import android.app.KeyguardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.view.View
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import persona.core.designsystem.AppLanguages
import persona.platform.phonetools.control.AssistOverlayHandoverBus

/**
 * Fallback entry point for launchers and OEM paths that dispatch `android.intent.action.ASSIST`
 * directly rather than binding a [android.service.voice.VoiceInteractionSession]. Renders the
 * same transparent bottom floating overlay card over the previous app.
 *
 * Security: because this Activity is exported for `ACTION_ASSIST`, caller-supplied Intent extras
 * are never trusted or converted into `<persona-context>`; only system `VoiceInteractionSession`
 * callbacks provide page context.
 *
 * Mode B remote-control handover lifecycle:
 * - While Mode B (`AssistOverlayHandoverBus.suspendedForFullscreen == true`) is active, this
 *   Activity yields to the background via [moveTaskToBack] without ending its controller or bridge,
 *   preserving conversation context and draft text.
 * - When Mode B finishes (handback / cancel / emergency stop / terminal status), the live instance
 *   is brought back to the foreground in place via `FLAG_ACTIVITY_REORDER_TO_FRONT | SINGLE_TOP`.
 *   If Android reclaimed the backgrounded Activity under memory pressure, the process-level
 *   [AssistActivityHandoverRestoreRegistry] relaunches it and restores the saved draft.
 */
class AssistActivity : ComponentActivity() {
    override fun attachBaseContext(base: Context) = super.attachBaseContext(AppLanguages.wrap(base))

    private lateinit var bridge: AssistHubBridge
    private lateinit var controller: AssistOverlayController

    private var suspendedForFullscreenHandover: Boolean = false
    private var userDismissed: Boolean = false
    private var unlockRequestInFlight: Boolean = false

    internal var moveToBackgroundAction: () -> Boolean = { moveTaskToBack(true) }
    internal var bringToForegroundAction: (Intent) -> Unit = { startActivity(it) }

    internal val isSuspendedForFullscreenHandover: Boolean
        get() = suspendedForFullscreenHandover

    internal fun overlayControllerOrNull(): AssistOverlayController? =
        if (::controller.isInitialized) controller else null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        configureOverlayWindow(window)

        bridge = AssistHubBridge(
            context = this,
            scope = lifecycleScope,
            onSnapshot = { snapshot -> controller.onHubUpdate(snapshot) },
            onModelChoice = { choice -> controller.onModelChoiceUpdated(choice) },
            onSelection = { selection -> controller.onSelectionUpdated(selection) },
        )
        controller = createOverlayController(
            uiContext = this,
            scope = lifecycleScope,
            bridge = bridge,
            launchFullApp = { targetSession ->
                val _ = runCatching { startActivity(assistMainIntent(this, targetSession)) }
            },
            dismiss = ::dismissByUser,
        )

        val locked = isDeviceLocked(this)
        if (!locked) {
            bridge.start()
        }
        controller.beginSession(supportsScreenshot = false, deviceLocked = locked)
        AssistActivityHandoverRestoreRegistry.consumePendingDraft()
            ?.takeIf { it.isNotEmpty() }
            ?.let { restoredDraft -> controller.updateDraftText(restoredDraft) }

        setContent {
            val ui by controller.state.collectAsState()
            BackHandler {
                if (ui.modelPickerOpen) {
                    controller.closeModelPicker()
                } else {
                    dismissByUser()
                }
            }
            AssistOverlayEnvironment(onOpenExternalUri = ::openExternalUri) {
                AssistOverlaySheet(
                    ui = ui,
                    onDraftChange = controller::updateDraftText,
                    onDictationHeard = controller::appendDictation,
                    onNotice = controller::showNotice,
                    onAttachScreen = controller::attachCurrentScreen,
                    onRemoveScreen = controller::removeAttachedScreen,
                    onOpenAssistantSettings = {
                        openSystemAssistSettings(this@AssistActivity)
                        dismissByUser()
                    },
                    onToggleModelPicker = controller::toggleModelPicker,
                    onCloseModelPicker = controller::closeModelPicker,
                    onRefreshModels = controller::refreshModelCatalog,
                    onSelectMainConversation = controller::selectMainConversation,
                    onSelectExistingConversation = controller::selectExistingConversation,
                    onSelectNewConversation = controller::selectNewConversation,
                    onSelectDefaultModel = controller::selectDefaultModel,
                    onSelectModel = controller::selectModel,
                    onRetryWithDefaultMain = controller::retryWithDefaultMain,
                    onUnlock = ::requestUnlock,
                    onSend = controller::send,
                    onOpenInPersona = controller::openInPersona,
                    onDismiss = ::dismissByUser,
                )
            }
        }

        // Collect on lifecycleScope (NOT repeatOnLifecycle(STARTED)) so the Activity still observes
        // Mode B exit while stopped in the background and immediately brings itself back to front.
        val _ = lifecycleScope.launch {
            AssistOverlayHandoverBus.suspendedForFullscreen.collect { suspended ->
                handleFullscreenHandoverSuspension(suspended)
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        if (!suspendedForFullscreenHandover) {
            applyAssistWindowSuspension(window, contentRootView(), suspended = false)
        }
    }

    override fun onStop() {
        super.onStop()
        if (!suspendedForFullscreenHandover && !isChangingConfigurations && !isFinishing && !unlockRequestInFlight) {
            userDismissed = true
            AssistActivityHandoverRestoreRegistry.clear()
            finish()
        }
    }

    override fun onDestroy() {
        val reclaimedWhileSuspended = suspendedForFullscreenHandover &&
            !userDismissed &&
            !isFinishing &&
            !isChangingConfigurations &&
            AssistOverlayHandoverBus.isSuspended
        if (reclaimedWhileSuspended) {
            val draft = if (::controller.isInitialized) controller.state.value.draftText else ""
            AssistActivityHandoverRestoreRegistry.armRelaunchOnResume(applicationContext, draft)
        } else {
            AssistActivityHandoverRestoreRegistry.clear()
        }
        if (::controller.isInitialized) controller.endSession()
        if (::bridge.isInitialized) bridge.stop()
        super.onDestroy()
    }

    private fun handleFullscreenHandoverSuspension(suspended: Boolean) {
        if (suspended) {
            if (suspendedForFullscreenHandover || isFinishing || isDestroyed) return
            suspendedForFullscreenHandover = true
            hideAssistKeyboard(this, contentRootView() ?: window.peekDecorView())
            applyAssistWindowSuspension(window, contentRootView(), suspended = true)
            val draft = if (::controller.isInitialized) controller.state.value.draftText else ""
            AssistActivityHandoverRestoreRegistry.recordSuspended(draft)
            val _ = runCatching { moveToBackgroundAction() }
        } else {
            if (!suspendedForFullscreenHandover) return
            suspendedForFullscreenHandover = false
            AssistActivityHandoverRestoreRegistry.clear()
            if (isFinishing || isDestroyed) return
            applyAssistWindowSuspension(window, contentRootView(), suspended = false)
            val _ = runCatching { bringToForegroundAction(assistRelaunchIntent(this)) }
        }
    }

    private fun contentRootView(): View? = findViewById(android.R.id.content)

    private fun dismissByUser() {
        userDismissed = true
        suspendedForFullscreenHandover = false
        AssistActivityHandoverRestoreRegistry.clear()
        if (::controller.isInitialized) controller.endSession()
        if (!isFinishing) {
            finish()
        }
    }

    private fun requestUnlock() {
        val km = getSystemService(KeyguardManager::class.java)
        if (km != null && (km.isKeyguardLocked || km.isDeviceLocked)) {
            unlockRequestInFlight = true
            val started = runCatching {
                km.requestDismissKeyguard(
                    this,
                    object : KeyguardManager.KeyguardDismissCallback() {
                        override fun onDismissSucceeded() {
                            unlockRequestInFlight = false
                            bridge.start()
                            controller.onDeviceUnlocked()
                        }

                        override fun onDismissCancelled() {
                            unlockRequestInFlight = false
                        }

                        override fun onDismissError() {
                            unlockRequestInFlight = false
                        }
                    },
                )
                true
            }.getOrDefault(false)
            if (started) return
            unlockRequestInFlight = false
        }
        controller.openInPersona()
    }

    private fun openExternalUri(uri: String) {
        val target = Intent(Intent.ACTION_VIEW, Uri.parse(uri)).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        val _ = runCatching { startActivity(target) }
        dismissByUser()
    }
}

internal fun assistRelaunchIntent(context: Context): Intent =
    Intent(context, AssistActivity::class.java).apply {
        action = Intent.ACTION_ASSIST
        addFlags(
            Intent.FLAG_ACTIVITY_NEW_TASK or
                Intent.FLAG_ACTIVITY_REORDER_TO_FRONT or
                Intent.FLAG_ACTIVITY_SINGLE_TOP,
        )
    }

/**
 * Process-level safety net for [AssistActivity] when Android reclaims the backgrounded Activity
 * during Mode B fullscreen handover. Preserves draft text (conversation selection is already
 * persisted by [AssistModelPreferences]) and relaunches [AssistActivity] as soon as Mode B exits.
 */
internal object AssistActivityHandoverRestoreRegistry {
    private val lock = Any()
    private val processScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    private var pendingDraftText: String? = null
    private var relaunchObserverJob: Job? = null

    fun recordSuspended(draftText: String) {
        synchronized(lock) {
            pendingDraftText = draftText
        }
    }

    fun armRelaunchOnResume(
        appContext: Context,
        draftText: String,
        launch: (Context, Intent) -> Unit = { ctx, intent -> ctx.startActivity(intent) },
    ) {
        val safeContext = appContext.applicationContext
        val launchImmediately = synchronized(lock) {
            pendingDraftText = draftText
            relaunchObserverJob?.cancel()
            relaunchObserverJob = null
            if (!AssistOverlayHandoverBus.isSuspended) {
                true
            } else {
                val job = processScope.launch {
                    val _ = AssistOverlayHandoverBus.suspendedForFullscreen.first { !it }
                    val shouldLaunch = synchronized(lock) {
                        val active = relaunchObserverJob != null
                        relaunchObserverJob = null
                        active
                    }
                    if (shouldLaunch) {
                        val _ = runCatching { launch(safeContext, assistRelaunchIntent(safeContext)) }
                    }
                }
                relaunchObserverJob = job
                false
            }
        }
        if (launchImmediately) {
            val _ = runCatching { launch(safeContext, assistRelaunchIntent(safeContext)) }
        }
    }

    fun consumePendingDraft(): String? = synchronized(lock) {
        val draft = pendingDraftText
        pendingDraftText = null
        draft
    }

    fun clear() {
        synchronized(lock) {
            pendingDraftText = null
            relaunchObserverJob?.cancel()
            relaunchObserverJob = null
        }
    }

    internal fun hasPendingRestore(): Boolean = synchronized(lock) {
        pendingDraftText != null || relaunchObserverJob != null
    }
}
