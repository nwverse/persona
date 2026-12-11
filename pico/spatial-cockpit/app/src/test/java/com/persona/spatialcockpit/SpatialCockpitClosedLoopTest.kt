package com.persona.spatialcockpit

import com.persona.spatialcockpit.data.http.AgentHttpEndpointConfig
import com.persona.spatialcockpit.data.http.HttpAgentGateway
import com.persona.spatialcockpit.data.mock.MockAgentGateway
import com.persona.spatialcockpit.domain.interaction.GazeGestureArbiter
import com.persona.spatialcockpit.domain.interaction.GazeRay
import com.persona.spatialcockpit.domain.model.AgentStatus
import com.persona.spatialcockpit.domain.model.CommandInputMode
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.domain.model.DecisionSource
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class SpatialCockpitClosedLoopTest {

    @Test
    fun mockGateway_groupsAgentsByProject_andResolvesInitialConfirmationClosedLoop() = runTest {
        val gateway = MockAgentGateway()
        val projects = gateway.projectsFlow.value
        assertEquals(3, projects.size)
        assertEquals(5, gateway.agentsFlow.value.size)

        val initialBlocked = gateway.pendingConfirmationsFlow.value.firstOrNull()
        assertNotNull("Expected initial blocked Agent confirmation card", initialBlocked)
        assertEquals("agent_cipher_db", initialBlocked!!.agentId)

        val result = gateway.resolveConfirmation(
            agentId = initialBlocked.agentId,
            confirmationId = initialBlocked.id,
            decision = ConfirmationDecision.APPROVE,
            source = DecisionSource.GAZE_PINCH
        )
        assertTrue(result.isSuccess)

        val updatedCipher = gateway.agentsFlow.value.first { it.id == "agent_cipher_db" }
        assertEquals(AgentStatus.RUNNING, updatedCipher.status)
        assertNull(updatedCipher.pendingConfirmation)
        assertEquals(1, gateway.metricsFlow.value.resolvedConfirmations)
        assertEquals(25, gateway.metricsFlow.value.savedWaitMinutesEstimate)
    }

    @Test
    fun mockGateway_autoEvolvesAndSupportsVoiceApproveAndBlockerInjection() = runTest {
        val gateway = MockAgentGateway()
        gateway.sendCommand(
            agentId = "agent_cipher_db",
            instruction = "允许执行迁移并记录审计日志",
            inputMode = CommandInputMode.VOICE
        )
        val cipherAfterVoice = gateway.agentsFlow.value.first { it.id == "agent_cipher_db" }
        assertEquals(AgentStatus.RUNNING, cipherAfterVoice.status)

        repeat(4) { gateway.stepOnceForTest() }

        val triggered = gateway.triggerImmediateConfirmationDemo("agent_atlas_api")
        assertTrue(triggered.isSuccess)
        val atlas = gateway.agentsFlow.value.first { it.id == "agent_atlas_api" }
        assertEquals(AgentStatus.WAITING_CONFIRMATION, atlas.status)
        assertNotNull(atlas.pendingConfirmation)
    }

    @Test
    fun gazeGestureArbiter_locksOntoAzimuthOrb_andDistinguishesApproveFromReject() {
        val gateway = MockAgentGateway()
        val agents = gateway.agentsFlow.value
        val arbiter = GazeGestureArbiter()

        val rightFrontRay = GazeRay.fromYawPitchDeg(yawDeg = 26f, pitchDeg = 6f)
        val match = arbiter.findGazedAgent(rightFrontRay, agents)
        assertNotNull(match)
        assertEquals("agent_cipher_db", match!!.agentId)
        assertTrue(match.isWaitingConfirmation)

        val cipher = agents.first { it.id == "agent_cipher_db" }

        val approve = arbiter.evaluateHandFrame(
            gazedAgent = cipher,
            rightPinchStrength = 0.90f,
            leftPinchStrength = 0.0f,
            nowMs = 1_000L
        )
        assertNotNull(approve)
        assertEquals(ConfirmationDecision.APPROVE, approve!!.decision)
        assertEquals(DecisionSource.GAZE_PINCH, approve.source)

        val debounced = arbiter.evaluateHandFrame(
            gazedAgent = cipher,
            rightPinchStrength = 0.0f,
            leftPinchStrength = 0.92f,
            nowMs = 1_200L
        )
        assertNull(debounced)

        val reject = arbiter.evaluateHandFrame(
            gazedAgent = cipher,
            rightPinchStrength = 0.0f,
            leftPinchStrength = 0.92f,
            nowMs = 2_000L
        )
        assertNotNull(reject)
        assertEquals(ConfirmationDecision.REJECT, reject!!.decision)
        assertEquals(DecisionSource.LEFT_PINCH_REJECT, reject.source)

        val rotReject = arbiter.evaluateSpatialRotation(
            targetAgent = cipher,
            rotationDegrees = -24f,
            nowMs = 3_000L
        )
        assertNotNull(rotReject)
        assertEquals(ConfirmationDecision.REJECT, rotReject!!.decision)
        assertEquals(DecisionSource.SPATIAL_ROTATE, rotReject.source)
    }

    @Test
    fun httpAgentGateway_containsNoDefaultUrlOrCredentials_andFailsSafelyWhenUnconfigured() = runTest {
        val emptyConfig = AgentHttpEndpointConfig()
        assertFalse(emptyConfig.isConfigured)
        assertNull(emptyConfig.baseUrl)
        assertNull(emptyConfig.headerSupplier)

        val httpGateway = HttpAgentGateway(configProvider = { emptyConfig })
        val cmdRes = httpGateway.sendCommand("agent_1", "ping", CommandInputMode.TEXT)
        assertTrue(cmdRes.isFailure)
    }
}
