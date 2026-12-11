package com.persona.spatialcockpit.domain.gateway

import com.persona.spatialcockpit.domain.model.AgentProjectGroup
import com.persona.spatialcockpit.domain.model.AgentSession
import com.persona.spatialcockpit.domain.model.CockpitMetrics
import com.persona.spatialcockpit.domain.model.CommandInputMode
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.domain.model.DecisionSource
import com.persona.spatialcockpit.domain.model.PendingConfirmation
import com.persona.spatialcockpit.domain.model.SpatialAlertEvent
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow

interface AgentGateway {
    val gatewayName: String
    val projectsFlow: StateFlow<List<AgentProjectGroup>>
    val agentsFlow: StateFlow<List<AgentSession>>
    val pendingConfirmationsFlow: StateFlow<List<PendingConfirmation>>
    val metricsFlow: StateFlow<CockpitMetrics>
    val spatialAlertsFlow: SharedFlow<SpatialAlertEvent>
    val simulationSpeedFlow: StateFlow<Float>

    fun start()
    fun stop()

    suspend fun resolveConfirmation(
        agentId: String,
        confirmationId: String,
        decision: ConfirmationDecision,
        source: DecisionSource,
        note: String? = null
    ): Result<Unit>

    suspend fun sendCommand(
        agentId: String,
        instruction: String,
        inputMode: CommandInputMode
    ): Result<Unit>

    suspend fun triggerImmediateConfirmationDemo(targetAgentId: String? = null): Result<String>

    suspend fun resetDemoScenario()

    fun setSimulationSpeed(multiplier: Float)
}
