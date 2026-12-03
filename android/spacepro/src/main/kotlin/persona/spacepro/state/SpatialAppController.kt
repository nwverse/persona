package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.Request
import persona.core.contracts.CoreText
import persona.core.contracts.CoreTextFailure
import persona.core.contracts.Endpoint
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.Todo
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.UsageDay
import persona.core.demo.DemoHub
import persona.core.demo.fromAssets
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.hub.HttpAgentCreationService
import persona.core.hub.HttpAgentOperations
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMachineManagement
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HttpTasksApi
import persona.core.hub.HubChatTransport
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.HubPairingClient
import persona.core.hub.HubSessionFiles
import persona.core.hub.HubTerminalTransport
import persona.core.hub.OkHttpHubConnection
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TerminalText
import persona.spacepro.BuildConfig
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.platform.LaunchActivity
import persona.spacepro.remote.RfbProtocol
import persona.spacepro.voice.SpaceProVoiceEngine
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Single state holder coordinating Persona's native PICO Space Pro multi-window cockpit.
 * Reuses Persona's real `:core:contracts`, `:core:domain`, `:core:hub`, `:core:demo`, and `:core:terminal`.
 */
class SpatialAppController(
    private val scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private val _state = MutableStateFlow(SpatialUiState())
    val state: StateFlow<SpatialUiState> = _state.asStateFlow()

    @Volatile
    private var appContext: Context? = null

    private var activeDemoHub: DemoHub? = null
    private var activeLiveConnection: OkHttpHubConnection? = null
    private var activeChatTransport: ChatTransport? = null
    private var activeMessageTransport: MessageTransport? = null
    private var activeTerminalTransport: HubTerminalTransport? = null
    private var activeInboxTransport: HttpInboxAssistantTransport? = null
    private var activeTasksApi: HttpTasksApi? = null
    private var activeExtensionManagement: HttpExtensionManagement? = null
    private var activeMachineManagement: HttpMachineManagement? = null
    private var activeSessionFiles: HubSessionFiles? = null
    private var activeHubScope: HubScope? = null
    private var activeHubId: String? = null
    private var activeHubUrl: String? = null
    private var activeCandidates: List<String> = emptyList()
    private var activeToken: String? = null
    private var activeFingerprint: String? = null
    private var activeSystemOrigins: Set<String> = emptySet()
    private var hubJob: Job? = null
    private var hubCoroutineScope: CoroutineScope? = null
    private var pairingJob: Job? = null
    private var localProbeJob: Job? = null
    private var paritySyncJob: Job? = null
    private var eventCollectorJob: Job? = null
    private var noticeCollectorJob: Job? = null
    private var connectionStateJob: Job? = null
    private var routeStateJob: Job? = null
    private val terminalGridsLock = Any()
    private val hubStorageLock = Any()
    // Monotonic hub-lifecycle generation guarded by hubStorageLock (lock order: hubStorageLock -> terminalGridsLock).
    private var lifecycleGen: Long = 0L
    private val terminalGrids = mutableMapOf<SessionKey, ScrollbackGrid>()
    private val subscribedSessions = mutableSetOf<SessionKey>()
    private val activeTerminalSessions = mutableSetOf<SessionKey>()
    private val detachedAgentWindows = mutableSetOf<SessionKey>()
    private val retryOpIds = mutableMapOf<SessionKey, Pair<String, String>>()

    private val localProbeHttp: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(2_500, TimeUnit.MILLISECONDS)
            .readTimeout(2_500, TimeUnit.MILLISECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private val voiceEngine: SpaceProVoiceEngine by lazy {
        SpaceProVoiceEngine(
            scope = scope,
            onStateChanged = { nextVoice ->
                _state.update { current ->
                    current.copy(
                        voiceState = nextVoice,
                        voiceListening = nextVoice.isListening,
                    )
                }
            },
            onAutoSendTranscript = { transcript ->
                dispatchVoicePrompt(transcript)
            },
        )
    }

    fun bootstrap(context: Context) {
        val app = context.applicationContext
        appContext = app
        val savedLang = SpatialLocale.loadSavedSelection(app)
        _state.update { it.copy(selectedLanguageTag = savedLang) }
        val restored = restoreSavedHubIfPresent(app)
        if (!restored) {
            probeLocalMacHub()
        }
    }

    fun selectPrimaryDestination(destination: PrimaryDestination) {
        _state.update {
            it.copy(
                primaryDestination = destination,
                settingsOpen = false,
                activeWebDestination = null,
            )
        }
    }

    fun openHubWebDestination(destination: HubWebDestination?) {
        _state.update {
            it.copy(
                activeWebDestination = destination,
                settingsOpen = false,
            )
        }
    }

    fun buildAuthenticatedWebUrl(path: String): String? {
        val access = _state.value.hubWebAccess ?: return null
        return Companion.buildAuthenticatedWebUrl(access, path)
    }

    fun openSettings(section: SettingsSection = SettingsSection.Connection) {
        _state.update { it.copy(settingsOpen = true, settingsSection = section, activeWebDestination = null) }
    }

    fun closeSettings() {
        _state.update { it.copy(settingsOpen = false) }
    }

    /**
     * Dismisses the topmost spatial modal/detail layer (Subwindow -> Settings -> Secondary WebView) for
     * 6DoF controller Back / Y / B interception without terminating the main cockpit window.
     */
    fun handleBackNavigation(): Boolean {
        val current = _state.value
        if (current.subwindowMode != SubwindowMode.None) {
            closeSubwindow()
            return true
        }
        if (current.settingsOpen) {
            closeSettings()
            return true
        }
        if (current.activeWebDestination != null) {
            openHubWebDestination(null)
            return true
        }
        return false
    }

    fun selectSettingsSection(section: SettingsSection) {
        _state.update { it.copy(settingsSection = section) }
    }

    fun openManualPairingSettings() {
        _state.update { it.copy(settingsOpen = true, settingsSection = SettingsSection.Connection, activeWebDestination = null) }
    }

    fun updatePairingLinkInput(value: String) {
        _state.update { it.copy(pairingLinkInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun updatePairingTokenInput(value: String) {
        _state.update { it.copy(pairingTokenInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun setLanguageSelection(context: Context, tag: String) {
        SpatialLocale.saveSelection(context, tag)
        _state.update { it.copy(selectedLanguageTag = tag) }
        if (_state.value.workspaceMode == WorkspaceMode.Demo) {
            enterDemo(SpatialLocale.wrapContext(context, tag))
        }
    }

    fun dismissBannerNotice() {
        _state.update { it.copy(bannerNotice = null) }
    }

    /**
     * Probes `http://127.0.0.1:18660/api/v1/health` on cold start (or manual retry) when unpaired so Space Pro
     * surfaces a calm 1-tap "Local Mac Hub Detected" state instead of an empty form.
     */
    fun probeLocalMacHub(endpoint: String = DEFAULT_LOCAL_HUB_URL) {
        val normalized = PairingInputParser.normalizeUrl(endpoint)
            ?.takeIf(PairingInputParser::isLoopbackUrl)
            ?: return
        val expectedGen = synchronized(hubStorageLock) {
            if (_state.value.workspaceMode is WorkspaceMode.Live) return
            localProbeJob?.cancel()
            lifecycleGen
        }
        _state.update { current ->
            current.copy(
                localHubProbe = current.localHubProbe.copy(
                    probing = true,
                    endpoint = normalized,
                    lastError = null,
                ),
            )
        }
        val launched = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val req = Request.Builder().url("$normalized/api/v1/health").get().build()
                localProbeHttp.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        throw IllegalStateException("http_${resp.code}")
                    }
                    val bodyText = resp.body?.string().orEmpty()
                    parseLocalHealthPayload(normalized, bodyText)
                }
            }
            synchronized(hubStorageLock) {
                if (!isActive || lifecycleGen != expectedGen) return@launch
                if (_state.value.workspaceMode is WorkspaceMode.Live) return@launch
                val nextProbe = result.getOrElse { err ->
                    LocalHubProbeState(
                        probing = false,
                        detected = false,
                        endpoint = normalized,
                        lastError = formatUserFacingError(err, _state.value.selectedLanguageTag),
                    )
                }
                _state.update { it.copy(localHubProbe = nextProbe) }
            }
        }
        synchronized(hubStorageLock) {
            if (lifecycleGen == expectedGen) {
                localProbeJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    /**
     * 1-tap action from the "Local Mac Hub Detected" card:
     * - If a durable token is already stored, restores and connects immediately.
     * - If the user already entered a pairing link or token, connects immediately against the local Mac Hub.
     * - Otherwise opens Connection settings pre-filled with `http://127.0.0.1:18660` and refreshes the health probe.
     */
    fun connectDetectedLocalHub(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (restoreSavedHubIfPresent(app)) {
            _state.update { it.copy(settingsOpen = false, activeWebDestination = null) }
            return
        }
        val current = _state.value
        val link = current.pairingLinkInput.trim()
        val token = current.pairingTokenInput.trim()
        val probeEndpoint = current.localHubProbe.endpoint.ifBlank { DEFAULT_LOCAL_HUB_URL }
        if (link.isNotEmpty() && PairingInputParser.parse(link, token) != null) {
            pairFromInputs(app, link, token)
            return
        }
        if (token.isNotEmpty()) {
            pairFromInputs(app, probeEndpoint, token)
            return
        }
        _state.update {
            it.copy(
                pairingLinkInput = it.pairingLinkInput.ifBlank { probeEndpoint },
                settingsOpen = true,
                settingsSection = SettingsSection.Connection,
                activeWebDestination = null,
            )
        }
        probeLocalMacHub(probeEndpoint)
    }

    /**
     * Zero-friction silent auto-pair invoked from `LaunchActivity` when launched with a local loopback
     * `persona://pair?...` URI (`127.0.0.1:18660` / `18662`, or custom loopback port with explicit ADB extra).
     * Never writes the secret token into UI text inputs and refuses silent replacement for non-loopback hosts.
     */
    fun autoPairFromIntent(context: Context, rawUri: String, explicitAutoPair: Boolean = false) {
        val app = context.applicationContext
        appContext = app
        val parsed = PairingInputParser.parse(rawUri)
        if (parsed == null) {
            _state.update {
                it.copy(
                    autoPairingInProgress = false,
                    pairingStatus = PairingStatus.Failed("invalid_input"),
                )
            }
            return
        }
        if (!PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = explicitAutoPair)) {
            onQrPairingScanned(app, rawUri)
            return
        }
        pairWithParsed(context = app, parsed = parsed, isAutoPair = true)
    }

    /**
     * Starts OPAQUE browser-assisted RFC 7636 PKCE password login for a remote HTTPS Persona Hub.
     * Callback `persona://password-login?state=...&code=...` completes inside [LaunchActivity].
     */
    fun startPasswordLogin(context: Context, hubAddress: String) {
        val app = context.applicationContext
        appContext = app
        if (SpaceProPasswordLogin.normalizeHttpsHubAddress(hubAddress) == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_https_address")) }
            return
        }
        val job = synchronized(hubStorageLock) {
            pairingJob?.cancel()
            val expectedGen = lifecycleGen
            val launched = scope.launch(start = CoroutineStart.LAZY) {
                val thisJob = coroutineContext[Job]
                synchronized(hubStorageLock) {
                    if (!isActive || pairingJob !== thisJob || lifecycleGen != expectedGen) return@launch
                    _state.update {
                        it.copy(
                            passwordLoginInProgress = true,
                            pairingStatus = PairingStatus.Connecting("password_login"),
                            pendingPairLinkConfirmation = null,
                        )
                    }
                }
                try {
                    val parsed = SpaceProPasswordLogin.login(app, hubAddress)
                    val stillOwner = synchronized(hubStorageLock) {
                        isActive && pairingJob === thisJob && lifecycleGen == expectedGen
                    }
                    if (!stillOwner) return@launch
                    completePairingWithParsed(
                        context = app,
                        parsed = parsed,
                        thisJob = thisJob,
                        expectedGen = expectedGen,
                        isAutoPair = false,
                    )
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    synchronized(hubStorageLock) {
                        if (isActive && pairingJob === thisJob && lifecycleGen == expectedGen) {
                            _state.update {
                                it.copy(
                                    passwordLoginInProgress = false,
                                    pairingStatus = PairingStatus.Failed(
                                        formatPairingFailure(error, it.selectedLanguageTag),
                                    ),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (pairingJob === thisJob) {
                            pairingJob = null
                        }
                        _state.update { it.copy(passwordLoginInProgress = false) }
                    }
                }
            }
            pairingJob = launched
            launched
        }
        job.start()
    }

    fun selectAssistantSession(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            val previous = _state.value.selectedAssistantSessionKey
            _state.update {
                it.copy(
                    selectedAssistantSessionKey = sessionKey,
                    settingsOpen = false,
                    activeWebDestination = null,
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = if (previous != null && previous != sessionKey) listOf(previous) else emptyList(),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
    }

    fun selectMachineFilter(machineId: String?) {
        _state.update { it.copy(selectedMachineFilterId = machineId) }
    }

    fun selectAgentFilter(filter: AgentQuickFilter) {
        _state.update { it.copy(agentFilter = filter) }
    }

    fun updateDraft(sessionKey: SessionKey, draft: String) {
        _state.update { current ->
            current.copy(drafts = current.drafts + (sessionKey to draft))
        }
    }

    fun toggleToolGroupExpanded(groupId: String) {
        _state.update { current ->
            val updated = if (groupId in current.expandedToolGroups) {
                current.expandedToolGroups - groupId
            } else {
                current.expandedToolGroups + groupId
            }
            current.copy(expandedToolGroups = updated)
        }
    }

    fun markPlanReviewed(interactionId: String) {
        _state.update { it.copy(reviewedPlanIds = it.reviewedPlanIds + interactionId) }
    }

    private fun subwindowSessionKey(state: SpatialUiState): SessionKey? = when (val mode = state.subwindowMode) {
        is SubwindowMode.AgentInspector -> mode.sessionKey
        is SubwindowMode.NeedsYouReviewer -> mode.interactionId?.let { id ->
            state.pendingInteractions.firstOrNull { it.id == id }?.sessionKey
        }
        SubwindowMode.None, SubwindowMode.PicoHooks -> null
    }

    fun openAgentInSubwindow(sessionKey: SessionKey, tab: SubwindowTab = SubwindowTab.Terminal) {
        val delta = synchronized(hubStorageLock) {
            val previous = subwindowSessionKey(_state.value)
            _state.update {
                it.copy(
                    selectedAgentSessionKey = sessionKey,
                    subwindowMode = SubwindowMode.AgentInspector(sessionKey, tab),
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = if (previous != null && previous != sessionKey) listOf(previous) else emptyList(),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
    }

    fun switchSubwindowTab(tab: SubwindowTab) {
        _state.update { current ->
            val mode = current.subwindowMode as? SubwindowMode.AgentInspector ?: return@update current
            current.copy(subwindowMode = mode.copy(tab = tab))
        }
    }

    fun closeSubwindow() {
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            _state.update { it.copy(subwindowMode = SubwindowMode.None) }
            buildCleanupDeltaLocked(listOfNotNull(closingKey))
        }
        dispatchWireDelta(delta)
    }

    fun openPicoHooksSubwindow() {
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            _state.update { it.copy(subwindowMode = SubwindowMode.PicoHooks) }
            buildCleanupDeltaLocked(listOfNotNull(closingKey))
        }
        dispatchWireDelta(delta)
    }

    /** Matches visionOS Needs You behavior: jumps to oldest pending interaction, or cycles to the next one. */
    fun reviewNextNeedsYou() {
        var nextKeyToLoad: SessionKey? = null
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            val pending = _state.value.actionableInteractions
            if (pending.isEmpty()) {
                _state.update { it.copy(subwindowMode = SubwindowMode.NeedsYouReviewer(null)) }
                buildCleanupDeltaLocked(listOfNotNull(closingKey))
            } else {
                val currentId = (_state.value.subwindowMode as? SubwindowMode.NeedsYouReviewer)?.interactionId
                val currentIdx = pending.indexOfFirst { it.id == currentId }
                val next = if (currentIdx >= 0 && pending.size > 1) {
                    pending[(currentIdx + 1) % pending.size]
                } else {
                    pending.first()
                }
                _state.update {
                    it.copy(
                        selectedAgentSessionKey = next.sessionKey,
                        subwindowMode = SubwindowMode.NeedsYouReviewer(next.id),
                    )
                }
                nextKeyToLoad = next.sessionKey
                // buildCleanupDeltaLocked drops unused terminal streams even when closingKey == next.sessionKey.
                buildCleanupDeltaLocked(
                    candidateKeys = listOfNotNull(closingKey),
                    subscribeKey = next.sessionKey,
                )
            }
        }
        dispatchWireDelta(delta)
        nextKeyToLoad?.let(::loadSessionItems)
    }

    fun popOutAgentWindow(context: Context, sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            _state.update {
                it.copy(
                    selectedAgentSessionKey = sessionKey,
                    poppedAgentWindowKey = sessionKey,
                )
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
        PicoOsHooks.openDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
    }

    fun attachDetachedAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                detachedAgentWindows += sessionKey
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
    }

    fun detachAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                detachedAgentWindows -= sessionKey
            }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
    }

    fun openRemoteScreenWindow(context: Context, machine: Machine) {
        synchronized(hubStorageLock) {
            val currentState = _state.value
            val isDemo = currentState.workspaceMode == WorkspaceMode.Demo
            val existing = currentState.remoteScreenTargets[machine.id]
            val webAccess = resolveHubWebAccessLocked()
            val liveUrl = webAccess?.hubUrl ?: activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl
            val isSystemTrusted = webAccess?.systemTrusted ?: (
                activeFingerprint == null ||
                    (liveUrl?.let(RfbProtocol::originKey)?.let { it in activeSystemOrigins } == true)
                )
            val target = RemoteScreenTarget(
                machineId = machine.id,
                machineName = machine.displayName,
                hubUrl = liveUrl,
                bearerToken = activeToken,
                hubFingerprint = webAccess?.hubFingerprint ?: activeFingerprint,
                systemTrusted = isSystemTrusted,
                demoMode = isDemo,
                viewOnly = existing?.viewOnly ?: true,
            )
            _state.update { current ->
                current.copy(
                    remoteScreenTargets = current.remoteScreenTargets + (machine.id to target),
                    activeRemoteScreenMachineId = machine.id,
                )
            }
        }
        PicoOsHooks.openDetachedRemoteScreenWindow(context, machine.id)
    }

    fun toggleRemoteScreenViewOnly(machineId: String? = null) {
        _state.update { current ->
            val target = machineId?.let { current.remoteScreenTargets[it] }
                ?: current.remoteScreenTarget
                ?: return@update current
            val updated = target.copy(viewOnly = !target.viewOnly)
            current.copy(remoteScreenTargets = current.remoteScreenTargets + (target.machineId to updated))
        }
    }

    // ---- Real AudioRecord + SpeechRecognizer Voice Orb Controls ----

    fun startVoiceListening(context: Context) {
        val app = context.applicationContext
        appContext = app
        voiceEngine.start(app, _state.value.selectedLanguageTag)
    }

    fun stopVoiceListening(autoSend: Boolean = false) {
        voiceEngine.stop(autoSend = autoSend)
    }

    fun toggleVoiceListening(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (_state.value.voiceState.isListening || _state.value.voiceState.status == VoiceCaptureStatus.Processing) {
            voiceEngine.stop(autoSend = false)
        } else {
            voiceEngine.start(app, _state.value.selectedLanguageTag)
        }
    }

    /** Zero-arg compatibility overload delegating to the real AudioRecord engine when bootstrapped. */
    fun toggleVoiceListening() {
        val ctx = appContext
        if (ctx != null) {
            toggleVoiceListening(ctx)
        } else {
            _state.update { current ->
                current.copy(
                    voiceListening = false,
                    voiceState = current.voiceState.copy(
                        status = VoiceCaptureStatus.PermissionRequired,
                        isListening = false,
                        permissionRequired = true,
                        errorMessage = "record_audio_permission_required",
                    ),
                )
            }
        }
    }

    fun cancelVoiceListening() {
        voiceEngine.cancel()
    }

    fun clearVoiceTranscript() {
        voiceEngine.clearTranscript()
    }

    fun requestRecordAudioPermission(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (voiceEngine.hasRecordAudioPermission(app)) {
            voiceEngine.onPermissionResult(app, true, _state.value.selectedLanguageTag)
            return
        }
        LaunchActivity.requestRecordAudioPermission(app)
    }

    fun onRecordAudioPermissionResult(context: Context, granted: Boolean) {
        val app = context.applicationContext
        appContext = app
        voiceEngine.onPermissionResult(app, granted, _state.value.selectedLanguageTag)
    }

    fun sendVoiceTranscript() {
        val transcript = _state.value.voiceState.activeTranscript.trim()
        voiceEngine.cancel()
        if (transcript.isEmpty()) return
        voiceEngine.clearTranscript()
        dispatchVoicePrompt(transcript)
    }

    fun interruptVoiceOrAssistant() {
        voiceEngine.cancel()
        val assistantKey = _state.value.activeAssistantSession?.key ?: return
        interruptSession(assistantKey)
    }

    fun dispatchVoicePrompt(prompt: String) {
        val text = prompt.trim()
        if (text.isEmpty()) return
        val target = _state.value.activeAssistantSession?.key ?: return
        _state.update {
            it.copy(
                voiceListening = false,
                primaryDestination = PrimaryDestination.Assistant,
                activeWebDestination = null,
            )
        }
        sendMessage(target, text)
    }

    // ---- Agent Interrupt & Live Hub Parity Actions ----

    /**
     * 1-pinch Zero-Dead-Agent starter: spawns a live Claude Code / Codex / Antigravity (`agy`) session on the
     * selected or first online Mac via `POST /api/v1/sessions` and opens it in the Agent subwindow.
     */
    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val targetMachineId: String?
        val existingCwd: String?
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            connection = activeLiveConnection
            hubId = activeHubId
            token = activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrl
            activeScope = hubCoroutineScope ?: scope
            val current = _state.value
            targetMachineId = machineId?.takeIf(String::isNotBlank)
                ?: current.selectedMachineFilterId
                ?: current.machines.firstOrNull { it.online }?.id
                ?: current.machines.firstOrNull()?.id
            existingCwd = cwd?.takeIf(String::isNotBlank)
                ?: current.agentSessions
                    .firstOrNull { it.machineId == targetMachineId && it.cwd.isNotBlank() }
                    ?.cwd
        }
        if (connection == null || hubId == null || token == null || baseUrl == null || targetMachineId == null) {
            val existingDemo = _state.value.agentSessions.firstOrNull()?.key
            if (existingDemo != null) {
                openAgentInSubwindow(existingDemo, SubwindowTab.Chat)
            }
            return
        }

        val normalizedAgent = normalizeQuickAgentId(agent)
        _state.update { it.copy(startingQuickAgent = true) }

        activeScope.launch(Dispatchers.IO) {
            try {
                val creator = HttpAgentCreationService(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                val availableLaunchers = runCatching { creator.launchers(targetMachineId) }.getOrDefault(emptyList())
                val matchedLauncher = availableLaunchers.firstOrNull { launcher ->
                    launcher.name.equals(normalizedAgent, ignoreCase = true) ||
                        launcher.agentType.equals(normalizedAgent, ignoreCase = true)
                }?.name ?: normalizedAgent

                val targetCwd = existingCwd ?: runCatching {
                    val dirs = creator.directories(targetMachineId, "")
                    dirs.recent.firstOrNull { it.path.isNotBlank() }?.path
                        ?: dirs.entries.firstOrNull { it.isGit && it.path.isNotBlank() }?.path
                        ?: dirs.path.takeIf(String::isNotBlank)
                }.getOrNull() ?: "~"

                val result = creator.start(
                    request = AgentStartRequest(
                        machineId = targetMachineId,
                        cwd = targetCwd,
                        launcher = matchedLauncher,
                        agentType = normalizedAgent,
                        async = true,
                    ),
                    operationId = UUID.randomUUID().toString(),
                )
                var createdKey: SessionKey? = null
                synchronized(hubStorageLock) {
                    if (!isCurrentLiveConnection(hubGen, connection)) return@launch
                    when (result) {
                        is AgentStartResult.Created -> {
                            val session = if (result.session.machineId.isBlank()) {
                                result.session.copy(machineId = targetMachineId)
                            } else {
                                result.session
                            }
                            createdKey = session.key
                            _state.update { current ->
                                val others = current.sessions.filterNot { it.key == session.key }
                                current.copy(
                                    sessions = listOf(session) + others,
                                    primaryDestination = PrimaryDestination.Agents,
                                    selectedAgentSessionKey = session.key,
                                    startingQuickAgent = false,
                                )
                            }
                        }
                        is AgentStartResult.Rejected -> {
                            _state.update {
                                it.copy(
                                    startingQuickAgent = false,
                                    bannerNotice = formatCoreText(result.message, it.selectedLanguageTag),
                                )
                            }
                        }
                        AgentStartResult.Pending, AgentStartResult.Unknown -> {
                            _state.update { it.copy(startingQuickAgent = false) }
                        }
                    }
                }
                createdKey?.let { key ->
                    openAgentInSubwindow(key, SubwindowTab.Chat)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(hubStorageLock) {
                    if (isCurrentLiveConnection(hubGen, connection)) {
                        _state.update {
                            it.copy(
                                startingQuickAgent = false,
                                bannerNotice = formatUserFacingError(err, it.selectedLanguageTag),
                            )
                        }
                    }
                }
            }
        }
    }

    fun interruptSession(sessionKey: SessionKey) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val isDemo: Boolean
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            connection = activeLiveConnection
            hubId = activeHubId
            token = activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrl
            activeScope = hubCoroutineScope ?: scope
            isDemo = activeDemoHub != null
        }
        if (connection != null && hubId != null && token != null && baseUrl != null) {
            activeScope.launch(Dispatchers.IO) {
                val ops = HttpAgentOperations(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                runCatching { ops.interruptSession(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (isCurrentLiveConnection(hubGen, connection)) {
                            _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                        }
                    }
                }
            }
            return
        }
        if (isDemo) {
            sendTerminalKeys(sessionKey, listOf("ctrl+c"), "")
        }
    }

    fun refreshHubParity() {
        val hubGen: Long
        val connection: OkHttpHubConnection
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            connection = activeLiveConnection ?: return
            hubGen = lifecycleGen
            activeScope = hubCoroutineScope ?: scope
        }
        refreshHubParityFor(hubGen, connection, activeScope)
    }

    fun markInboxDone(itemId: String, done: Boolean = true) {
        if (itemId.isBlank()) return
        val hubGen: Long
        val connection: OkHttpHubConnection
        val inbox: HttpInboxAssistantTransport
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            connection = activeLiveConnection ?: return
            inbox = activeInboxTransport ?: return
            hubGen = lifecycleGen
            activeScope = hubCoroutineScope ?: scope
        }
        _state.update { current ->
            current.copy(
                hubParity = current.hubParity.copy(
                    inboxItems = current.hubParity.inboxItems.map { item ->
                        if (item.id == itemId) item.copy(done = done, unread = if (done) false else item.unread) else item
                    },
                ),
            )
        }
        activeScope.launch(Dispatchers.IO) {
            runCatching { inbox.setDone(itemId, done) }.onFailure { err ->
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (isCurrentLiveConnection(hubGen, connection)) {
                        _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                    }
                }
                refreshHubParity()
            }
        }
    }

    fun toggleTodoDone(todoId: String, done: Boolean) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val connection: OkHttpHubConnection
        val tasks: HttpTasksApi
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            connection = activeLiveConnection ?: return
            tasks = activeTasksApi ?: return
            hubGen = lifecycleGen
            activeScope = hubCoroutineScope ?: scope
        }
        activeScope.launch(Dispatchers.IO) {
            runCatching { tasks.patchTodo(todoId, title = null, notes = null, done = done) }
                .onSuccess { updated ->
                    synchronized(hubStorageLock) {
                        if (!isCurrentLiveConnection(hubGen, connection)) return@onSuccess
                        _state.update { current ->
                            current.copy(
                                hubParity = current.hubParity.copy(
                                    todos = current.hubParity.todos.map { t -> if (t.id == updated.id) updated else t },
                                ),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (isCurrentLiveConnection(hubGen, connection)) {
                            _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                        }
                    }
                }
        }
    }

    fun createTodo(title: String, notes: String = "") {
        val cleanTitle = title.trim()
        if (cleanTitle.isEmpty()) return
        val hubGen: Long
        val connection: OkHttpHubConnection
        val tasks: HttpTasksApi
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            connection = activeLiveConnection ?: return
            tasks = activeTasksApi ?: return
            hubGen = lifecycleGen
            activeScope = hubCoroutineScope ?: scope
        }
        activeScope.launch(Dispatchers.IO) {
            runCatching { tasks.createTodo(cleanTitle, notes.trim(), due = null) }
                .onSuccess { created ->
                    synchronized(hubStorageLock) {
                        if (!isCurrentLiveConnection(hubGen, connection)) return@onSuccess
                        _state.update { current ->
                            val deduped = current.hubParity.todos.filterNot { it.id == created.id }
                            current.copy(hubParity = current.hubParity.copy(todos = listOf(created) + deduped))
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (isCurrentLiveConnection(hubGen, connection)) {
                            _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                        }
                    }
                }
        }
    }

    fun loadRemoteDirectory(machineId: String, cwd: String = "~", path: String = "") {
        if (machineId.isBlank()) return
        val hubGen: Long
        val connection: OkHttpHubConnection
        val filesApi: HubSessionFiles
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            connection = activeLiveConnection ?: return
            filesApi = activeSessionFiles ?: return
            hubGen = lifecycleGen
            activeScope = hubCoroutineScope ?: scope
        }
        _state.update { current ->
            current.copy(
                remoteFiles = current.remoteFiles.copy(
                    machineId = machineId,
                    cwd = cwd,
                    path = path,
                    loading = true,
                    error = null,
                ),
            )
        }
        activeScope.launch(Dispatchers.IO) {
            val result = runCatching { filesApi.directory(machineId, cwd, path) }
            synchronized(hubStorageLock) {
                if (!isCurrentLiveConnection(hubGen, connection)) return@launch
                _state.update { current ->
                    result.fold(
                        onSuccess = { dir ->
                            current.copy(
                                remoteFiles = RemoteFileBrowserState(
                                    machineId = machineId,
                                    cwd = cwd,
                                    path = path,
                                    entries = dir.entries,
                                    loading = false,
                                    error = null,
                                ),
                            )
                        },
                        onFailure = { err ->
                            current.copy(
                                remoteFiles = current.remoteFiles.copy(
                                    loading = false,
                                    error = formatUserFacingError(err, current.selectedLanguageTag),
                                ),
                            )
                        },
                    )
                }
            }
        }
    }

    // ---- Demo & Pairing Lifecycle ----

    fun enterDemo(context: Context) {
        val app = context.applicationContext
        appContext = app
        val demoGen: Long
        val childScope: CoroutineScope
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>
        synchronized(hubStorageLock) {
            previousResources = teardownActiveHubLocked(cancelPairing = true)
            demoGen = lifecycleGen
            childScope = createHubCoroutineScopeLocked()
        }
        previousResources.first?.close()
        previousResources.second?.close()
        val localizedContext = SpatialLocale.wrapContext(context)
        childScope.launch {
            val demo = DemoHub.fromAssets(localizedContext, childScope)
            val attached = synchronized(hubStorageLock) {
                if (lifecycleGen != demoGen) {
                    false
                } else {
                    activeDemoHub = demo
                    activeChatTransport = demo
                    activeMessageTransport = demo
                    activeHubScope = demo.hubScope
                    activeHubId = null
                    activeHubUrl = null
                    activeCandidates = emptyList()
                    activeToken = null
                    activeFingerprint = null
                    activeSystemOrigins = emptySet()
                    true
                }
            }
            if (!attached) {
                demo.close()
                return@launch
            }

            val assistantInfo = runCatching { demo.assistant() }.getOrNull()
            val mainId = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
            val machines = runCatching { demo.machines() }.getOrDefault(emptyList())
            val sessions = runCatching { demo.sessions() }.getOrDefault(emptyList())
            val interactions = runCatching { demo.interactions() }.getOrDefault(emptyList())
            val initialAssistant = sessions.firstOrNull { it.assistant && it.sessionId == mainId }
                ?: sessions.firstOrNull { it.assistant }
            val initialAgent = sessions.firstOrNull { !it.assistant }
            val initialScreen = machines.firstOrNull()?.let { m ->
                RemoteScreenTarget(
                    machineId = m.id,
                    machineName = m.displayName,
                    demoMode = true,
                    viewOnly = true,
                )
            }

            synchronized(hubStorageLock) {
                if (lifecycleGen != demoGen || activeDemoHub !== demo) return@launch
                _state.update { current ->
                    SpatialUiState(
                        workspaceMode = WorkspaceMode.Demo,
                        primaryDestination = current.primaryDestination,
                        selectedLanguageTag = current.selectedLanguageTag,
                        machines = machines,
                        sessions = sessions,
                        mainAssistantSessionId = mainId,
                        selectedAssistantSessionKey = initialAssistant?.key,
                        selectedAgentSessionKey = initialAgent?.key,
                        pendingInteractions = interactions,
                        remoteScreenTargets = initialScreen?.let { mapOf(it.machineId to it) }.orEmpty(),
                        activeRemoteScreenMachineId = initialScreen?.machineId,
                    )
                }
                attachHubCollectorsLocked(
                    connection = demo,
                    hubGen = demoGen,
                    activeScope = childScope,
                    chatTransport = demo,
                    hubScope = demo.hubScope,
                )
                noticeCollectorJob?.cancel()
                noticeCollectorJob = childScope.launch {
                    demo.notices.collect { note ->
                        synchronized(hubStorageLock) {
                            if (lifecycleGen != demoGen || activeDemoHub !== demo) return@collect
                            _state.update { it.copy(bannerNotice = note) }
                        }
                    }
                }
            }

            initialAssistant?.key?.let { key ->
                loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
            }
            initialAgent?.key?.let { key ->
                loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
                ensureTerminalPreview(key)
            }

            if (isCurrentHubGen(demoGen)) {
                demo.reconnect()
            }
        }
    }

    fun exitDemo() {
        val previousResources = synchronized(hubStorageLock) {
            val resources = teardownActiveHubLocked(cancelPairing = true)
            _state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        previousResources.first?.close()
        previousResources.second?.close()
        probeLocalMacHub()
    }

    fun onQrPairingScanned(context: Context, scannedText: String, confirmedReplace: Boolean = false) {
        val app = context.applicationContext
        appContext = app
        val parsed = PairingInputParser.parse(scannedText)
        if (!confirmedReplace && parsed != null && PairingInputParser.isLoopbackPairing(parsed)) {
            autoPairFromIntent(app, scannedText)
            return
        }
        val hasExistingHub = synchronized(hubStorageLock) {
            _state.value.workspaceMode is WorkspaceMode.Live ||
                SecureHubStore.hasStoredHub(app) ||
                SecureHubStore.load(app) != null
        }
        if (!confirmedReplace && hasExistingHub) {
            _state.update {
                it.copy(
                    pairingLinkInput = scannedText,
                    pendingPairLinkConfirmation = scannedText,
                    settingsOpen = true,
                    settingsSection = SettingsSection.Connection,
                    pairingStatus = PairingStatus.Idle,
                )
            }
            return
        }
        _state.update { it.copy(pairingLinkInput = scannedText, pendingPairLinkConfirmation = null) }
        pairFromInputs(app, scannedText, "")
    }

    fun confirmPendingPairLink(context: Context) {
        val link = _state.value.pendingPairLinkConfirmation ?: return
        onQrPairingScanned(context, link, confirmedReplace = true)
    }

    fun dismissPendingPairLink() {
        _state.update { it.copy(pendingPairLinkConfirmation = null) }
    }

    fun pairFromInputs(
        context: Context,
        rawLink: String = _state.value.pairingLinkInput,
        manualToken: String = _state.value.pairingTokenInput,
    ) {
        val app = context.applicationContext
        appContext = app
        val parsed = PairingInputParser.parse(rawLink, manualToken)
        if (parsed == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
    }

    private fun pairWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        isAutoPair: Boolean,
    ) {
        val job = synchronized(hubStorageLock) {
            pairingJob?.cancel()
            val expectedGen = lifecycleGen
            val launched = scope.launch(start = CoroutineStart.LAZY) {
                val thisJob = coroutineContext[Job]
                synchronized(hubStorageLock) {
                    if (!isActive || pairingJob !== thisJob || lifecycleGen != expectedGen) return@launch
                    _state.update {
                        it.copy(
                            autoPairingInProgress = isAutoPair,
                            settingsOpen = if (isAutoPair) false else it.settingsOpen,
                            activeWebDestination = if (isAutoPair) null else it.activeWebDestination,
                            pairingStatus = PairingStatus.Connecting(if (isAutoPair) "auto_pair" else "probe"),
                            pendingPairLinkConfirmation = null,
                        )
                    }
                }
                try {
                    completePairingWithParsed(
                        context = context,
                        parsed = parsed,
                        thisJob = thisJob,
                        expectedGen = expectedGen,
                        isAutoPair = isAutoPair,
                    )
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    synchronized(hubStorageLock) {
                        if (isActive && pairingJob === thisJob && lifecycleGen == expectedGen) {
                            _state.update {
                                it.copy(
                                    autoPairingInProgress = false,
                                    pairingStatus = PairingStatus.Failed(
                                        formatPairingFailure(error, it.selectedLanguageTag),
                                    ),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (pairingJob === thisJob) {
                            pairingJob = null
                        }
                        if (isAutoPair) {
                            _state.update { it.copy(autoPairingInProgress = false) }
                        }
                    }
                }
            }
            pairingJob = launched
            launched
        }
        job.start()
    }

    private suspend fun completePairingWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        thisJob: Job?,
        expectedGen: Long,
        isAutoPair: Boolean,
    ) {
        val addresses = listOf(parsed.url) + parsed.alternates
        val isLoopbackInitiated = PairingInputParser.isLoopbackPairing(parsed)
        var client: HubPairingClient? = null
        try {
            client = HubPairingClient(
                expectedHubId = parsed.hubId,
                fingerprint = parsed.fingerprint,
                addresses = addresses,
                version = BuildConfig.VERSION_NAME,
                systemOrigins = parsed.systemOrigins,
            )
            val paired = client.pair(
                token = parsed.token,
                deviceName = "PICO Space Pro",
                deviceId = parsed.deviceId,
            ) { progress ->
                synchronized(hubStorageLock) {
                    if (pairingJob === thisJob && lifecycleGen == expectedGen) {
                        _state.update { it.copy(pairingStatus = PairingStatus.Connecting(progress.stage.name)) }
                    }
                }
            }
            // Atomically verify cancellation/lifecycle fence, validate/persist endpoints, and activate the live hub.
            val activation = synchronized(hubStorageLock) {
                if (pairingJob !== thisJob || lifecycleGen != expectedGen) {
                    return
                }
                val rawAllowed = filterAllowedHubUrls(paired.address, paired.candidates)
                val allowedUrls = if (isLoopbackInitiated) {
                    prioritizeLoopbackUrls(rawAllowed + addresses.mapNotNull(PairingInputParser::normalizeUrl))
                } else {
                    rawAllowed
                }
                if (allowedUrls.isEmpty()) {
                    _state.update {
                        it.copy(
                            autoPairingInProgress = false,
                            pairingStatus = PairingStatus.Failed("invalid_hub_endpoint"),
                        )
                    }
                    return
                }
                val primaryAddress = allowedUrls.first()
                val filteredCandidates = allowedUrls.drop(1)
                val persisted = persistPairedHub(
                    context = context,
                    hubId = paired.hubId,
                    address = primaryAddress,
                    token = paired.token,
                    fingerprint = paired.fingerprint,
                    deviceId = paired.deviceId,
                    candidates = filteredCandidates,
                    systemOrigins = paired.systemOrigins,
                )
                if (!persisted) {
                    _state.update {
                        it.copy(
                            autoPairingInProgress = false,
                            pairingStatus = PairingStatus.Failed("secure_storage_unavailable"),
                        )
                    }
                    return
                }
                pairingJob = null
                connectLiveHubLocked(
                    hubId = paired.hubId,
                    address = primaryAddress,
                    token = paired.token,
                    fingerprint = paired.fingerprint,
                    deviceId = paired.deviceId,
                    candidates = filteredCandidates,
                    systemOrigins = paired.systemOrigins,
                    landOnAssistant = isAutoPair,
                ) ?: return
            }
            activation.previousResources.first?.close()
            activation.previousResources.second?.close()
            if (isCurrentLiveConnection(activation.generation, activation.connection)) {
                activation.connection.reconnect()
            }
        } finally {
            client?.close()
        }
    }

    fun disconnectHub(context: Context) {
        val app = context.applicationContext
        appContext = app
        val previousResources = synchronized(hubStorageLock) {
            clearPersistedHub(app)
            val resources = teardownActiveHubLocked(cancelPairing = true)
            _state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        previousResources.first?.close()
        previousResources.second?.close()
        probeLocalMacHub()
    }

    fun sendMessage(sessionKey: SessionKey, rawText: String) {
        val text = rawText.trim()
        if (text.isEmpty()) return
        val hubGen: Long
        val transport: MessageTransport
        val chatTransport: ChatTransport?
        val hubScope: HubScope
        val activeScope: CoroutineScope
        val clientMsgId: String
        synchronized(hubStorageLock) {
            transport = activeMessageTransport ?: return
            hubScope = activeHubScope ?: return
            chatTransport = activeChatTransport
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
            // Reuse the same opId/clientMessageId when retrying an identical restored draft after NoReceipt.
            clientMsgId = synchronized(terminalGridsLock) {
                val saved = retryOpIds[sessionKey]
                if (saved != null && saved.first == text) {
                    saved.second
                } else {
                    UUID.randomUUID().toString()
                }
            }
            val optimistic = OptimisticMessage(
                clientMessageId = clientMsgId,
                text = text,
                status = OptimisticStatus.Processing,
            )
            // Super Rule 5: immediate local feedback ("Processing") before network scheduling or model output.
            _state.update { current ->
                val prevList = current.optimisticMessages[sessionKey].orEmpty()
                    .filterNot { it.clientMessageId == clientMsgId }
                current.copy(
                    drafts = current.drafts + (sessionKey to ""),
                    optimisticMessages = current.optimisticMessages + (sessionKey to (prevList + optimistic)),
                )
            }
        }

        activeScope.launch {
            val result = runCatching {
                transport.send(
                    MessageRequest(
                        scope = hubScope,
                        session = sessionKey,
                        text = text,
                        clientMessageId = clientMsgId,
                        opId = clientMsgId,
                    ),
                )
            }.getOrElse { err ->
                MessageTransportResult.HubError(
                    error = formatUserFacingError(err, _state.value.selectedLanguageTag),
                    retryable = true,
                )
            }
            var shouldReload = false
            synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                when (result) {
                    MessageTransportResult.Accepted, MessageTransportResult.Kept -> {
                        synchronized(terminalGridsLock) { retryOpIds.remove(sessionKey) }
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Delivered) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.Held -> {
                        synchronized(terminalGridsLock) { retryOpIds.remove(sessionKey) }
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Held) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.NoReceipt, MessageTransportResult.NotSent -> {
                        // Preserve retryOpIds on both NoReceipt and offline NotSent so retries stay idempotent.
                        synchronized(terminalGridsLock) { retryOpIds[sessionKey] = text to clientMsgId }
                        val code = if (result == MessageTransportResult.NoReceipt) "no_receipt" else "not_sent"
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) {
                                    it.copy(status = OptimisticStatus.Failed, error = code)
                                } else it
                            }
                            val restoredDraft = current.drafts[sessionKey].orEmpty().ifEmpty { text }
                            current.copy(
                                drafts = current.drafts + (sessionKey to restoredDraft),
                                optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                            )
                        }
                    }
                    else -> {
                        synchronized(terminalGridsLock) { retryOpIds.remove(sessionKey) }
                        val reason = (result as? MessageTransportResult.HubError)?.error
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) {
                                    it.copy(status = OptimisticStatus.Failed, error = reason)
                                } else it
                            }
                            val restoredDraft = current.drafts[sessionKey].orEmpty().ifEmpty { text }
                            current.copy(
                                drafts = current.drafts + (sessionKey to restoredDraft),
                                optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                            )
                        }
                    }
                }
            }
            if (shouldReload && chatTransport != null) {
                loadSessionItemsFor(sessionKey, hubGen, chatTransport, hubScope, activeScope)
            }
        }
    }

    fun resolveInteraction(
        interaction: Interaction,
        action: AnswerAction,
        draft: AnswerDraft = AnswerDraft(),
    ) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
        }
        val hasReviewedNonBlankPlan = !interaction.plan.isNullOrBlank() && interaction.id in _state.value.reviewedPlanIds
        val context = AnswerContext(
            fullPlanRead = interaction.kind != "plan" || hasReviewedNonBlankPlan,
        )
        val built = AnswerBuilder.build(interaction, action, draft, context)
        val resolution = built.resolution ?: return
        activeScope.launch {
            runCatching {
                transport.resolveOccurrence(interaction, resolution)
            }.onSuccess {
                handleInteractionRemoved(
                    interactionId = interaction.id,
                    fallbackSessionKey = interaction.sessionKey,
                    expectedHubGen = hubGen,
                    expectedHubScope = hubScope,
                    chatTransport = transport,
                    childScope = activeScope,
                    reloadResolvedSession = true,
                )
            }.onFailure { err ->
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@onFailure
                    _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                }
            }
        }
    }

    fun sendTerminalKeys(sessionKey: SessionKey, keys: List<String>, text: String = "") {
        val hubGen: Long
        val liveTerminal: HubTerminalTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            liveTerminal = activeTerminalTransport
            hubScope = activeHubScope
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
        }
        if (liveTerminal != null) {
            activeScope.launch {
                val failed = runCatching { liveTerminal.keys(sessionKey, keys, text) }.exceptionOrNull()
                if (failed != null) {
                    synchronized(hubStorageLock) {
                        if (lifecycleGen == hubGen && activeHubScope === hubScope) {
                            _state.update { it.copy(bannerNotice = formatUserFacingError(failed, it.selectedLanguageTag)) }
                        }
                    }
                }
            }
            return
        }
        // Interactive local VT grid update in Demo Mode using herdr/orca canonical lowercase key names.
        val rendered = buildString {
            if (text.isNotEmpty()) append("\r\n$ ").append(text)
            if ("enter" in keys || text.endsWith("\n")) append("\r\n[demo] command queued on workstation\r\n$ ")
            if ("ctrl+c" in keys) append("^C\r\n$ ")
        }
        if (rendered.isNotEmpty()) {
            val snapshot = synchronized(terminalGridsLock) {
                val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
                grid.apply(full = false, cols = 88, rows = 26, bytes = rendered.toByteArray(), keep = true)
                buildTerminalSnapshotLocked(grid, isLive = false)
            }
            publishTerminalSnapshot(sessionKey, snapshot)
        }
    }

    fun handleIncomingCommand(context: Context, command: PicoOsHooks.ResolvedIntentCommand) {
        when (command) {
            PicoOsHooks.ResolvedIntentCommand.OpenAssistant -> selectPrimaryDestination(PrimaryDestination.Assistant)
            PicoOsHooks.ResolvedIntentCommand.OpenAgents -> selectPrimaryDestination(PrimaryDestination.Agents)
            PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou -> reviewNextNeedsYou()
            PicoOsHooks.ResolvedIntentCommand.StartQrPairing -> QrPairingScanActivity.launch(context)
            PicoOsHooks.ResolvedIntentCommand.EnterDemo -> enterDemo(context)
            is PicoOsHooks.ResolvedIntentCommand.PairLink -> onQrPairingScanned(context, command.link)
            is PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow -> {
                val target = if (!command.machineId.isNullOrBlank() && !command.sessionId.isNullOrBlank()) {
                    SessionKey(command.machineId, command.sessionId)
                } else {
                    _state.value.agentSessions.firstOrNull()?.key
                }
                if (target != null) popOutAgentWindow(context, target)
            }
            is PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen -> {
                val requestedId = command.machineId?.trim()?.takeIf(String::isNotEmpty)
                val machine = if (requestedId != null) {
                    // Never fall back to opening a different machine when an explicit machineId is unknown.
                    _state.value.machines.firstOrNull { it.id == requestedId }
                } else {
                    _state.value.machines.firstOrNull { it.online }
                        ?: _state.value.machines.firstOrNull()
                }
                if (machine != null) openRemoteScreenWindow(context, machine)
            }
        }
    }

    private fun isCurrentHubGen(hubGen: Long): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen
    }

    private fun isCurrentLiveConnection(hubGen: Long, connection: OkHttpHubConnection): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen && activeLiveConnection === connection
    }

    fun loadSessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
        )
    }

    private fun loadSessionItemsFor(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ) {
        activeScope.launch {
            runCatching {
                transport.items(sessionKey, ItemsQuery())
            }.onSuccess { response ->
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@onSuccess
                    _state.update { current ->
                        val merged = mergeSessionItems(current.itemsBySession[sessionKey].orEmpty(), response.items)
                        current.copy(itemsBySession = current.itemsBySession + (sessionKey to merged))
                    }
                }
            }
        }
    }

    private data class SubscriptionWireDelta(
        val hubGen: Long,
        val connection: OkHttpHubConnection?,
        val terminalTransport: HubTerminalTransport?,
        val subscribeSessions: List<SessionKey> = emptyList(),
        val unsubscribeSessions: List<SessionKey> = emptyList(),
        val unsubscribeTerminals: List<SessionKey> = emptyList(),
    )

    private fun isSessionInUseLocked(state: SpatialUiState, sessionKey: SessionKey): Boolean {
        val usedByAssistant = state.selectedAssistantSessionKey == sessionKey
        val usedByInspector = (state.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
        val usedByReviewer = subwindowSessionKey(state) == sessionKey
        val usedByDetached = sessionKey in detachedAgentWindows
        return usedByAssistant || usedByInspector || usedByReviewer || usedByDetached
    }

    private fun isTerminalInUseLocked(state: SpatialUiState, sessionKey: SessionKey): Boolean {
        val usedByInspector = (state.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
        val usedByDetached = sessionKey in detachedAgentWindows
        return usedByInspector || usedByDetached
    }

    private fun buildCleanupDeltaLocked(
        candidateKeys: Collection<SessionKey>,
        subscribeKey: SessionKey? = null,
    ): SubscriptionWireDelta {
        val current = _state.value
        val unsubTerms = mutableListOf<SessionKey>()
        val unsubSess = mutableListOf<SessionKey>()
        val subSess = mutableListOf<SessionKey>()
        synchronized(terminalGridsLock) {
            for (key in candidateKeys.distinct()) {
                if (!isTerminalInUseLocked(current, key) && activeTerminalSessions.remove(key)) {
                    unsubTerms += key
                }
                if (!isSessionInUseLocked(current, key) && subscribedSessions.remove(key)) {
                    unsubSess += key
                }
            }
            if (subscribeKey != null) {
                subscribedSessions += subscribeKey
                subSess += subscribeKey
            }
        }
        return SubscriptionWireDelta(
            hubGen = lifecycleGen,
            connection = activeLiveConnection,
            terminalTransport = activeTerminalTransport,
            subscribeSessions = subSess,
            unsubscribeSessions = unsubSess,
            unsubscribeTerminals = unsubTerms,
        )
    }

    private fun dispatchWireDelta(delta: SubscriptionWireDelta) {
        val terminal = delta.terminalTransport
        if (terminal != null) {
            delta.unsubscribeTerminals.forEach { key ->
                unsubscribeTerminalIfUntracked(terminal, key, delta.hubGen)
            }
        }
        val conn = delta.connection
        if (conn != null) {
            delta.unsubscribeSessions.forEach { key ->
                sendSessionUnsubscribeIfUntracked(conn, key, delta.hubGen)
            }
            delta.subscribeSessions.forEach { key ->
                sendSessionSubscribeIfStillTracked(conn, key, delta.hubGen)
            }
        }
    }

    private fun sendSessionSubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        val highestSeq = _state.value.itemsBySession[sessionKey]?.maxOfOrNull { it.seq }
        val subscribeMsg = buildJsonObject {
            put("type", "subscribe")
            put("machine_id", sessionKey.machineId)
            put("session_id", sessionKey.sessionId)
            if (highestSeq != null && highestSeq > 0L) {
                put("since_seq", highestSeq)
            }
        }
        connection.send(subscribeMsg)
    }

    private fun sendSessionUnsubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(
            buildJsonObject {
                put("type", "unsubscribe")
                put("machine_id", sessionKey.machineId)
                put("session_id", sessionKey.sessionId)
            },
        )
    }

    private fun sendSessionSubscribeIfStillTracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        val stillTracked = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (activeLiveConnection !== connection) return
            synchronized(terminalGridsLock) { sessionKey in subscribedSessions }
        }
        if (!stillTracked) return
        sendSessionSubscribe(connection, sessionKey)
        // Re-check after wire send in case close/detach removed sessionKey concurrently with send().
        val removedDuringSend = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (activeLiveConnection !== connection) return
            synchronized(terminalGridsLock) { sessionKey !in subscribedSessions }
        }
        if (removedDuringSend) {
            sendSessionUnsubscribe(connection, sessionKey)
        }
    }

    private fun sendSessionUnsubscribeIfUntracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        val stillUntracked = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (activeLiveConnection !== connection) return
            synchronized(terminalGridsLock) { sessionKey !in subscribedSessions }
        }
        if (!stillUntracked) return
        sendSessionUnsubscribe(connection, sessionKey)
        val readdedDuringSend = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (activeLiveConnection !== connection) return
            synchronized(terminalGridsLock) { sessionKey in subscribedSessions }
        }
        if (readdedDuringSend) {
            sendSessionSubscribe(connection, sessionKey)
        }
    }

    private fun subscribeTerminalIfStillTracked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        terminalTransport: HubTerminalTransport,
        sessionKey: SessionKey,
    ): Boolean {
        val stillTracked = synchronized(hubStorageLock) {
            val connMatches = connection == null || activeLiveConnection === connection
            lifecycleGen == hubGen &&
                connMatches &&
                activeTerminalTransport === terminalTransport &&
                synchronized(terminalGridsLock) { sessionKey in activeTerminalSessions }
        }
        if (!stillTracked) return false
        val subscribed = terminalTransport.subscribe(
            key = sessionKey,
            epoch = null,
            after = 0,
            size = TerminalSize(cols = 88, rows = 26),
            takeover = false,
        )
        val removedDuringSend = synchronized(hubStorageLock) {
            val connMatches = connection == null || activeLiveConnection === connection
            lifecycleGen == hubGen &&
                connMatches &&
                activeTerminalTransport === terminalTransport &&
                synchronized(terminalGridsLock) { sessionKey !in activeTerminalSessions }
        }
        if (removedDuringSend) {
            terminalTransport.unsubscribe(sessionKey)
            return false
        }
        return subscribed
    }

    private fun unsubscribeTerminalIfUntracked(
        terminalTransport: HubTerminalTransport,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        val stillUntracked = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (activeTerminalTransport !== terminalTransport) return
            synchronized(terminalGridsLock) { sessionKey !in activeTerminalSessions }
        }
        if (!stillUntracked) return
        terminalTransport.unsubscribe(sessionKey)
        val readdedDuringSend = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (activeTerminalTransport !== terminalTransport) return
            synchronized(terminalGridsLock) { sessionKey in activeTerminalSessions }
        }
        if (readdedDuringSend) {
            terminalTransport.subscribe(
                key = sessionKey,
                epoch = null,
                after = 0,
                size = TerminalSize(cols = 88, rows = 26),
                takeover = false,
            )
        }
    }

    private fun handleInteractionRemoved(
        interactionId: String,
        fallbackSessionKey: SessionKey? = null,
        expectedHubGen: Long? = null,
        expectedHubScope: HubScope? = null,
        chatTransport: ChatTransport? = null,
        childScope: CoroutineScope? = null,
        reloadResolvedSession: Boolean = false,
    ) {
        var keyToLoadNext: SessionKey? = null
        var keyToReloadResolved: SessionKey? = null
        val delta = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (expectedHubScope != null && activeHubScope !== expectedHubScope) return
            var removedSessionKey: SessionKey? = null
            var previousSubwindowKey: SessionKey? = null
            var nextSubwindowKey: SessionKey? = null
            var reviewerAdvanced = false
            _state.update { current ->
                removedSessionKey = current.pendingInteractions.firstOrNull { it.id == interactionId }?.sessionKey
                previousSubwindowKey = subwindowSessionKey(current)
                val remaining = current.pendingInteractions.filterNot { it.id == interactionId }
                val nextSubwindow = when (val mode = current.subwindowMode) {
                    is SubwindowMode.NeedsYouReviewer -> {
                        val stale = mode.interactionId == interactionId ||
                            (mode.interactionId != null && remaining.none { it.id == mode.interactionId })
                        if (stale) {
                            val nextActionable = current.copy(pendingInteractions = remaining)
                                .actionableInteractions
                                .firstOrNull()
                            reviewerAdvanced = true
                            SubwindowMode.NeedsYouReviewer(nextActionable?.id)
                        } else {
                            reviewerAdvanced = false
                            mode
                        }
                    }
                    else -> {
                        reviewerAdvanced = false
                        mode
                    }
                }
                val updated = current.copy(
                    pendingInteractions = remaining,
                    subwindowMode = nextSubwindow,
                    selectedAgentSessionKey = if (reviewerAdvanced) {
                        val nextId = (nextSubwindow as? SubwindowMode.NeedsYouReviewer)?.interactionId
                        remaining.firstOrNull { it.id == nextId }?.sessionKey ?: current.selectedAgentSessionKey
                    } else {
                        current.selectedAgentSessionKey
                    },
                )
                nextSubwindowKey = subwindowSessionKey(updated)
                updated
            }
            val departedKeys = buildSet {
                removedSessionKey?.let(::add)
                fallbackSessionKey?.let(::add)
                previousSubwindowKey?.let(::add)
            }
            val nextKey = nextSubwindowKey
            val subscribeNext = if (reviewerAdvanced && nextKey != null && nextKey != previousSubwindowKey) nextKey else null
            keyToLoadNext = subscribeNext
            val computedDelta = buildCleanupDeltaLocked(
                candidateKeys = departedKeys,
                subscribeKey = subscribeNext,
            )
            val resolvedKey = removedSessionKey ?: fallbackSessionKey
            if (reloadResolvedSession && resolvedKey != null && resolvedKey != subscribeNext) {
                val stillRelevant = synchronized(terminalGridsLock) {
                    isSessionInUseLocked(_state.value, resolvedKey)
                }
                if (stillRelevant) {
                    keyToReloadResolved = resolvedKey
                }
            }
            computedDelta
        }
        dispatchWireDelta(delta)
        keyToLoadNext?.let { nextKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(nextKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(nextKey)
            }
        }
        keyToReloadResolved?.let { resolvedKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(resolvedKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(resolvedKey)
            }
        }
    }

    private fun ensureTerminalPreview(sessionKey: SessionKey) {
        val hubGen: Long
        val liveTerminal: HubTerminalTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            liveTerminal = activeTerminalTransport
            hubScope = activeHubScope
            activeScope = hubCoroutineScope ?: scope
            if (liveTerminal != null) {
                val current = _state.value
                synchronized(terminalGridsLock) {
                    val terminalExpected = isTerminalInUseLocked(current, sessionKey) ||
                        current.poppedAgentWindowKey == sessionKey
                    if (!terminalExpected) return
                    activeTerminalSessions += sessionKey
                }
            }
        }
        if (liveTerminal != null) {
            activeScope.launch {
                runCatching { liveTerminal.screen(sessionKey) }.onSuccess { screen ->
                    synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@onSuccess
                        val snapshot = synchronized(terminalGridsLock) {
                            if (sessionKey !in activeTerminalSessions) return@onSuccess
                            val grid = terminalGrids.getOrPut(sessionKey) { ScrollbackGrid() }
                            grid.apply(
                                full = true,
                                cols = 88,
                                rows = 26,
                                bytes = screen.text.toByteArray(),
                                keep = false,
                            )
                            buildTerminalSnapshotLocked(grid, isLive = true)
                        }
                        publishTerminalSnapshot(sessionKey, snapshot)
                    }
                }
                val subscribed = subscribeTerminalIfStillTracked(
                    hubGen = hubGen,
                    connection = null,
                    terminalTransport = liveTerminal,
                    sessionKey = sessionKey,
                )
                if (!subscribed) {
                    synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                        if (sessionKey in _state.value.terminalSnapshots) return@launch
                        val fallbackSnapshot = synchronized(terminalGridsLock) {
                            if (sessionKey !in activeTerminalSessions) return@launch
                            val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
                            buildTerminalSnapshotLocked(grid, isLive = false)
                        }
                        publishTerminalSnapshot(sessionKey, fallbackSnapshot)
                    }
                }
            }
            return
        }
        val snapshot = synchronized(terminalGridsLock) {
            val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
            buildTerminalSnapshotLocked(grid, isLive = false)
        }
        publishTerminalSnapshot(sessionKey, snapshot)
    }

    private fun createDemoTerminalGrid(sessionKey: SessionKey): ScrollbackGrid {
        val session = _state.value.sessions.firstOrNull { it.key == sessionKey }
        val title = session?.displayTitle ?: sessionKey.sessionId
        val machine = _state.value.machines.firstOrNull { it.id == sessionKey.machineId }?.displayName
            ?: sessionKey.machineId
        val sample = buildString {
            append("persona-node · ").append(machine).append(" · ").append(title).append("\r\n")
            append("------------------------------------------------------------\r\n")
            append("$ git status -sb\r\n")
            append("## main...origin/main\r\n")
            append("$ ./gradlew :spacepro:testDebugUnitTest\r\n")
            append("BUILD SUCCESSFUL in 4s\r\n")
            append("agent> Waiting for approval in Spatial Subwindow...\r\n")
            append("$ ")
        }
        return ScrollbackGrid().apply {
            apply(full = true, cols = 88, rows = 26, bytes = sample.toByteArray(), keep = false)
        }
    }

    internal fun applyTerminalEvent(event: TerminalEvent, expectedHubGen: Long? = null) {
        val key = SessionKey(event.machineId, event.sessionId)
        if (event.streamEnded) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
                _state.update { current ->
                    val prev = current.terminalSnapshots[key]
                    val updated = if (prev != null) {
                        current.terminalSnapshots + (key to prev.copy(isLive = false))
                    } else {
                        current.terminalSnapshots
                    }
                    current.copy(
                        terminalSnapshots = updated,
                        bannerNotice = event.error?.takeIf(String::isNotBlank) ?: current.bannerNotice,
                    )
                }
            }
            return
        }
        val bytes = event.frameBytes ?: return
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            val snapshot = synchronized(terminalGridsLock) {
                val grid = terminalGrids.getOrPut(key) { ScrollbackGrid() }
                val cols = (if (event.cols > 0) event.cols else grid.cols.coerceAtLeast(88)).coerceIn(1, MAX_TERMINAL_DIM)
                val rows = (if (event.rows > 0) event.rows else grid.rows.coerceAtLeast(26)).coerceIn(1, MAX_TERMINAL_DIM)
                grid.apply(
                    full = event.full,
                    cols = cols,
                    rows = rows,
                    bytes = bytes,
                    keep = !event.full,
                )
                buildTerminalSnapshotLocked(grid, isLive = true)
            }
            publishTerminalSnapshot(key, snapshot)
        }
    }

    private fun buildTerminalSnapshotLocked(grid: ScrollbackGrid, isLive: Boolean): TerminalSnapshot {
        val shown = TerminalText.shownRows(grid.screen, grid.cursor?.row)
        val plain = TerminalText.readable(TerminalText.plain(grid.screen.take(shown)))
        return TerminalSnapshot(
            cols = grid.cols,
            rows = grid.rows,
            lines = plain.lines(),
            isLive = isLive,
        )
    }

    private fun publishTerminalSnapshot(sessionKey: SessionKey, snapshot: TerminalSnapshot) {
        _state.update { current ->
            current.copy(terminalSnapshots = current.terminalSnapshots + (sessionKey to snapshot))
        }
    }

    private fun createHubCoroutineScopeLocked(): CoroutineScope {
        hubJob?.cancel()
        val childJob = SupervisorJob(scope.coroutineContext[Job])
        val childScope = CoroutineScope(scope.coroutineContext + childJob)
        hubJob = childJob
        hubCoroutineScope = childScope
        return childScope
    }

    /**
     * Resolves authenticated WebView access for the active live Hub.
     * When paired over local loopback with a self-signed TLS port (`https://127.0.0.1:18662`) and an allowed
     * loopback HTTP endpoint (`http://127.0.0.1:18660`) is present, prefers loopback HTTP for WebView so
     * embedded web UI WebSockets (`ws://127.0.0.1:18660/api/v1/ws`) work without self-signed WSS failures.
     */
    private fun resolveHubWebAccessLocked(): HubWebAccess? {
        val token = activeToken?.takeIf(String::isNotBlank) ?: return null
        val liveUrl = activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl ?: return null
        return resolveHubWebAccess(
            liveUrl = liveUrl,
            allAllowedUrls = (listOfNotNull(activeHubUrl) + activeCandidates).distinct(),
            token = token,
            fingerprint = activeFingerprint,
            systemOrigins = activeSystemOrigins,
        )
    }

    private data class LiveHubActivation(
        val generation: Long,
        val connection: OkHttpHubConnection,
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>,
    )

    private fun connectLiveHubLocked(
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
        landOnAssistant: Boolean = false,
    ): LiveHubActivation? {
        val allowedUrls = filterAllowedHubUrls(address, candidates)
        if (allowedUrls.isEmpty()) return null
        val activeAddress = allowedUrls.first()
        val previousResources = teardownActiveHubLocked(cancelPairing = false)
        val hubGen = lifecycleGen
        val childScope = createHubCoroutineScopeLocked()
        val hubScope = HubScope(hubId, UUID.randomUUID().toString())
        val endpoints = allowedUrls.map { Endpoint(it, if (PairingInputParser.isLoopbackUrl(it)) "lan" else "manual") }
        val config = HubConnectionConfig(
            hubId = hubId,
            fingerprint = fingerprint,
            token = token,
            endpoints = endpoints,
            version = BuildConfig.VERSION_NAME,
            systemOrigins = systemOrigins,
            deviceId = deviceId,
        )
        lateinit var chatTransport: HubChatTransport
        lateinit var messageTransport: HttpMessageTransport
        lateinit var terminalTransport: HubTerminalTransport
        lateinit var inboxTransport: HttpInboxAssistantTransport
        val connection = OkHttpHubConnection(
            config = config,
            initialNetwork = HubNetwork(id = "spacepro", available = true),
            onReady = { conn ->
                refreshLiveSnapshot(
                    hubGen = hubGen,
                    connection = conn,
                    hubScope = hubScope,
                    childScope = childScope,
                    chatTransport = chatTransport,
                    messageTransport = messageTransport,
                    terminalTransport = terminalTransport,
                    inboxTransport = inboxTransport,
                )
            },
            connectOnCreation = false,
        )
        chatTransport = HubChatTransport(connection)
        messageTransport = HttpMessageTransport(hubScope, connection, childScope)
        terminalTransport = HubTerminalTransport(connection)
        inboxTransport = HttpInboxAssistantTransport(hubId, connection) { isCurrentLiveConnection(hubGen, connection) }
        val tasksApi = HttpTasksApi(connection)
        val extensionMgmt = HttpExtensionManagement(connection, flowOf(true))
        val machineMgmt = HttpMachineManagement(connection)
        val sessionFiles = HubSessionFiles(connection)

        activeLiveConnection = connection
        activeChatTransport = chatTransport
        activeMessageTransport = messageTransport
        activeTerminalTransport = terminalTransport
        activeInboxTransport = inboxTransport
        activeTasksApi = tasksApi
        activeExtensionManagement = extensionMgmt
        activeMachineManagement = machineMgmt
        activeSessionFiles = sessionFiles
        activeHubScope = hubScope
        activeHubId = hubId
        activeHubUrl = activeAddress
        activeCandidates = allowedUrls.drop(1)
        activeToken = token
        activeFingerprint = fingerprint
        activeSystemOrigins = systemOrigins

        val initialWebAccess = resolveHubWebAccessLocked()

        _state.update { current ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(activeAddress, hubId, ConnectionState.Connecting),
                primaryDestination = if (landOnAssistant) PrimaryDestination.Assistant else current.primaryDestination,
                selectedLanguageTag = current.selectedLanguageTag,
                hubWebAccess = initialWebAccess,
                localHubProbe = current.localHubProbe.copy(probing = false),
            )
        }

        attachHubCollectorsLocked(
            connection = connection,
            hubGen = hubGen,
            activeScope = childScope,
            chatTransport = chatTransport,
            hubScope = hubScope,
        )
        connectionStateJob?.cancel()
        connectionStateJob = childScope.launch {
            connection.state.collect { connState ->
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    val refreshedWeb = resolveHubWebAccessLocked()
                    _state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        val liveUrl = connection.route.value?.endpoint?.url ?: mode.hubAddress
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = liveUrl, connectionState = connState),
                            hubWebAccess = refreshedWeb,
                        )
                    }
                }
            }
        }
        routeStateJob?.cancel()
        routeStateJob = childScope.launch {
            connection.route.collect { route ->
                val url = route?.endpoint?.url ?: return@collect
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    val refreshedWeb = resolveHubWebAccessLocked()
                    _state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = url),
                            hubWebAccess = refreshedWeb,
                        )
                    }
                }
            }
        }
        return LiveHubActivation(
            generation = hubGen,
            connection = connection,
            previousResources = previousResources,
        )
    }

    private data class SnapshotReconcileResult(
        val newlySelectedAssistant: SessionKey?,
        val reviewerChanged: Boolean,
        val nextReviewerKey: SessionKey?,
        val sessionsToSubscribe: List<SessionKey>,
        val terminalsToResubscribe: List<SessionKey>,
    )

    private fun reconcileLiveSnapshotLocked(
        machines: List<Machine>?,
        sessions: List<Session>?,
        interactions: List<Interaction>?,
        mainAssistantId: String? = null,
    ): SnapshotReconcileResult {
        var newlySelectedAssistant: SessionKey? = null
        var departedReviewerKey: SessionKey? = null
        var nextReviewerKey: SessionKey? = null
        var reviewerChanged = false
        val effectiveMainId = mainAssistantId?.takeIf(String::isNotBlank) ?: _state.value.mainAssistantSessionId
        val initialAssistant = sessions?.let { list ->
            effectiveMainId?.let { id -> list.firstOrNull { it.assistant && it.sessionId == id } }
                ?: list.firstOrNull { it.assistant }
        }
        _state.update { current ->
            newlySelectedAssistant = if (sessions != null && current.selectedAssistantSessionKey == null) {
                initialAssistant?.key
            } else {
                null
            }
            val previousReviewerKey = subwindowSessionKey(current)
            val nextSubwindow = if (interactions != null) {
                when (val mode = current.subwindowMode) {
                    is SubwindowMode.NeedsYouReviewer -> {
                        val stale = mode.interactionId != null && interactions.none { it.id == mode.interactionId }
                        if (stale) {
                            val nextActionable = current.copy(pendingInteractions = interactions)
                                .actionableInteractions
                                .firstOrNull()
                            reviewerChanged = true
                            SubwindowMode.NeedsYouReviewer(nextActionable?.id)
                        } else {
                            reviewerChanged = false
                            mode
                        }
                    }
                    else -> {
                        reviewerChanged = false
                        mode
                    }
                }
            } else {
                reviewerChanged = false
                current.subwindowMode
            }
            val updatedPending = interactions ?: current.pendingInteractions
            val updated = current.copy(
                machines = machines ?: current.machines,
                sessions = sessions ?: current.sessions,
                mainAssistantSessionId = mainAssistantId?.takeIf(String::isNotBlank) ?: current.mainAssistantSessionId,
                selectedAssistantSessionKey = current.selectedAssistantSessionKey ?: if (sessions != null) initialAssistant?.key else null,
                pendingInteractions = updatedPending,
                subwindowMode = nextSubwindow,
                selectedAgentSessionKey = if (reviewerChanged) {
                    val nextId = (nextSubwindow as? SubwindowMode.NeedsYouReviewer)?.interactionId
                    updatedPending.firstOrNull { it.id == nextId }?.sessionKey ?: current.selectedAgentSessionKey
                } else {
                    current.selectedAgentSessionKey
                },
            )
            nextReviewerKey = subwindowSessionKey(updated)
            departedReviewerKey = if (interactions != null && reviewerChanged && previousReviewerKey != nextReviewerKey) {
                previousReviewerKey
            } else {
                null
            }
            updated
        }
        val currentAfter = _state.value
        val subPair = synchronized(terminalGridsLock) {
            departedReviewerKey?.let { departed ->
                if (!isTerminalInUseLocked(currentAfter, departed)) {
                    activeTerminalSessions.remove(departed)
                }
                if (!isSessionInUseLocked(currentAfter, departed)) {
                    subscribedSessions.remove(departed)
                }
            }
            newlySelectedAssistant?.let { subscribedSessions += it }
            if (reviewerChanged) {
                nextReviewerKey?.let { subscribedSessions += it }
            }
            subscribedSessions.toList() to activeTerminalSessions.toList()
        }
        return SnapshotReconcileResult(
            newlySelectedAssistant = newlySelectedAssistant,
            reviewerChanged = reviewerChanged,
            nextReviewerKey = nextReviewerKey,
            sessionsToSubscribe = subPair.first,
            terminalsToResubscribe = subPair.second,
        )
    }

    private suspend fun refreshLiveSnapshot(
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: HubTerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
    ) {
        if (!isCurrentLiveConnection(hubGen, connection)) return
        val machines: List<Machine>? = try {
            chatTransport.machines()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        val sessions: List<Session>? = try {
            chatTransport.sessions()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        val interactions: List<Interaction>? = try {
            chatTransport.interactions()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        val mainAssistantId: String? = try {
            (inboxTransport.assistant()["main"] as? JsonPrimitive)?.contentOrNull
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        val reconciled = synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
        }
        if (!isCurrentLiveConnection(hubGen, connection)) return
        messageTransport.onReady()
        reconciled.newlySelectedAssistant?.let { key ->
            loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = chatTransport,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }
        if (reconciled.reviewerChanged) {
            reconciled.nextReviewerKey?.let { key ->
                loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        // Re-subscribe only sessions/terminals still tracked under hubStorageLock -> terminalGridsLock.
        reconciled.sessionsToSubscribe.forEach { key ->
            if (!isCurrentLiveConnection(hubGen, connection)) return
            sendSessionSubscribeIfStillTracked(connection, key, hubGen)
        }
        reconciled.terminalsToResubscribe.forEach { key ->
            if (!isCurrentLiveConnection(hubGen, connection)) return
            subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = connection,
                terminalTransport = terminalTransport,
                sessionKey = key,
            )
        }
        refreshHubParityFor(hubGen, connection, childScope)
    }

    private fun refreshHubParityFor(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        val inbox: HttpInboxAssistantTransport?
        val tasks: HttpTasksApi?
        val extMgmt: HttpExtensionManagement?
        val machineMgmt: HttpMachineManagement?
        val token: String?
        val baseUrl: String?
        synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            paritySyncJob?.cancel()
            inbox = activeInboxTransport
            tasks = activeTasksApi
            extMgmt = activeExtensionManagement
            machineMgmt = activeMachineManagement
            token = activeToken
            baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrl
            _state.update { it.copy(hubParity = it.hubParity.copy(loading = true)) }
        }

        val job = childScope.launch(Dispatchers.IO) {
            coroutineScope {
                val inboxDeferred = async {
                    if (inbox == null) null
                    else runCatching { parseInboxItems(inbox.inbox()) }.getOrNull()
                }
                val todosDeferred = async {
                    if (tasks == null) null
                    else runCatching { tasks.todos() }.getOrNull()
                }
                val directionsDeferred = async {
                    if (inbox == null) null
                    else runCatching { parseDirectionSummaries(inbox.directionsTreeOf(null)) }.getOrNull()
                }
                val usageDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        val assistantMgmt = HttpAssistantManagement(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        )
                        val days = assistantMgmt.usageDays(30).days
                        val windowsCount = machineMgmt?.let { runCatching { it.usageWindows().size }.getOrDefault(0) } ?: 0
                        summarizeTokenUsage(days, windowsCount)
                    }.getOrNull()
                }
                val extensionsDeferred = async {
                    if (extMgmt == null) null
                    else runCatching { extMgmt.listing().extensions }.getOrNull()
                }

                val inboxItems = inboxDeferred.await()
                val todos = todosDeferred.await()
                val directions = directionsDeferred.await()
                val usage = usageDeferred.await()
                val extensions = extensionsDeferred.await()

                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@coroutineScope
                    _state.update { current ->
                        val prev = current.hubParity
                        current.copy(
                            hubParity = HubParitySnapshot(
                                inboxItems = inboxItems ?: prev.inboxItems,
                                todos = todos ?: prev.todos,
                                directions = directions ?: prev.directions,
                                tokenUsage = usage ?: prev.tokenUsage,
                                extensions = extensions ?: prev.extensions,
                                loading = false,
                                lastSyncedAtMs = System.currentTimeMillis(),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (lifecycleGen == hubGen && activeLiveConnection === connection) {
                paritySyncJob = job
            } else {
                job.cancel()
            }
        }
    }

    private fun attachHubCollectorsLocked(
        connection: HubConnection,
        hubGen: Long,
        activeScope: CoroutineScope,
        chatTransport: ChatTransport,
        hubScope: HubScope,
    ) {
        eventCollectorJob?.cancel()
        eventCollectorJob = activeScope.launch {
            connection.events.collect { event ->
                if (!isCurrentHubGen(hubGen)) return@collect
                when (event) {
                    is MachinesEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        _state.update { it.copy(machines = event.machines) }
                    }
                    is SessionsEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        _state.update { current ->
                            val others = current.sessions.filterNot { it.machineId == event.machineId }
                            current.copy(sessions = others + event.sessions)
                        }
                    }
                    is ItemsEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        _state.update { current ->
                            val key = SessionKey(event.machineId, event.sessionId)
                            val merged = mergeSessionItems(current.itemsBySession[key].orEmpty(), event.items)
                            current.copy(itemsBySession = current.itemsBySession + (key to merged))
                        }
                    }
                    is InteractionEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        _state.update { current ->
                            val others = current.pendingInteractions.filterNot { it.id == event.interaction.id }
                            current.copy(pendingInteractions = others + event.interaction)
                        }
                    }
                    is InteractionResolvedEvent -> handleInteractionRemoved(
                        interactionId = event.id,
                        expectedHubGen = hubGen,
                        expectedHubScope = hubScope,
                        chatTransport = chatTransport,
                        childScope = activeScope,
                        reloadResolvedSession = false,
                    )
                    is TerminalEvent -> applyTerminalEvent(event, expectedHubGen = hubGen)
                    else -> Unit
                }
            }
        }
    }

    private fun teardownActiveHubLocked(cancelPairing: Boolean = true): Pair<DemoHub?, OkHttpHubConnection?> {
        lifecycleGen += 1
        if (cancelPairing) {
            pairingJob?.cancel()
            pairingJob = null
        }
        localProbeJob?.cancel()
        localProbeJob = null
        paritySyncJob?.cancel()
        paritySyncJob = null
        eventCollectorJob?.cancel()
        noticeCollectorJob?.cancel()
        connectionStateJob?.cancel()
        routeStateJob?.cancel()
        hubJob?.cancel()
        eventCollectorJob = null
        noticeCollectorJob = null
        connectionStateJob = null
        routeStateJob = null
        hubJob = null
        hubCoroutineScope = null
        val previousDemo = activeDemoHub
        activeDemoHub = null
        val previousLive = activeLiveConnection
        activeLiveConnection = null
        activeChatTransport = null
        activeMessageTransport = null
        activeTerminalTransport = null
        activeInboxTransport = null
        activeTasksApi = null
        activeExtensionManagement = null
        activeMachineManagement = null
        activeSessionFiles = null
        activeHubScope = null
        activeHubId = null
        activeHubUrl = null
        activeCandidates = emptyList()
        activeToken = null
        activeFingerprint = null
        activeSystemOrigins = emptySet()
        synchronized(terminalGridsLock) {
            terminalGrids.clear()
            subscribedSessions.clear()
            activeTerminalSessions.clear()
            retryOpIds.clear()
        }
        return previousDemo to previousLive
    }

    private fun persistPairedHub(
        context: Context,
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
    ): Boolean = SecureHubStore.save(
        context,
        SecureHubStore.StoredHub(
            hubId = hubId,
            address = address,
            token = token,
            fingerprint = fingerprint,
            deviceId = deviceId,
            candidates = candidates,
            systemOrigins = systemOrigins,
        ),
    )

    private fun clearPersistedHub(context: Context) {
        SecureHubStore.clear(context)
    }

    private fun restoreSavedHubIfPresent(context: Context): Boolean {
        val activation = synchronized(hubStorageLock) {
            if (activeLiveConnection != null || activeDemoHub != null || pairingJob != null) return activeLiveConnection != null
            val stored = SecureHubStore.load(context) ?: return false
            connectLiveHubLocked(
                hubId = stored.hubId,
                address = stored.address,
                token = stored.token,
                fingerprint = stored.fingerprint,
                deviceId = stored.deviceId,
                candidates = stored.candidates,
                systemOrigins = stored.systemOrigins,
            ) ?: return false
        }
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
        return true
    }

    internal fun activeTerminalSessionsSnapshot(): Set<SessionKey> =
        synchronized(terminalGridsLock) { activeTerminalSessions.toSet() }

    internal fun subscribedSessionsSnapshot(): Set<SessionKey> =
        synchronized(terminalGridsLock) { subscribedSessions.toSet() }

    internal fun currentLifecycleGenForTest(): Long =
        synchronized(hubStorageLock) { lifecycleGen }

    internal fun seedTestStateForTest(
        state: SpatialUiState,
        subscribed: Set<SessionKey> = emptySet(),
        activeTerminals: Set<SessionKey> = emptySet(),
    ) {
        synchronized(hubStorageLock) {
            _state.value = state
            synchronized(terminalGridsLock) {
                subscribedSessions.clear()
                subscribedSessions += subscribed
                activeTerminalSessions.clear()
                activeTerminalSessions += activeTerminals
            }
        }
    }

    internal fun applyInteractionResolvedForTest(interactionId: String) {
        handleInteractionRemoved(interactionId = interactionId)
    }

    internal fun reconcileLiveSnapshotForTest(
        machines: List<Machine>? = null,
        sessions: List<Session>? = null,
        interactions: List<Interaction>? = null,
        mainAssistantId: String? = null,
    ) {
        synchronized(hubStorageLock) {
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
        }
    }

    companion object {
        private const val MAX_TERMINAL_DIM = 1000
        const val DEFAULT_LOCAL_HUB_URL = "http://127.0.0.1:18660"
        val shared: SpatialAppController = SpatialAppController()

        internal fun mergeSessionItems(existing: List<Item>, incoming: List<Item>): List<Item> =
            (existing + incoming)
                .associateBy { it.id }
                .values
                .sortedBy { it.seq }

        internal fun filterAllowedHubUrls(address: String, candidates: List<String> = emptyList()): List<String> =
            (listOf(address) + candidates)
                .mapNotNull { raw ->
                    PairingInputParser.normalizeUrl(raw)?.takeIf(RfbProtocol::isAllowedHubScreenUrl)
                }
                .distinct()

        /** Keeps loopback endpoints ahead of LAN/remote fallbacks when paired over wireless adb reverse. */
        internal fun prioritizeLoopbackUrls(urls: List<String>): List<String> {
            val allowed = urls
                .mapNotNull { PairingInputParser.normalizeUrl(it)?.takeIf(RfbProtocol::isAllowedHubScreenUrl) }
                .distinct()
            val loopback = allowed.filter(PairingInputParser::isLoopbackUrl)
            val others = allowed.filterNot(PairingInputParser::isLoopbackUrl)
            return (loopback + others).distinct()
        }

        /**
         * Selects the safest functional WebView endpoint for the active Hub.
         * Prefers loopback HTTP (`http://127.0.0.1:18660`) over self-signed loopback HTTPS (`https://127.0.0.1:18662`)
         * when paired with loopback so Android WebView WebSockets (`ws://`) connect without self-signed cert blocks.
         */
        internal fun resolveHubWebAccess(
            liveUrl: String,
            allAllowedUrls: List<String>,
            token: String,
            fingerprint: String?,
            systemOrigins: Set<String>,
        ): HubWebAccess? {
            if (token.isBlank()) return null
            val normalizedLive = PairingInputParser.normalizeUrl(liveUrl)
                ?.takeIf(RfbProtocol::isAllowedHubScreenUrl)
                ?: return null
            val liveSystemTrusted = fingerprint == null ||
                (RfbProtocol.originKey(normalizedLive)?.let { it in systemOrigins } == true)
            val loopbackHttp = allAllowedUrls
                .mapNotNull(PairingInputParser::normalizeUrl)
                .firstOrNull { url ->
                    url.startsWith("http://", ignoreCase = true) && PairingInputParser.isLoopbackUrl(url)
                }
            if (
                loopbackHttp != null &&
                PairingInputParser.isLoopbackUrl(normalizedLive) &&
                normalizedLive.startsWith("https://", ignoreCase = true) &&
                !liveSystemTrusted
            ) {
                return HubWebAccess(
                    hubUrl = loopbackHttp,
                    bearerToken = token,
                    hubFingerprint = null,
                    systemTrusted = true,
                    loopbackPreferred = true,
                )
            }
            return HubWebAccess(
                hubUrl = normalizedLive,
                bearerToken = token,
                hubFingerprint = fingerprint,
                systemTrusted = liveSystemTrusted,
                loopbackPreferred = PairingInputParser.isLoopbackUrl(normalizedLive),
            )
        }

        /**
         * Builds an authenticated Hub web URL for embedded full-parity views, placing the bearer token strictly
         * in the URL fragment (`#token=...`) so `web/src/lib/auth.ts` `takeToken()` consumes and strips it cleanly.
         */
        fun buildAuthenticatedWebUrl(access: HubWebAccess, path: String): String? {
            if (access.bearerToken.isBlank()) return null
            val base = PairingInputParser.normalizeUrl(access.hubUrl)
                ?.takeIf(RfbProtocol::isAllowedHubScreenUrl)
                ?.trimEnd('/')
                ?: return null
            val cleanPath = path.trim()
            if (
                !cleanPath.startsWith("/") ||
                cleanPath.startsWith("//") ||
                cleanPath.any { it.isWhitespace() || it.code < 0x20 }
            ) {
                return null
            }
            val encodedToken = URLEncoder.encode(access.bearerToken, StandardCharsets.UTF_8.name())
            return if ('#' in cleanPath) {
                "$base$cleanPath&token=$encodedToken"
            } else {
                "$base$cleanPath#token=$encodedToken"
            }
        }

        internal fun parseLocalHealthPayload(endpoint: String, bodyText: String): LocalHubProbeState {
            val root = runCatching { JsonCodec.parseToJsonElement(bodyText).jsonObject }.getOrNull()
                ?: return LocalHubProbeState(probing = false, detected = false, endpoint = endpoint, lastError = "invalid_json")
            val ok = (root["ok"] as? JsonPrimitive)?.booleanOrNull ?: true
            val hubId = (root["hub_id"] as? JsonPrimitive)?.contentOrNull
                ?: (root["id"] as? JsonPrimitive)?.contentOrNull
            val hubName = (root["hub_name"] as? JsonPrimitive)?.contentOrNull
            val version = (root["version"] as? JsonPrimitive)?.contentOrNull
            val tlsPort = (root["tls_port"] as? JsonPrimitive)?.intOrNull
            val fp = (root["fp"] as? JsonPrimitive)?.contentOrNull
            val detected = ok && (!hubId.isNullOrBlank() || !version.isNullOrBlank())
            return LocalHubProbeState(
                probing = false,
                detected = detected,
                endpoint = endpoint,
                hubId = hubId,
                hubName = hubName,
                version = version,
                tlsPort = tlsPort,
                fingerprint = fp,
                lastError = if (detected) null else "unhealthy",
            )
        }

        internal fun parseInboxItems(root: JsonObject): List<InboxItemSummary> {
            val array = (root["items"] as? JsonArray) ?: return emptyList()
            return array.mapNotNull { elem ->
                val obj = elem as? JsonObject ?: return@mapNotNull null
                val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
                    ?: return@mapNotNull null
                val title = (obj["title"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["subject"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["chat_name"] as? JsonPrimitive)?.contentOrNull
                    ?: id
                val preview = (obj["summary"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["preview"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["snippet"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["text"] as? JsonPrimitive)?.contentOrNull
                    ?: ""
                val source = (obj["source"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["channel"] as? JsonPrimitive)?.contentOrNull
                    ?: "inbox"
                val sender = (obj["sender"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["from"] as? JsonPrimitive)?.contentOrNull
                val updatedAt = (obj["updated_at"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["ts"] as? JsonPrimitive)?.contentOrNull
                val done = (obj["done"] as? JsonPrimitive)?.booleanOrNull == true ||
                    !(obj["done_at"] as? JsonPrimitive)?.contentOrNull.isNullOrBlank()
                val unread = (obj["unread"] as? JsonPrimitive)?.booleanOrNull ?: !done
                val manager = (obj["manager"] as? JsonPrimitive)?.contentOrNull
                InboxItemSummary(
                    id = id,
                    title = title.trim(),
                    preview = preview.trim().take(200),
                    source = source,
                    sender = sender,
                    updatedAt = updatedAt,
                    unread = unread,
                    done = done,
                    manager = manager,
                )
            }
        }

        internal fun parseDirectionSummaries(root: JsonObject): List<DirectionSummary> {
            val array = (root["directions"] as? JsonArray) ?: return emptyList()
            return array.mapNotNull { elem ->
                val obj = elem as? JsonObject ?: return@mapNotNull null
                val id = (obj["id"] as? JsonPrimitive)?.contentOrNull ?: ""
                val name = (obj["name"] as? JsonPrimitive)?.contentOrNull.orEmpty()
                val secretary = (obj["secretary"] as? JsonPrimitive)?.booleanOrNull == true
                val running = (obj["running"] as? JsonPrimitive)?.booleanOrNull == true
                val counts = obj["counts"] as? JsonObject
                val needsYou = (counts?.get("needs_you") as? JsonPrimitive)?.intOrNull ?: 0
                val working = (counts?.get("working") as? JsonPrimitive)?.intOrNull ?: 0
                val tasksCount = (obj["tasks"] as? JsonArray)?.size ?: 0
                DirectionSummary(
                    id = id,
                    name = name,
                    secretary = secretary,
                    running = running,
                    needsYouCount = needsYou,
                    workingCount = working,
                    totalTasks = tasksCount,
                )
            }
        }

        internal fun summarizeTokenUsage(days: List<UsageDay>, activeWindowsCount: Int = 0): TokenUsageSummary {
            val today = days.lastOrNull()
            val last7 = days.takeLast(7)
            val last30 = days.takeLast(30)
            return TokenUsageSummary(
                todayTokens = today?.total ?: 0L,
                last7DaysTokens = last7.sumOf { it.total },
                last30DaysTokens = last30.sumOf { it.total },
                todayRequests = today?.requests ?: 0,
                recentDays = last30,
                activeWindowsCount = activeWindowsCount,
            )
        }

        internal fun normalizeQuickAgentId(rawAgent: String): String = when (rawAgent.trim().lowercase()) {
            "antigravity", "agy", "antigravity-cli" -> "agy"
            "codex", "codex-cli" -> "codex"
            "claude", "claude-code", "" -> "claude"
            else -> rawAgent.trim().lowercase()
        }

        private val CANONICAL_PAIRING_ERROR_CODES = setOf(
            "invalid_input",
            "invalid_https_address",
            "invalid_hub_endpoint",
            "secure_storage_unavailable",
            "password_login_in_progress",
            "password_login_unavailable",
            "password_login_disabled",
            "password_login_invalid_code",
            "password_login_expired",
            "password_login_certificate",
            "password_login_protocol",
        )

        private val HTTP_STATUS_CODE_REGEX = Regex("(?i)^http[_\\s]+(\\d{3})$")

        private val RAW_TECHNICAL_ERROR_MARKERS = listOf(
            "exception",
            "java.",
            "javax.",
            "okhttp3.",
            "kotlin.",
            "econnrefused",
            "ehostunreach",
            "etimedout",
            "failed to connect",
            "unable to resolve host",
            "socket closed",
            "broken pipe",
            "connection reset",
            "unexpected end of stream",
            "cleartext",
            "trust anchor",
            "sslhandshake",
            "certpath",
            "chain validation",
            "pkix",
        )

        internal fun formatCoreText(text: CoreText, languageTag: String = ""): String {
            return when (text.key) {
                CoreText.Key.Verbatim -> {
                    text.args.firstOrNull()?.toString()?.trim()?.takeIf(String::isNotEmpty)
                        ?: "core_err_start_rejected"
                }
                CoreText.Key.Joined -> {
                    val separator = text.args.firstOrNull()?.let {
                        if (it is CoreText) formatCoreText(it, languageTag) else it.toString()
                    }.orEmpty()
                    text.args.drop(1)
                        .mapNotNull { part ->
                            when (part) {
                                is CoreText -> formatCoreText(part, languageTag)
                                else -> part.toString()
                            }.takeIf(String::isNotEmpty)
                        }
                        .joinToString(separator)
                }
                CoreText.Key.StartRejected -> "core_err_start_rejected"
                CoreText.Key.ApiNoGpu -> "core_err_api_no_gpu"
                CoreText.Key.ApiOverloaded -> "core_err_api_overloaded"
                CoreText.Key.ApiLogin -> "core_err_api_login"
                CoreText.Key.ApiRateLimited -> "core_err_api_rate_limited"
                CoreText.Key.ApiTimeout -> "core_err_api_timeout"
                CoreText.Key.ApiConnection -> "core_err_api_connection"
                CoreText.Key.ApiBadRequest -> "core_err_api_bad_request"
                CoreText.Key.ApiUnavailable -> "core_err_api_unavailable"
                CoreText.Key.ApiFailed -> "core_err_api_failed"
                CoreText.Key.RequestExpired -> "core_err_request_expired"
                else -> text.english()
            }
        }

        internal fun formatPairingFailure(error: Throwable, languageTag: String = ""): String {
            val raw = error.message?.trim().orEmpty()
            val lower = raw.lowercase(Locale.ROOT)
            if (lower in CANONICAL_PAIRING_ERROR_CODES || lower.startsWith("password_login_")) {
                return lower
            }
            return formatUserFacingError(error, languageTag)
        }

        internal fun formatUserFacingError(error: Throwable, languageTag: String = ""): String {
            val effective = SpatialLocale.resolveEffectiveTag(languageTag, Locale.getDefault().toLanguageTag())
            val causes = generateSequence(error) { it.cause }.take(16).toList()
            causes.filterIsInstance<CoreTextFailure>().firstOrNull()?.let { coreFailure ->
                return formatCoreText(coreFailure.text, effective)
            }
            val failure = HubFailure.from(error)
            failure.userMessage?.trim()?.takeIf(String::isNotEmpty)?.let { return it }

            val rawMessage = error.message?.trim().orEmpty()
            val httpStatus = HTTP_STATUS_CODE_REGEX.matchEntire(rawMessage)?.groupValues?.getOrNull(1)?.toIntOrNull()
            val effectiveKind = when {
                httpStatus == 401 || httpStatus == 403 -> HubError.PairingExpired
                httpStatus == 429 -> HubError.RateLimited
                httpStatus != null -> HubError.Server
                else -> failure.kind
            }
            if (effective == SpatialLocale.EN && effectiveKind == HubError.Server) {
                val candidate = failure.detail?.trim()?.takeIf(String::isNotEmpty)
                    ?: failure.message.trim().takeIf(String::isNotEmpty)
                if (candidate != null && isCleanHumanErrorMessage(candidate)) {
                    return candidate
                }
            }
            return canonicalHubErrorCode(effectiveKind)
        }

        private fun isCleanHumanErrorMessage(text: String): Boolean {
            if (text.length !in 2..200) return false
            if (HTTP_STATUS_CODE_REGEX.matches(text)) return false
            if (HubError.entries.any { it.name.equals(text, ignoreCase = true) }) return false
            if (text.all { it.isLowerCase() || it.isDigit() || it == '_' || it == '-' }) return false
            val lower = text.lowercase(Locale.ROOT)
            return RAW_TECHNICAL_ERROR_MARKERS.none { it in lower }
        }

        private fun canonicalHubErrorCode(kind: HubError): String = when (kind) {
            HubError.ConnectionRefused -> "hub_err_connection_refused"
            HubError.AddressNotFound -> "hub_err_address_not_found"
            HubError.Unreachable -> "hub_err_unreachable"
            HubError.Timeout -> "hub_err_timeout"
            HubError.CertificateMismatch -> "hub_err_certificate_mismatch"
            HubError.PairingExpired -> "hub_err_pairing_expired"
            HubError.HubMismatch -> "hub_err_hub_mismatch"
            HubError.TlsRequired -> "hub_err_tls_required"
            HubError.Incompatible -> "hub_err_incompatible"
            HubError.LocalNetworkPermission -> "hub_err_local_network_permission"
            HubError.NoNetwork -> "hub_err_no_network"
            HubError.RateLimited -> "hub_err_rate_limited"
            HubError.AccessRequired, HubError.AccessRejected -> "hub_err_access_rejected"
            HubError.Server -> "hub_err_server"
            HubError.Protocol -> "hub_err_protocol"
            HubError.Transport -> "hub_err_transport"
        }
    }
}
