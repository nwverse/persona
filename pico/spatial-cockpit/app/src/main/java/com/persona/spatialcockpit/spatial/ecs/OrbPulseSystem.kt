package com.persona.spatialcockpit.spatial.ecs

import com.persona.spatialcockpit.domain.model.AgentStatus
import com.pico.spatial.core.ecs.Component
import com.pico.spatial.core.ecs.EntityQueryCondition
import com.pico.spatial.core.ecs.SceneUpdateContext
import com.pico.spatial.core.ecs.System
import com.pico.spatial.core.ecs.TransformComponent
import com.pico.spatial.core.math.EulerAngles
import com.pico.spatial.core.math.Vector3
import kotlin.math.PI
import kotlin.math.sin

class AgentOrbBehaviorComponent(
    var agentId: String,
    var statusOrdinal: Int = AgentStatus.RUNNING.ordinal,
    var isHaloRing: Boolean = false,
    var isGazeFocused: Boolean = false,
    var baseX: Float = 0f,
    var baseY: Float = 0f,
    var baseZ: Float = -1.2f,
    var phaseOffset: Float = 0f
) : Component() {
    var elapsedSec: Float = 0f

    override fun clone(): AgentOrbBehaviorComponent {
        val copy = AgentOrbBehaviorComponent(
            agentId = agentId,
            statusOrdinal = statusOrdinal,
            isHaloRing = isHaloRing,
            isGazeFocused = isGazeFocused,
            baseX = baseX,
            baseY = baseY,
            baseZ = baseZ,
            phaseOffset = phaseOffset
        )
        copy.elapsedSec = elapsedSec
        return copy
    }
}

class OrbPulseSystem : System() {
    override fun update(context: SceneUpdateContext) {
        val dt = context.deltaTime
        val query = EntityQueryCondition.hasComponent(AgentOrbBehaviorComponent::class.java)
            .and(EntityQueryCondition.hasComponent(TransformComponent::class.java))

        context.scene.queryEntity(query).forEach { entity ->
            val orb = entity.components[AgentOrbBehaviorComponent::class.java] ?: return@forEach
            val transform = entity.components[TransformComponent::class.java] ?: return@forEach
            orb.elapsedSec += dt
            val t = orb.elapsedSec + orb.phaseOffset
            val status = AgentStatus.entries.getOrElse(orb.statusOrdinal) { AgentStatus.RUNNING }

            val gazeBoost = if (orb.isGazeFocused) 1.22f else 1.0f

            if (orb.isHaloRing) {
                val spinSpeed = when (status) {
                    AgentStatus.WAITING_CONFIRMATION -> 145f
                    AgentStatus.RUNNING -> 58f
                    AgentStatus.COMPLETED -> 20f
                    AgentStatus.FAILED -> 35f
                }
                val tiltDeg = if (status == AgentStatus.WAITING_CONFIRMATION) {
                    28f * sin(t * 4.5f)
                } else {
                    16f
                }
                transform.eulerAngles = EulerAngles(tiltDeg, (t * spinSpeed) % 360f, 12f)
                val ringScale = if (status == AgentStatus.WAITING_CONFIRMATION) {
                    (1.08f + 0.14f * sin(t * 6.0f)) * gazeBoost
                } else {
                    1.0f * gazeBoost
                }
                transform.scaleVector = Vector3(ringScale)
            } else {
                val bobY = when (status) {
                    AgentStatus.WAITING_CONFIRMATION -> 0.028f * sin(t * 5.2f)
                    AgentStatus.RUNNING -> 0.015f * sin(t * 2.2f)
                    AgentStatus.COMPLETED -> 0.008f * sin(t * 1.2f)
                    AgentStatus.FAILED -> 0.010f * sin(t * 3.4f)
                }
                val pulseScale = when (status) {
                    AgentStatus.WAITING_CONFIRMATION ->
                        (1.10f + 0.18f * sin(2f * PI.toFloat() * 1.35f * t)) * gazeBoost
                    AgentStatus.RUNNING ->
                        (1.0f + 0.06f * sin(2f * PI.toFloat() * 0.6f * t)) * gazeBoost
                    AgentStatus.COMPLETED -> 0.96f * gazeBoost
                    AgentStatus.FAILED ->
                        (0.95f + 0.10f * sin(2f * PI.toFloat() * 0.9f * t)) * gazeBoost
                }
                transform.position = Vector3(orb.baseX, orb.baseY + bobY, orb.baseZ)
                transform.scaleVector = Vector3(pulseScale)
            }
        }
    }
}
