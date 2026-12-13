package persona.spatialcockpit.spatial.ecs

import persona.spatialcockpit.domain.model.AgentStatus
import com.pico.spatial.core.ecs.Component
import com.pico.spatial.core.ecs.EntityQueryCondition
import com.pico.spatial.core.ecs.SceneUpdateContext
import com.pico.spatial.core.ecs.System
import com.pico.spatial.core.ecs.TransformComponent
import com.pico.spatial.core.math.EulerAngles
import com.pico.spatial.core.math.Vector3
import kotlin.math.sin

class AgentOrbBehaviorComponent(
    var agentId: String = "",
    var statusOrdinal: Int = AgentStatus.RUNNING.ordinal,
    var isHaloRing: Boolean = false,
    var isGazeFocused: Boolean = false,
    var phaseOffset: Float = 0f
) : Component() {
    var elapsedSec: Float = 0f

    override fun clone(): AgentOrbBehaviorComponent {
        val copy = AgentOrbBehaviorComponent(
            agentId = agentId,
            statusOrdinal = statusOrdinal,
            isHaloRing = isHaloRing,
            isGazeFocused = isGazeFocused,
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

        val animate = android.animation.ValueAnimator.areAnimatorsEnabled()
        context.scene.queryEntity(query).forEach { entity ->
            val orb = entity.components[AgentOrbBehaviorComponent::class.java] ?: return@forEach
            val transform = entity.components[TransformComponent::class.java] ?: return@forEach
            if (animate) orb.elapsedSec += dt
            val status = AgentStatus.entries.getOrNull(orb.statusOrdinal)
            val t = orb.elapsedSec + orb.phaseOffset
            // One second per inhale/exhale, like Theme.Motion.needsYouBreathDuration.
            // Keep the collider centred and the label stationary throughout the pulse.
            val breath = when (status) {
                AgentStatus.WAITING_CONFIRMATION -> 0.5f - 0.5f * kotlin.math.cos(t * Math.PI.toFloat())
                AgentStatus.RUNNING -> 0.22f * sin(t * 1.6f)
                else -> 0f
            }
            val focus = if (orb.isGazeFocused) 1.06f else 1f
            if (orb.isHaloRing) {
                transform.eulerAngles = EulerAngles(26f, 0f, -12f)
                transform.scaleVector = Vector3(focus * (1f + 0.12f * breath))
            } else {
                transform.scaleVector = Vector3(focus * (1f + 0.045f * breath))
            }
        }
    }
}
