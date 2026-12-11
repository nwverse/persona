package com.persona.spatialcockpit.data.http

import com.persona.spatialcockpit.domain.gateway.AgentGateway
import com.persona.spatialcockpit.domain.model.AgentProjectGroup
import com.persona.spatialcockpit.domain.model.AgentSession
import com.persona.spatialcockpit.domain.model.CockpitMetrics
import com.persona.spatialcockpit.domain.model.CommandInputMode
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.domain.model.DecisionSource
import com.persona.spatialcockpit.domain.model.PendingConfirmation
import com.persona.spatialcockpit.domain.model.SpatialAlertEvent
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Runtime configuration injected externally when wiring a live Agent backend.
 * Intentionally contains ZERO default URLs, hostnames, IPs, or tokens.
 */
data class AgentHttpEndpointConfig(
    val baseUrl: String? = null,
    val headerSupplier: (() -> Map<String, String>)? = null,
    val pollIntervalMs: Long = 2_000L
) {
    val isConfigured: Boolean
        get() = !baseUrl.isNullOrBlank()
}

data class RemoteSnapshotDto(
    val projects: List<AgentProjectGroup>,
    val serverTimestampMs: Long
)

data class RemoteConfirmationPayload(
    val agentId: String,
    val confirmationId: String,
    val decision: ConfirmationDecision,
    val source: DecisionSource,
    val note: String?
)

data class RemoteCommandPayload(
    val agentId: String,
    val instruction: String,
    val inputMode: CommandInputMode
)

interface AgentBackendHttpTransport {
    suspend fun fetchWorkspaceSnapshot(config: AgentHttpEndpointConfig): Result<RemoteSnapshotDto>

    suspend fun postConfirmationDecision(
        config: AgentHttpEndpointConfig,
        payload: RemoteConfirmationPayload
    ): Result<Unit>

    suspend fun postAgentCommand(
        config: AgentHttpEndpointConfig,
        payload: RemoteCommandPayload
    ): Result<Unit>
}

/**
 * Strictly enforces explicit external configuration without embedding any endpoint or token.
 */
class HttpAgentGateway(
    private val configProvider: () -> AgentHttpEndpointConfig,
    private val transport: AgentBackendHttpTransport? = null
) : AgentGateway {

    override val gatewayName: String = "HTTP 远程适配器（接口预留·未注入端点）"

    private val _projectsFlow = MutableStateFlow<List<AgentProjectGroup>>(emptyList())
    override val projectsFlow: StateFlow<List<AgentProjectGroup>> = _projectsFlow.asStateFlow()

    private val _agentsFlow = MutableStateFlow<List<AgentSession>>(emptyList())
    override val agentsFlow: StateFlow<List<AgentSession>> = _agentsFlow.asStateFlow()

    private val _pendingConfirmationsFlow = MutableStateFlow<List<PendingConfirmation>>(emptyList())
    override val pendingConfirmationsFlow: StateFlow<List<PendingConfirmation>> =
        _pendingConfirmationsFlow.asStateFlow()

    private val _metricsFlow = MutableStateFlow(
        CockpitMetrics(
            totalAgents = 0,
            runningCount = 0,
            waitingCount = 0,
            completedCount = 0,
            failedCount = 0,
            resolvedConfirmations = 0,
            savedWaitMinutesEstimate = 0
        )
    )
    override val metricsFlow: StateFlow<CockpitMetrics> = _metricsFlow.asStateFlow()

    private val _spatialAlertsFlow = MutableSharedFlow<SpatialAlertEvent>(extraBufferCapacity = 16)
    override val spatialAlertsFlow: SharedFlow<SpatialAlertEvent> = _spatialAlertsFlow.asSharedFlow()

    private val _simulationSpeedFlow = MutableStateFlow(1.0f)
    override val simulationSpeedFlow: StateFlow<Float> = _simulationSpeedFlow.asStateFlow()

    override fun start() = Unit

    override fun stop() = Unit

    override suspend fun resolveConfirmation(
        agentId: String,
        confirmationId: String,
        decision: ConfirmationDecision,
        source: DecisionSource,
        note: String?
    ): Result<Unit> {
        val cfg = configProvider()
        if (!cfg.isConfigured || transport == null) {
            return Result.failure(
                IllegalStateException("HTTP 适配器仅定义接口契约，当前未配置后台地址或传输实现，请切换至内置 Mock 数据源演示。")
            )
        }
        return transport.postConfirmationDecision(
            config = cfg,
            payload = RemoteConfirmationPayload(
                agentId = agentId,
                confirmationId = confirmationId,
                decision = decision,
                source = source,
                note = note
            )
        )
    }

    override suspend fun sendCommand(
        agentId: String,
        instruction: String,
        inputMode: CommandInputMode
    ): Result<Unit> {
        val cfg = configProvider()
        if (!cfg.isConfigured || transport == null) {
            return Result.failure(
                IllegalStateException("HTTP 适配器未注入远程地址或凭据，已拒绝外发请求。")
            )
        }
        return transport.postAgentCommand(
            config = cfg,
            payload = RemoteCommandPayload(
                agentId = agentId,
                instruction = instruction,
                inputMode = inputMode
            )
        )
    }

    override suspend fun triggerImmediateConfirmationDemo(targetAgentId: String?): Result<String> {
        return Result.failure(UnsupportedOperationException("仅内置 Mock 数据源支持演示卡点注入。"))
    }

    override suspend fun resetDemoScenario() = Unit

    override fun setSimulationSpeed(multiplier: Float) {
        _simulationSpeedFlow.value = multiplier
    }
}
