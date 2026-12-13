package persona.spatialcockpit.spatial.ecs

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import persona.spatialcockpit.R
import persona.spatialcockpit.domain.model.AgentSession
import persona.spatialcockpit.domain.model.AgentStatus
import persona.spatialcockpit.domain.model.ConfirmationDecision
import persona.spatialcockpit.ui.components.SpatialPalette
import persona.spatialcockpit.ui.components.StatusOrbDot
import persona.spatialcockpit.ui.components.resolve
import persona.spatialcockpit.ui.viewmodel.CockpitCoordinator
import com.pico.spatial.core.ecs.CollisionComponent
import com.pico.spatial.core.ecs.AnchorComponent
import com.pico.spatial.core.ecs.Entity
import com.pico.spatial.core.ecs.anchor.AnchorTarget
import com.pico.spatial.core.ecs.InteractableComponent
import com.pico.spatial.core.ecs.ModelEntity
import com.pico.spatial.core.ecs.PointLightComponent
import com.pico.spatial.core.ecs.TransformComponent
import com.pico.spatial.core.ecs.resource.BlendingMode
import com.pico.spatial.core.ecs.resource.MeshResource
import com.pico.spatial.core.ecs.resource.PhysicallyBasedMaterial
import com.pico.spatial.core.ecs.resource.PhysicsMaterialResource
import com.pico.spatial.core.ecs.resource.ShapeResource
import com.pico.spatial.core.ecs.resource.UnlitMaterial
import com.pico.spatial.core.math.Color4
import com.pico.spatial.core.math.EulerAngles
import com.pico.spatial.core.math.Vector3
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.content.SpatialView
import com.pico.spatial.ui.foundation.content.setAccessibilityActions
import com.pico.spatial.ui.foundation.dsl.registerSystem
import com.pico.spatial.ui.foundation.dsl.unregisterSystem
import com.pico.spatial.ui.foundation.geometry.RotationAxis3D
import com.pico.spatial.ui.foundation.gesture.detectSpatialRotateGesture
import com.pico.spatial.ui.foundation.gesture.detectSpatialTapGesture

/** One set of passive meshes per scene. Only the orbs above this rail accept input. */
private class InstrumentRail(private val radius: Float) {
    private val graphite = PhysicallyBasedMaterial.create(BlendingMode.OPAQUE).apply {
        setBaseColor(Color4(0.23f, 0.23f, 0.26f, 1f))
        setRoughness(0.42f)
        setMetallic(0.38f)
    }
    private val pitch = EulerAngles(14f, 0f, 0f)
    private val foot = MeshResource.createSphere(radius * 1.42f)
    private val rim = MeshResource.createTorus(radius * 1.33f, radius * 1.24f)
    private val link = MeshResource.createBox(Vector3(1f), 0f)
    private val parts = mutableListOf<ModelEntity>()

    fun add(root: Entity, position: Vector3, signal: UnlitMaterial) {
        val base = Vector3(position.x, -radius, position.z)
        fun mount(model: ModelEntity, transform: TransformComponent.() -> Unit) {
            model.components[TransformComponent::class.java]?.apply(transform)
            root.addChild(model)
            parts.add(model)
        }
        mount(ModelEntity(foot, graphite)) {
            eulerAngles = pitch
            this.position = base
            scaleVector = Vector3(1f, 0.12f, 1f)
        }
        mount(ModelEntity(rim, signal)) {
            eulerAngles = pitch
            this.position = Vector3(base.x, base.y + radius * 0.10f, base.z + radius * 0.025f)
        }
        val height = position.y - base.y - radius * 0.8f
        if (height > 0f) mount(ModelEntity(link, graphite)) {
            this.position = Vector3(base.x, base.y + height / 2, base.z)
            scaleVector = Vector3(radius * 0.052f, height, radius * 0.052f)
        }
    }

    fun connect(root: Entity, points: List<Vector3>) {
        points.sortedBy { it.x }.zipWithNext { a, b ->
            val dx = b.x - a.x
            val dz = b.z - a.z
            val model = ModelEntity(link, graphite)
            model.components[TransformComponent::class.java]?.apply {
                position = Vector3((a.x + b.x) / 2, -radius, (a.z + b.z) / 2)
                scaleVector = Vector3(kotlin.math.hypot(dx, dz), radius * 0.055f, radius * 0.10f)
                eulerAngles = EulerAngles(0f, Math.toDegrees(kotlin.math.atan2(-dz, dx).toDouble()).toFloat(), 0f)
            }
            root.addChild(model)
            parts.add(model)
        }
    }

    fun destroy() {
        parts.forEach { if (it.valid) it.destroy() }
        foot.close()
        rim.close()
        link.close()
        graphite.close()
    }
}

private class OrbNodeBundle(
    val agentId: String,
    val orbEntity: ModelEntity,
    val haloEntity: ModelEntity,
    val tagEntity: Entity?,
    val coreMaterial: PhysicallyBasedMaterial,
    val haloMaterial: UnlitMaterial,
    val sphereMesh: MeshResource,
    val torusMesh: MeshResource,
    val collisionShape: ShapeResource,
    val physicsMaterial: PhysicsMaterialResource
) {
    fun destroy() {
        runCatching { orbEntity.removeFromParent() }
        runCatching { haloEntity.removeFromParent() }
        runCatching { tagEntity?.removeFromParent() }
        runCatching { if (orbEntity.valid) orbEntity.destroy() }
        runCatching { if (haloEntity.valid) haloEntity.destroy() }
        runCatching { collisionShape.close() }
        runCatching { physicsMaterial.close() }
        runCatching { coreMaterial.close() }
        runCatching { haloMaterial.close() }
        runCatching { sphereMesh.close() }
        runCatching { torusMesh.close() }
    }
}

private object OrbPulseSystemRegistry {
    private var count = 0

    fun acquire(registerBlock: () -> Unit) {
        if (count == 0) registerBlock()
        count += 1
    }

    fun release(unregisterBlock: () -> Unit) {
        if (count <= 0) return
        count -= 1
        if (count == 0) unregisterBlock()
    }
}

@Composable
fun AgentOrbConstellationView(
    isFullStage: Boolean,
    coordinator: CockpitCoordinator = CockpitCoordinator.instance,
    modifier: Modifier = Modifier,
    /** False just before the container closes, so its attachment windows are detached first. */
    showAttachments: Boolean = true,
    /** Controls shown in the scene below the orbs; the MR stage has no window, so they travel with the constellation. */
    stagePanel: (@Composable () -> Unit)? = null
) {
    val context = LocalContext.current
    val agents by coordinator.agentsFlow.collectAsState()
    val gazeMatch by coordinator.gazeMatch.collectAsState()

    val rootEntity = remember { Entity() }
    val orbRadius = if (isFullStage) 0.072f else 0.039f
    val rail = remember { lazy { InstrumentRail(orbRadius) } }
    val ambientEntity = remember { Entity() }
    val nodeMap = remember { mutableMapOf<String, OrbNodeBundle>() }
    val entityToAgentId = remember { mutableMapOf<Entity, String>() }

    // Accessibility text is resolved here: the scene-building lambda below is not composable.
    val orbA11yLabels = agents.associate { agent ->
        agent.id to stringResource(
            R.string.ui_orb_a11y,
            agent.name,
            agent.spatialSlot.direction.resolve(),
            agent.status.label.resolve()
        )
    }
    val approveActionLabel = stringResource(R.string.ui_orb_action_approve)
    val rejectActionLabel = stringResource(R.string.ui_orb_action_reject)

    // The volume and the MR stage can be open together; each releases only the sounds it bound.
    val audioOwner = if (isFullStage) "mr_stage" else "orb_volume"

    DisposableEffect(Unit) {
        OrbPulseSystemRegistry.acquire { registerSystem<OrbPulseSystem>() }
        onDispose {
            coordinator.audioEngine.unbindOwner(audioOwner)
            if (rail.isInitialized()) rail.value.destroy()
            nodeMap.values.forEach { it.destroy() }
            nodeMap.clear()
            entityToAgentId.clear()
            runCatching { if (ambientEntity.valid) ambientEntity.destroy() }
            runCatching { if (rootEntity.valid) rootEntity.destroy() }
            OrbPulseSystemRegistry.release { unregisterSystem<OrbPulseSystem>() }
        }
    }

    SpatialView(
        modifier = modifier
            .pointerInput(Unit) {
                detectSpatialTapGesture(
                    context = context,
                    targetedToEntity = null,
                    onTap = { tapValue ->
                        val hitAgentId = entityToAgentId[tapValue.targetEntity]
                        if (hitAgentId != null) {
                            coordinator.onSpatialOrbTapped(hitAgentId)
                        }
                    }
                )
            }
            .pointerInput(Unit) {
                detectSpatialRotateGesture(
                    context = context,
                    targetedToEntity = null,
                    constraintsRotationAxis = RotationAxis3D(0f, 0f, 1f),
                    onRotateStart = {},
                    onRotateEnd = {},
                    onRotateCancel = {},
                    onRotate = { rotateValue ->
                        val hitAgentId = entityToAgentId[rotateValue.targetEntity]
                        if (hitAgentId != null) {
                            coordinator.onSpatialOrbRotated(
                                agentId = hitAgentId,
                                rotationDeg = rotateValue.rotation.degree
                            )
                        }
                    }
                )
            },
        initial = { content, attachments ->
            if (isFullStage) {
                // Stage coordinates start on the floor, but the slots are around the head ("above eye level"):
                // pin the constellation to where the head is when the stage opens, so the orbs surround the person.
                rootEntity.components.set(
                    AnchorComponent(AnchorTarget.createCameraTarget(), AnchorComponent.TrackingMode.ONCE)
                )
            }
            content.addEntity(rootEntity)
            attachments.entity(STAGE_PANEL_ID)?.apply {
                components[TransformComponent::class.java]?.position = Vector3(0f, STAGE_PANEL_Y, STAGE_PANEL_Z)
                rootEntity.addChild(this)
            }
            rootEntity.addChild(ambientEntity)
            coordinator.audioEngine.bindAmbientEntity(audioOwner, ambientEntity)

            val distanceScale = if (isFullStage) 1.0f else 0.35f
            val positions = mutableListOf<Vector3>()
            // PICO expects outer and inner radii, not a centreline radius and tube thickness.
            val outerRadius = orbRadius * 1.38f
            val bandWidth = orbRadius * 0.065f

            agents.forEachIndexed { idx, agent ->
                val posX = agent.spatialSlot.xMeters * distanceScale
                val posY = if (isFullStage) agent.spatialSlot.yMeters else (0.047f)
                val posZ = if (isFullStage) agent.spatialSlot.zMeters else (agent.spatialSlot.zMeters * 0.22f + 0.26f)

                val statusColor = SpatialPalette.statusColor4(agent.status)
                val sphereMesh = MeshResource.createSphere(orbRadius)
                val coreMat = PhysicallyBasedMaterial.create(BlendingMode.OPAQUE).apply {
                    setBaseColor(statusColor)
                    setEmissiveColor(statusColor.times(0.10f))
                    setRoughness(0.24f)
                    setMetallic(0.12f)
                }
                val orbEntity = ModelEntity(sphereMesh, coreMat)
                orbEntity.components[TransformComponent::class.java]?.apply {
                    position = Vector3(posX, posY, posZ)
                }
                orbEntity.components.set(
                    AgentOrbBehaviorComponent(
                        agentId = agent.id,
                        statusOrdinal = agent.status.ordinal,
                        isHaloRing = false,
                        isGazeFocused = gazeMatch?.agentId == agent.id,
                        phaseOffset = idx * 0.9f
                    )
                )
                orbEntity.components.set(
                    PointLightComponent(
                        statusColor,
                        if (agent.status == AgentStatus.WAITING_CONFIRMATION) 12f else 4f,
                        0.24f
                    )
                )

                val collider = ShapeResource.createSphere(orbRadius * 1.45f)
                val physMat = PhysicsMaterialResource()
                orbEntity.components.set(InteractableComponent())
                orbEntity.components.set(
                    CollisionComponent(
                        collisionShape = listOf(collider),
                        physicsMaterial = physMat
                    )
                )

                val torusMesh = MeshResource.createTorus(outerRadius, outerRadius - bandWidth)
                val haloMat = UnlitMaterial.create(BlendingMode.OPAQUE).apply {
                    setBaseColor(statusColor)
                }
                positions.add(Vector3(posX, posY, posZ))
                rail.value.add(rootEntity, positions.last(), haloMat)
                val haloEntity = ModelEntity(torusMesh, haloMat)
                haloEntity.components[TransformComponent::class.java]?.apply {
                    position = Vector3(posX, posY, posZ)
                }
                haloEntity.components.set(
                    AgentOrbBehaviorComponent(
                        agentId = agent.id,
                        statusOrdinal = agent.status.ordinal,
                        isHaloRing = true,
                        isGazeFocused = gazeMatch?.agentId == agent.id,
                        phaseOffset = idx * 0.9f
                    )
                )

                rootEntity.addChild(orbEntity)
                rootEntity.addChild(haloEntity)
                entityToAgentId[orbEntity] = agent.id
                entityToAgentId[haloEntity] = agent.id

                coordinator.audioEngine.bindAgentOrbEntity(audioOwner, agent.id, orbEntity)

                content.setAccessibilityActions(
                    orbEntity,
                    orbA11yLabels[agent.id] ?: agent.name
                ) {
                    onClick(approveActionLabel) {
                        coordinator.onSpatialOrbTapped(agent.id)
                        true
                    }
                    customActions = listOf(
                        CustomAccessibilityAction(rejectActionLabel) {
                            val pending = coordinator.agentsFlow.value
                                .find { it.id == agent.id }
                                ?.pendingConfirmation
                            if (pending != null) {
                                coordinator.resolveFromPanel(
                                    agentId = agent.id,
                                    confirmationId = pending.id,
                                    decision = ConfirmationDecision.REJECT
                                )
                                true
                            } else {
                                false
                            }
                        }
                    )
                }

                val tagOffset = if (isFullStage) 0.17f else 0.092f
                val tagEntity = attachments.entity("orb_tag_${agent.id}")?.apply {
                    components[TransformComponent::class.java]?.position =
                        Vector3(posX, posY + tagOffset, posZ)
                    rootEntity.addChild(this)
                }

                nodeMap[agent.id] = OrbNodeBundle(
                    agentId = agent.id,
                    orbEntity = orbEntity,
                    haloEntity = haloEntity,
                    tagEntity = tagEntity,
                    coreMaterial = coreMat,
                    haloMaterial = haloMat,
                    sphereMesh = sphereMesh,
                    torusMesh = torusMesh,
                    collisionShape = collider,
                    physicsMaterial = physMat
                )
            }
            rail.value.connect(rootEntity, positions)
        },
        update = { _, _ ->
            val currentGazedId = gazeMatch?.agentId
            agents.forEach { agent ->
                val bundle = nodeMap[agent.id] ?: return@forEach
                val col = SpatialPalette.statusColor4(agent.status)
                val isGazed = currentGazedId == agent.id

                bundle.coreMaterial.setBaseColor(col)
                bundle.coreMaterial.setEmissiveColor(
                    col.times(if (agent.status == AgentStatus.WAITING_CONFIRMATION) 0.24f else 0.14f)
                )
                bundle.haloMaterial.setBaseColor(
                    if (isGazed) Color4(0.78f, 0.88f, 1f, 1f) else col
                )
                bundle.orbEntity.components[PointLightComponent::class.java]?.apply {
                    color = col
                    intensity = if (agent.status == AgentStatus.WAITING_CONFIRMATION) 12f else 4f
                }
                bundle.orbEntity.components[AgentOrbBehaviorComponent::class.java]?.apply {
                    statusOrdinal = agent.status.ordinal
                    isGazeFocused = isGazed
                }
                bundle.haloEntity.components[AgentOrbBehaviorComponent::class.java]?.apply {
                    statusOrdinal = agent.status.ordinal
                    isGazeFocused = isGazed
                }
            }
        },
        attachments = {
            if (showAttachments) {
                stagePanel?.let { panel -> AttachmentPanel(id = STAGE_PANEL_ID) { panel() } }
                agents.forEach { agent ->
                    AttachmentPanel(id = "orb_tag_${agent.id}") {
                        OrbFloatingTag(
                            agent = agent,
                            isGazed = gazeMatch?.agentId == agent.id
                        )
                    }
                }
            }
        }
    )
}

@Composable
private fun OrbFloatingTag(agent: AgentSession, isGazed: Boolean) {
    val accent = SpatialPalette.statusColor(agent.status)
    Column(
        horizontalAlignment = Alignment.CenterHorizontally,
        modifier = Modifier
            .clip(RoundedCornerShape(14.dp))
            .background(SpatialPalette.DeepSpaceBg)
            .border(
                if (isGazed) 2.dp else 1.dp,
                if (isGazed) SpatialPalette.GazeHighlight else accent,
                RoundedCornerShape(14.dp)
            )
            .padding(horizontal = 14.dp, vertical = 8.dp)
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            StatusOrbDot(status = agent.status)
            Spacer(Modifier.width(6.dp))
            Text(
                text = agent.name,
                fontSize = 21.sp,
                fontWeight = FontWeight.Bold,
                color = SpatialPalette.TextPrimary
            )
        }
        Text(
            text = stringResource(
                R.string.ui_joined_pair,
                agent.spatialSlot.direction.resolve(),
                agent.status.label.resolve()
            ),
            fontSize = 17.sp,
            color = accent
        )
    }
}

private const val STAGE_PANEL_ID = "stage_panel"

/** Below eye level and a little closer than the orbs (1.35-1.44 m), so it reads as a desk in front of the person. */
private const val STAGE_PANEL_Y = -0.30f
private const val STAGE_PANEL_Z = -0.95f
