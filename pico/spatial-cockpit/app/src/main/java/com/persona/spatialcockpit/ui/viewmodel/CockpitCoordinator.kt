package com.persona.spatialcockpit.ui.viewmodel

import android.content.Context
import com.persona.spatialcockpit.data.http.AgentHttpEndpointConfig
import com.persona.spatialcockpit.data.http.HttpAgentGateway
import com.persona.spatialcockpit.data.mock.MockAgentGateway
import com.persona.spatialcockpit.domain.gateway.AgentGateway
import com.persona.spatialcockpit.domain.interaction.GazeGestureArbiter
import com.persona.spatialcockpit.domain.interaction.GazeRay
import com.persona.spatialcockpit.domain.interaction.GazeTargetMatch
import com.persona.spatialcockpit.domain.model.AgentProjectGroup
import com.persona.spatialcockpit.domain.model.AgentSession
import com.persona.spatialcockpit.domain.model.CockpitMetrics
import com.persona.spatialcockpit.domain.model.CommandInputMode
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.domain.model.DecisionSource
import com.persona.spatialcockpit.domain.model.PendingConfirmation
import com.persona.spatialcockpit.domain.voice.VoiceCaptureState
import com.persona.spatialcockpit.domain.voice.VoiceCommandController
import com.persona.spatialcockpit.spatial.audio.SpatialAlertAudioEngine
import com.persona.spatialcockpit.spatial.tracking.LiveTrackingSnapshot
import com.persona.spatialcockpit.spatial.tracking.SpatialGazeHandTracker
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch

class CockpitCoordinator private constructor() {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    val mockGateway = MockAgentGateway()
    val httpGateway = HttpAgentGateway(configProvider = { AgentHttpEndpointConfig() })

    private val _usingHttpAdapter = MutableStateFlow(false)
    val usingHttpAdapter: StateFlow<Boolean> = _usingHttpAdapter.asStateFlow()

    private val activeGateway: AgentGateway
        get() = if (_usingHttpAdapter.value) httpGateway else mockGateway

    val projectsFlow: StateFlow<List<AgentProjectGroup>> = mockGateway.projectsFlow
    val agentsFlow: StateFlow<List<AgentSession>> = mockGateway.agentsFlow
    val pendingConfirmationsFlow: StateFlow<List<PendingConfirmation>> =
        mockGateway.pendingConfirmationsFlow
    val metricsFlow: StateFlow<CockpitMetrics> = mockGateway.metricsFlow
    val simulationSpeedFlow: StateFlow<Float> = mockGateway.simulationSpeedFlow

    val audioEngine = SpatialAlertAudioEngine()
    val voiceController = VoiceCommandController()
    private val gestureArbiter = GazeGestureArbiter()

    private val _gazeMatch = MutableStateFlow<GazeTargetMatch?>(null)
    val gazeMatch: StateFlow<GazeTargetMatch?> = _gazeMatch.asStateFlow()

    private val _simulatedYawDeg = MutableStateFlow(26f)
    val simulatedYawDeg: StateFlow<Float> = _simulatedYawDeg.asStateFlow()

    private val _lastActionBanner = MutableStateFlow(
        "提示音已就绪：Cipher-DB 在右偏 +26° 等待确认，转头注视光球 + 右手捏合即可放行"
    )
    val lastActionBanner: StateFlow<String> = _lastActionBanner.asStateFlow()

    private val _openAgentWindowIds = MutableStateFlow<Set<String>>(emptySet())
    val openAgentWindowIds: StateFlow<Set<String>> = _openAgentWindowIds.asStateFlow()

    private val _isOrbVolumeOpen = MutableStateFlow(false)
    val isOrbVolumeOpen: StateFlow<Boolean> = _isOrbVolumeOpen.asStateFlow()

    private val _isSpatialAudioEnabled = MutableStateFlow(true)
    val isSpatialAudioEnabled: StateFlow<Boolean> = _isSpatialAudioEnabled.asStateFlow()

    private val _isAmbientAudioEnabled = MutableStateFlow(false)
    val isAmbientAudioEnabled: StateFlow<Boolean> = _isAmbientAudioEnabled.asStateFlow()

    val trackingMonitor = SpatialGazeHandTracker { ray, rightPinch, leftPinch ->
        handleTrackingUpdate(ray, rightPinch, leftPinch)
    }
    val trackingSnapshot: StateFlow<LiveTrackingSnapshot> = trackingMonitor.snapshot
    val voiceState: StateFlow<VoiceCaptureState> = voiceController.state

    private var started = false

    fun ensureStarted() {
        if (started) return
        started = true
        mockGateway.start()
        trackingMonitor.start()
        trackingMonitor.injectSimulatedGazeYaw(_simulatedYawDeg.value)

        scope.launch {
            audioEngine.preloadAssets()
        }
        scope.launch {
            mockGateway.spatialAlertsFlow.collect { alert ->
                audioEngine.playAlertForEvent(alert)
                _lastActionBanner.value = alert.summary
            }
        }
    }

    private fun handleTrackingUpdate(ray: GazeRay, rightPinch: Float, leftPinch: Float) {
        val agents = agentsFlow.value
        val match = gestureArbiter.findGazedAgent(ray, agents)
        _gazeMatch.value = match
        val gazedAgent = match?.let { m -> agents.find { it.id == m.agentId } }
        val gestureDecision = gestureArbiter.evaluateHandFrame(
            gazedAgent = gazedAgent,
            rightPinchStrength = rightPinch,
            leftPinchStrength = leftPinch,
            nowMs = System.currentTimeMillis()
        )
        if (gestureDecision != null) {
            scope.launch {
                activeGateway.resolveConfirmation(
                    agentId = gestureDecision.agentId,
                    confirmationId = gestureDecision.confirmationId,
                    decision = gestureDecision.decision,
                    source = gestureDecision.source
                )
            }
        }
    }

    fun updateSimulatedHeadYaw(yawDeg: Float) {
        _simulatedYawDeg.value = yawDeg
        trackingMonitor.injectSimulatedGazeYaw(yawDeg)
    }

    fun focusGazeOnAgent(agent: AgentSession) {
        updateSimulatedHeadYaw(agent.spatialSlot.azimuthDeg)
    }

    fun simulateGazePinchDecision(approve: Boolean) {
        trackingMonitor.injectSimulatedPinch(isRightHandApprove = approve)
    }

    fun onSpatialOrbTapped(agentId: String) {
        val agent = agentsFlow.value.find { it.id == agentId } ?: return
        focusGazeOnAgent(agent)
        val pending = agent.pendingConfirmation
        if (pending != null) {
            scope.launch {
                activeGateway.resolveConfirmation(
                    agentId = agent.id,
                    confirmationId = pending.id,
                    decision = ConfirmationDecision.APPROVE,
                    source = DecisionSource.SPATIAL_ORB_TAP
                )
            }
        } else {
            _lastActionBanner.value = "已锁定注视 ${agent.name}（${agent.spatialSlot.directionLabel} · ${agent.status.labelZh}）"
        }
    }

    fun onSpatialOrbRotated(agentId: String, rotationDeg: Float) {
        val agent = agentsFlow.value.find { it.id == agentId } ?: return
        val resolved = gestureArbiter.evaluateSpatialRotation(
            targetAgent = agent,
            rotationDegrees = rotationDeg,
            nowMs = System.currentTimeMillis()
        ) ?: return
        scope.launch {
            activeGateway.resolveConfirmation(
                agentId = resolved.agentId,
                confirmationId = resolved.confirmationId,
                decision = resolved.decision,
                source = resolved.source
            )
        }
    }

    fun resolveFromPanel(
        agentId: String,
        confirmationId: String,
        decision: ConfirmationDecision,
        source: DecisionSource = DecisionSource.PANEL_BUTTON
    ) {
        scope.launch {
            val res = activeGateway.resolveConfirmation(
                agentId = agentId,
                confirmationId = confirmationId,
                decision = decision,
                source = source
            )
            res.onFailure { _lastActionBanner.value = it.message ?: "操作失败" }
        }
    }

    fun sendCommand(agentId: String, instruction: String, mode: CommandInputMode) {
        scope.launch {
            val res = activeGateway.sendCommand(agentId, instruction, mode)
            res.onSuccess {
                val targetName = agentsFlow.value.find { it.id == agentId }?.name ?: agentId
                _lastActionBanner.value = "已向 $targetName 下达${mode.labelZh}：「$instruction」"
            }.onFailure {
                _lastActionBanner.value = it.message ?: "发送指令失败"
            }
        }
    }

    fun startVoiceForTarget(context: Context, targetAgentId: String?) {
        val resolvedId = targetAgentId
            ?: _gazeMatch.value?.agentId
            ?: pendingConfirmationsFlow.value.firstOrNull()?.agentId
            ?: agentsFlow.value.firstOrNull()?.id
        voiceController.startListening(context, resolvedId) { id, transcript ->
            if (id != null) {
                sendCommand(id, transcript, CommandInputMode.VOICE)
            }
        }
    }

    fun sendSimulatedVoicePreset(targetAgentId: String?, transcript: String) {
        val resolvedId = targetAgentId
            ?: _gazeMatch.value?.agentId
            ?: pendingConfirmationsFlow.value.firstOrNull()?.agentId
            ?: agentsFlow.value.firstOrNull()?.id
            ?: return
        voiceController.injectSimulatedVoice(resolvedId, transcript) { id, text ->
            if (id != null) {
                sendCommand(id, text, CommandInputMode.VOICE)
            }
        }
    }

    fun triggerNewConfirmationNow(agentId: String? = null) {
        scope.launch {
            mockGateway.triggerImmediateConfirmationDemo(agentId)
                .onFailure { _lastActionBanner.value = it.message ?: "无法触发模拟确认卡" }
        }
    }

    fun resetScenario() {
        scope.launch {
            mockGateway.resetDemoScenario()
            updateSimulatedHeadYaw(26f)
        }
    }

    fun setSimulationSpeed(speed: Float) {
        mockGateway.setSimulationSpeed(speed)
    }

    fun toggleSpatialAudio(enabled: Boolean) {
        _isSpatialAudioEnabled.value = enabled
        audioEngine.isSpatialAudioEnabled = enabled
        if (!enabled) {
            audioEngine.setAmbientEnabled(false)
            _isAmbientAudioEnabled.value = false
        }
    }

    fun toggleAmbientAudio(enabled: Boolean) {
        _isAmbientAudioEnabled.value = enabled
        audioEngine.setAmbientEnabled(enabled)
    }

    fun setGatewayMode(useHttpContractPreview: Boolean) {
        _usingHttpAdapter.value = useHttpContractPreview
        _lastActionBanner.value = if (useHttpContractPreview) {
            "已切换至 HTTP 远程适配器契约验证模式（零硬编码地址/令牌）"
        } else {
            "已切换回内置 Mock 空间演进引擎"
        }
    }

    fun markAgentWindowOpened(agentId: String) {
        _openAgentWindowIds.value = _openAgentWindowIds.value + agentId
    }

    fun markAgentWindowClosed(agentId: String) {
        _openAgentWindowIds.value = _openAgentWindowIds.value - agentId
    }

    fun markOrbVolumeOpen(open: Boolean) {
        _isOrbVolumeOpen.value = open
    }

    companion object {
        val instance: CockpitCoordinator by lazy { CockpitCoordinator() }
    }
}
