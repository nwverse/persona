package com.persona.spatialcockpit.ui.overview

import android.os.Bundle
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.persona.spatialcockpit.R
import com.persona.spatialcockpit.app.BUNDLE_KEY_AGENT_ID
import com.persona.spatialcockpit.app.CONTAINER_AGENT_WINDOW_ID
import com.persona.spatialcockpit.app.CONTAINER_ORB_VOLUME_ID
import com.persona.spatialcockpit.app.STAGE_MR_COMMAND_ID
import com.persona.spatialcockpit.app.TAG_ORB_VOLUME_MAIN
import com.persona.spatialcockpit.domain.model.AgentProjectGroup
import com.persona.spatialcockpit.domain.model.AgentSession
import com.persona.spatialcockpit.domain.model.AgentStatus
import com.persona.spatialcockpit.domain.model.CockpitMetrics
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.ui.components.ConfirmationActionCard
import com.persona.spatialcockpit.ui.components.SpatialPalette
import com.persona.spatialcockpit.ui.components.StatusOrbDot
import com.persona.spatialcockpit.ui.components.StatusPillBadge
import com.persona.spatialcockpit.ui.viewmodel.CockpitCoordinator
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.IconButton
import com.pico.spatial.ui.design.LinearProgressIndicator
import com.pico.spatial.ui.design.Slider
import com.pico.spatial.ui.design.Switch
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.windows.Subwindow
import com.pico.spatial.ui.design.windows.TabBar
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.foundation.material.backgroundMaterial
import com.pico.spatial.ui.platform.Material
import com.pico.spatial.ui.platform.ViewPoint
import com.pico.spatial.ui.platform.containers.LocalSpatialNavigator
import com.pico.spatial.ui.platform.containers.StageStyle
import kotlinx.coroutines.launch

private enum class CockpitTab(val title: String, val iconRes: Int) {
    OVERVIEW("项目总览", R.drawable.ic_cockpit),
    APPROVALS("待确认队列", R.drawable.ic_alert),
    ARCHITECTURE("数据与架构", R.drawable.ic_settings)
}

@Composable
fun OverviewCockpitScreen(
    modifier: Modifier = Modifier,
    coordinator: CockpitCoordinator = CockpitCoordinator.instance
) {
    LaunchedEffect(Unit) {
        coordinator.ensureStarted()
    }

    val context = LocalContext.current
    val coroutineScope = rememberCoroutineScope()
    val spatialNavigator = LocalSpatialNavigator.current

    val projects by coordinator.projectsFlow.collectAsState()
    val pendingConfirmations by coordinator.pendingConfirmationsFlow.collectAsState()
    val metrics by coordinator.metricsFlow.collectAsState()
    val gazeMatch by coordinator.gazeMatch.collectAsState()
    val simulatedYaw by coordinator.simulatedYawDeg.collectAsState()
    val banner by coordinator.lastActionBanner.collectAsState()
    val tracking by coordinator.trackingSnapshot.collectAsState()
    val voiceState by coordinator.voiceState.collectAsState()
    val openAgentWindows by coordinator.openAgentWindowIds.collectAsState()
    val isOrbVolumeOpen by coordinator.isOrbVolumeOpen.collectAsState()
    val isSpatialAudioOn by coordinator.isSpatialAudioEnabled.collectAsState()
    val usingHttp by coordinator.usingHttpAdapter.collectAsState()
    val simSpeed by coordinator.simulationSpeedFlow.collectAsState()

    var selectedTabIndex by remember { mutableIntStateOf(0) }
    var showQuickSubwindow by remember { mutableStateOf(false) }

    val selectedTab = CockpitTab.entries[selectedTabIndex]

    val openAgentWindow: (AgentSession) -> Unit = { agent ->
        coordinator.markAgentWindowOpened(agent.id)
        spatialNavigator.openWindowContainer(
            CONTAINER_AGENT_WINDOW_ID,
            agent.id,
            Bundle().apply { putString(BUNDLE_KEY_AGENT_ID, agent.id) }
        )
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .clip(RoundedCornerShape(24.dp))
            .backgroundMaterial(true, Material.Regular)
            .background(SpatialPalette.DeepSpaceBg)
    ) {
        TabBar(followViewpoints = setOf(ViewPoint.Front, ViewPoint.Left)) {
            CockpitTab.entries.forEachIndexed { idx, tab ->
                item(
                    selected = selectedTabIndex == idx,
                    onClick = { selectedTabIndex = idx },
                    mainContent = {
                        Icon(
                            painter = painterResource(tab.iconRes),
                            contentDescription = tab.title
                        )
                    },
                    supportContent = {
                        val badgeSuffix = if (tab == CockpitTab.APPROVALS && pendingConfirmations.isNotEmpty()) {
                            " (${pendingConfirmations.size})"
                        } else {
                            ""
                        }
                        Text(text = tab.title + badgeSuffix)
                    }
                )
            }
        }

        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(horizontal = 28.dp, vertical = 20.dp)
        ) {
            CockpitHeaderBar(
                metrics = metrics,
                banner = banner,
                openWindowCount = openAgentWindows.size,
                onOpenAllBlockedWindows = {
                    projects.flatMap { it.agents }
                        .filter { it.status == AgentStatus.WAITING_CONFIRMATION }
                        .forEach { openAgentWindow(it) }
                },
                onOpenQuickSubwindow = { showQuickSubwindow = true }
            )

            Spacer(Modifier.height(12.dp))

            GazeAndGestureSimulatorStrip(
                trackingModeLabel = tracking.statusText,
                gazedName = gazeMatch?.let { "${it.agentName} (偏差 ${it.angularOffsetDeg.toInt()}°)" } ?: "未命中光球",
                simulatedYaw = simulatedYaw,
                onYawChanged = { coordinator.updateSimulatedHeadYaw(it) },
                onRightPinchApprove = { coordinator.simulateGazePinchDecision(approve = true) },
                onLeftPinchReject = { coordinator.simulateGazePinchDecision(approve = false) }
            )

            Spacer(Modifier.height(12.dp))

            Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                when (selectedTab) {
                    CockpitTab.OVERVIEW -> ProjectGroupedOverviewList(
                        projects = projects,
                        gazedAgentId = gazeMatch?.agentId,
                        openWindowIds = openAgentWindows,
                        onOpenAgentWindow = openAgentWindow,
                        onFocusAgent = { coordinator.focusGazeOnAgent(it) },
                        onDecision = { agentId, cfmId, dec ->
                            coordinator.resolveFromPanel(agentId, cfmId, dec)
                        }
                    )

                    CockpitTab.APPROVALS -> PendingApprovalsList(
                        confirmations = pendingConfirmations,
                        gazedAgentId = gazeMatch?.agentId,
                        onDecision = { agentId, cfmId, dec ->
                            coordinator.resolveFromPanel(agentId, cfmId, dec)
                        },
                        onFocusAgentId = { id ->
                            projects.flatMap { it.agents }.find { it.id == id }
                                ?.let { coordinator.focusGazeOnAgent(it) }
                        }
                    )

                    CockpitTab.ARCHITECTURE -> GatewayAndDemoSettingsPanel(
                        usingHttpAdapter = usingHttp,
                        isSpatialAudioEnabled = isSpatialAudioOn,
                        simulationSpeed = simSpeed,
                        voiceHint = voiceState.statusHint,
                        onSwitchGateway = { coordinator.setGatewayMode(it) },
                        onToggleAudio = { coordinator.toggleSpatialAudio(it) },
                        onChangeSpeed = { coordinator.setSimulationSpeed(it) },
                        onResetDemo = { coordinator.resetScenario() }
                    )
                }
            }

            Spacer(Modifier.height(56.dp))
        }

        if (showQuickSubwindow) {
            QuickTriageSubwindow(
                confirmations = pendingConfirmations,
                gazedAgentId = gazeMatch?.agentId,
                onDecision = { agentId, cfmId, dec ->
                    coordinator.resolveFromPanel(agentId, cfmId, dec)
                },
                onFocusAgentId = { id ->
                    projects.flatMap { it.agents }.find { it.id == id }
                        ?.let { coordinator.focusGazeOnAgent(it) }
                },
                onClose = { showQuickSubwindow = false }
            )
        }

        Toolbar(cornerSize = 32.dp) {
            Row(
                modifier = Modifier.padding(horizontal = 12.dp, vertical = 6.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                Button(
                    modifier = Modifier
                        .height(42.dp)
                        .spatialHoverEffect()
                        .semantics { contentDescription = "btn_open_3d_orb_volume" },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (isOrbVolumeOpen) SpatialPalette.EmeraldCompleted else SpatialPalette.CyanRunning,
                        contentColor = Color(0xFF061325)
                    ),
                    onClick = {
                        if (isOrbVolumeOpen) {
                            spatialNavigator.closeWindowContainer(CONTAINER_ORB_VOLUME_ID, TAG_ORB_VOLUME_MAIN)
                            coordinator.markOrbVolumeOpen(false)
                        } else {
                            spatialNavigator.openWindowContainer(
                                CONTAINER_ORB_VOLUME_ID,
                                TAG_ORB_VOLUME_MAIN,
                                Bundle()
                            )
                            coordinator.markOrbVolumeOpen(true)
                        }
                    }
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_orb_3d),
                        contentDescription = null,
                        tint = Color(0xFF061325),
                        modifier = Modifier.size(18.dp)
                    )
                    Spacer(Modifier.width(6.dp))
                    Text(
                        text = if (isOrbVolumeOpen) "收起 3D 光球体窗" else "弹出 3D 状态光球窗",
                        fontSize = 13.sp,
                        fontWeight = FontWeight.Bold
                    )
                }

                Button(
                    modifier = Modifier
                        .height(42.dp)
                        .spatialHoverEffect()
                        .semantics { contentDescription = "btn_enter_mr_stage" },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF6366F1),
                        contentColor = Color.White
                    ),
                    onClick = {
                        coroutineScope.launch {
                            spatialNavigator.openStage(
                                id = STAGE_MR_COMMAND_ID,
                                style = StageStyle.Mixed
                            )
                        }
                    }
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_mr_stage),
                        contentDescription = null,
                        tint = Color.White,
                        modifier = Modifier.size(18.dp)
                    )
                    Spacer(Modifier.width(6.dp))
                    Text("进入 MR 环绕指挥场", fontSize = 13.sp, fontWeight = FontWeight.Bold)
                }

                Button(
                    modifier = Modifier
                        .height(42.dp)
                        .spatialHoverEffect()
                        .semantics { contentDescription = "btn_voice_command" },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF1E293B),
                        contentColor = Color.White
                    ),
                    onClick = { coordinator.startVoiceForTarget(context, null) }
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_mic),
                        contentDescription = null,
                        tint = SpatialPalette.CyanRunning,
                        modifier = Modifier.size(18.dp)
                    )
                    Spacer(Modifier.width(6.dp))
                    Text(
                        text = if (voiceState.isListening) "聆听中…" else "语音下令",
                        fontSize = 13.sp
                    )
                }

                Button(
                    modifier = Modifier
                        .height(42.dp)
                        .spatialHoverEffect()
                        .semantics { contentDescription = "btn_sim_voice_approve" },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF0F766E),
                        contentColor = Color.White
                    ),
                    onClick = {
                        coordinator.sendSimulatedVoicePreset(
                            targetAgentId = null,
                            transcript = "允许当前迁移，先备份快照再执行索引重建"
                        )
                    }
                ) {
                    Text("模拟语音：「允许并备份」", fontSize = 12.sp, fontWeight = FontWeight.SemiBold)
                }

                Button(
                    modifier = Modifier
                        .height(42.dp)
                        .spatialHoverEffect()
                        .semantics { contentDescription = "btn_trigger_blocker_demo" },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialPalette.AmberWaiting,
                        contentColor = Color(0xFF1C1917)
                    ),
                    onClick = { coordinator.triggerNewConfirmationNow() }
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_bolt),
                        contentDescription = null,
                        tint = Color(0xFF1C1917),
                        modifier = Modifier.size(16.dp)
                    )
                    Spacer(Modifier.width(4.dp))
                    Text("触发新卡点音效", fontSize = 12.sp, fontWeight = FontWeight.Bold)
                }
            }
        }
    }
}

@Composable
private fun CockpitHeaderBar(
    metrics: CockpitMetrics,
    banner: String,
    openWindowCount: Int,
    onOpenAllBlockedWindows: () -> Unit,
    onOpenQuickSubwindow: () -> Unit
) {
    Column(modifier = Modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Column {
                Text(
                    text = "Persona 空间指挥舱",
                    fontSize = 24.sp,
                    fontWeight = FontWeight.ExtraBold,
                    color = SpatialPalette.TextPrimary
                )
                Text(
                    text = banner,
                    fontSize = 13.sp,
                    color = SpatialPalette.AmberWaiting
                )
            }

            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                MetricChip("运行中", "${metrics.runningCount}", SpatialPalette.CyanRunning)
                MetricChip("待确认", "${metrics.waitingCount}", SpatialPalette.AmberWaiting)
                MetricChip("已完成", "${metrics.completedCount}", SpatialPalette.EmeraldCompleted)
                MetricChip("挽回空等", "${metrics.savedWaitMinutesEstimate}m", Color(0xFFA78BFA))

                Button(
                    modifier = Modifier.height(40.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialPalette.AmberWaiting.copy(alpha = 0.22f),
                        contentColor = SpatialPalette.AmberWaiting
                    ),
                    onClick = onOpenQuickSubwindow
                ) {
                    Text("快审子窗 (${metrics.waitingCount})", fontSize = 12.sp, fontWeight = FontWeight.Bold)
                }

                Button(
                    modifier = Modifier.height(40.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialPalette.CyanRunning.copy(alpha = 0.22f),
                        contentColor = SpatialPalette.CyanRunning
                    ),
                    onClick = onOpenAllBlockedWindows
                ) {
                    Text("弹出待批多窗 ($openWindowCount 已开)", fontSize = 12.sp, fontWeight = FontWeight.Bold)
                }
            }
        }
    }
}

@Composable
private fun MetricChip(label: String, value: String, accent: Color) {
    Column(
        horizontalAlignment = Alignment.CenterHorizontally,
        modifier = Modifier
            .clip(RoundedCornerShape(12.dp))
            .background(SpatialPalette.GlassCardBg)
            .border(1.dp, accent.copy(alpha = 0.45f), RoundedCornerShape(12.dp))
            .padding(horizontal = 12.dp, vertical = 5.dp)
    ) {
        Text(text = value, fontSize = 16.sp, fontWeight = FontWeight.ExtraBold, color = accent)
        Text(text = label, fontSize = 11.sp, color = SpatialPalette.TextSecondary)
    }
}

@Composable
private fun GazeAndGestureSimulatorStrip(
    trackingModeLabel: String,
    gazedName: String,
    simulatedYaw: Float,
    onYawChanged: (Float) -> Unit,
    onRightPinchApprove: () -> Unit,
    onLeftPinchReject: () -> Unit
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(14.dp))
            .background(SpatialPalette.GlassCardBg)
            .border(1.dp, SpatialPalette.GlassBorder, RoundedCornerShape(14.dp))
            .padding(horizontal = 16.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(14.dp)
    ) {
        Column(modifier = Modifier.width(270.dp)) {
            Text(
                text = "当前注视锁定：$gazedName",
                fontSize = 13.sp,
                fontWeight = FontWeight.Bold,
                color = SpatialPalette.CyanRunning
            )
            Text(
                text = trackingModeLabel,
                fontSize = 11.sp,
                color = SpatialPalette.TextMuted
            )
        }

        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = "模拟转头水平方位角：${simulatedYaw.toInt()}°（左 -60° ~ 右 +60°）",
                fontSize = 11.sp,
                color = SpatialPalette.TextSecondary
            )
            Slider(
                value = (simulatedYaw + 60f) / 120f,
                onValueChange = { norm -> onYawChanged(norm * 120f - 60f) },
                modifier = Modifier.fillMaxWidth()
            )
        }

        Button(
            modifier = Modifier.height(38.dp).spatialHoverEffect(),
            colors = ButtonDefaults.buttonColors(
                containerColor = SpatialPalette.EmeraldCompleted,
                contentColor = Color(0xFF042F2E)
            ),
            onClick = onRightPinchApprove
        ) {
            Text("捏合允许", fontSize = 12.sp, fontWeight = FontWeight.Bold)
        }

        Button(
            modifier = Modifier.height(38.dp).spatialHoverEffect(),
            colors = ButtonDefaults.buttonColors(
                containerColor = SpatialPalette.CoralFailed,
                contentColor = Color.White
            ),
            onClick = onLeftPinchReject
        ) {
            Text("捏合拒绝", fontSize = 12.sp, fontWeight = FontWeight.Bold)
        }
    }
}

@Composable
private fun ProjectGroupedOverviewList(
    projects: List<AgentProjectGroup>,
    gazedAgentId: String?,
    openWindowIds: Set<String>,
    onOpenAgentWindow: (AgentSession) -> Unit,
    onFocusAgent: (AgentSession) -> Unit,
    onDecision: (String, String, ConfirmationDecision) -> Unit
) {
    LazyColumn(
        verticalArrangement = Arrangement.spacedBy(14.dp),
        contentPadding = PaddingValues(bottom = 16.dp)
    ) {
        items(projects, key = { it.id }) { project ->
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(18.dp))
                    .background(SpatialPalette.GlassCardBg)
                    .border(1.dp, SpatialPalette.GlassBorder, RoundedCornerShape(18.dp))
                    .padding(16.dp)
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Text(
                            text = project.name,
                            fontSize = 17.sp,
                            fontWeight = FontWeight.Bold,
                            color = SpatialPalette.TextPrimary
                        )
                        Spacer(Modifier.width(10.dp))
                        Text(
                            text = project.subtitle,
                            fontSize = 12.sp,
                            color = SpatialPalette.TextMuted
                        )
                    }
                    Text(
                        text = "${project.runningCount} 运行中 · ${project.waitingCount} 待确认",
                        fontSize = 12.sp,
                        color = if (project.waitingCount > 0) SpatialPalette.AmberWaiting else SpatialPalette.TextSecondary
                    )
                }

                Spacer(Modifier.height(10.dp))

                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    project.agents.forEach { agent ->
                        AgentSummaryCard(
                            agent = agent,
                            isGazed = gazedAgentId == agent.id,
                            isWindowOpen = agent.id in openWindowIds,
                            onOpenWindow = { onOpenAgentWindow(agent) },
                            onFocusGaze = { onFocusAgent(agent) },
                            onDecision = { dec ->
                                agent.pendingConfirmation?.let { cfm ->
                                    onDecision(agent.id, cfm.id, dec)
                                }
                            },
                            modifier = Modifier.weight(1f)
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun AgentSummaryCard(
    agent: AgentSession,
    isGazed: Boolean,
    isWindowOpen: Boolean,
    onOpenWindow: () -> Unit,
    onFocusGaze: () -> Unit,
    onDecision: (ConfirmationDecision) -> Unit,
    modifier: Modifier = Modifier
) {
    val accent = SpatialPalette.statusColor(agent.status)
    val borderColor = when {
        isGazed -> Color(0xFFFFF59D)
        agent.status == AgentStatus.WAITING_CONFIRMATION -> SpatialPalette.AmberWaiting
        else -> SpatialPalette.GlassBorder
    }

    Column(
        modifier = modifier
            .clip(RoundedCornerShape(14.dp))
            .background(SpatialPalette.GlassCardElevated)
            .border(if (isGazed || agent.status == AgentStatus.WAITING_CONFIRMATION) 2.dp else 1.dp, borderColor, RoundedCornerShape(14.dp))
            .spatialHoverEffect()
            .clickable { onFocusGaze() }
            .padding(14.dp)
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                StatusOrbDot(agent.status)
                Spacer(Modifier.width(8.dp))
                Column {
                    Text(
                        text = agent.name,
                        fontSize = 15.sp,
                        fontWeight = FontWeight.Bold,
                        color = SpatialPalette.TextPrimary
                    )
                    Text(
                        text = "${agent.roleTag} · ${agent.spatialSlot.directionLabel}",
                        fontSize = 11.sp,
                        color = SpatialPalette.TextMuted
                    )
                }
            }
            StatusPillBadge(agent.status)
        }

        Spacer(Modifier.height(8.dp))
        Text(
            text = "当前步骤：${agent.currentStepTitle}",
            fontSize = 12.sp,
            color = SpatialPalette.TextSecondary,
            maxLines = 1
        )
        Spacer(Modifier.height(6.dp))
        LinearProgressIndicator(
            progress = { agent.progress },
            modifier = Modifier.fillMaxWidth().height(6.dp)
        )

        agent.pendingConfirmation?.let { pending ->
            Spacer(Modifier.height(10.dp))
            ConfirmationActionCard(
                confirmation = pending,
                isGazed = isGazed,
                onDecision = onDecision,
                onFocusGaze = onFocusGaze
            )
        }

        Spacer(Modifier.height(10.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Text(
                text = agent.messages.lastOrNull()?.content?.take(36) ?: "",
                fontSize = 11.sp,
                color = SpatialPalette.TextMuted,
                maxLines = 1,
                modifier = Modifier.weight(1f)
            )
            Spacer(Modifier.width(8.dp))
            Button(
                modifier = Modifier
                    .height(34.dp)
                    .spatialHoverEffect()
                    .semantics { contentDescription = "open_agent_window_${agent.id}" },
                colors = ButtonDefaults.buttonColors(
                    containerColor = accent.copy(alpha = 0.22f),
                    contentColor = accent
                ),
                onClick = onOpenWindow
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_window_pop),
                    contentDescription = null,
                    tint = accent,
                    modifier = Modifier.size(14.dp)
                )
                Spacer(Modifier.width(4.dp))
                Text(
                    text = if (isWindowOpen) "聚焦独立窗" else "弹出独立窗",
                    fontSize = 12.sp,
                    fontWeight = FontWeight.SemiBold
                )
            }
        }
    }
}

@Composable
private fun PendingApprovalsList(
    confirmations: List<com.persona.spatialcockpit.domain.model.PendingConfirmation>,
    gazedAgentId: String?,
    onDecision: (String, String, ConfirmationDecision) -> Unit,
    onFocusAgentId: (String) -> Unit
) {
    if (confirmations.isEmpty()) {
        Box(
            modifier = Modifier
                .fillMaxSize()
                .clip(RoundedCornerShape(18.dp))
                .background(SpatialPalette.GlassCardBg),
            contentAlignment = Alignment.Center
        ) {
            Text(
                text = "当前所有 Agent 均顺畅运行中，无卡住待确认弹窗（可点击底部「触发新卡点音效」体验空间声源定位）",
                fontSize = 15.sp,
                color = SpatialPalette.EmeraldCompleted
            )
        }
        return
    }

    LazyColumn(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        items(confirmations, key = { it.id }) { cfm ->
            ConfirmationActionCard(
                confirmation = cfm,
                isGazed = gazedAgentId == cfm.agentId,
                onDecision = { dec -> onDecision(cfm.agentId, cfm.id, dec) },
                onFocusGaze = { onFocusAgentId(cfm.agentId) }
            )
        }
    }
}

@Composable
private fun GatewayAndDemoSettingsPanel(
    usingHttpAdapter: Boolean,
    isSpatialAudioEnabled: Boolean,
    simulationSpeed: Float,
    voiceHint: String,
    onSwitchGateway: (Boolean) -> Unit,
    onToggleAudio: (Boolean) -> Unit,
    onChangeSpeed: (Float) -> Unit,
    onResetDemo: () -> Unit
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .clip(RoundedCornerShape(18.dp))
            .background(SpatialPalette.GlassCardBg)
            .border(1.dp, SpatialPalette.GlassBorder, RoundedCornerShape(18.dp))
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(14.dp)
    ) {
        Text(
            text = "数据层接口隔离与空间子系统控制",
            fontSize = 18.sp,
            fontWeight = FontWeight.Bold,
            color = SpatialPalette.TextPrimary
        )

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Column {
                Text("切换至 HTTP 适配器契约模式（仅接口定义，零地址/零令牌）", fontSize = 14.sp, color = SpatialPalette.TextPrimary)
                Text(
                    text = if (usingHttpAdapter) "当前：HttpAgentGateway（未注入任何外部地址，安全拦截外发）"
                    else "当前：MockAgentGateway（5 路 Agent 自动演进 + 定时确认卡闭环）",
                    fontSize = 12.sp,
                    color = SpatialPalette.CyanRunning
                )
            }
            Switch(checked = usingHttpAdapter, onCheckedChange = onSwitchGateway)
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Column {
                Text("PICO 空间方位音频告警（ObjectAudioComponent + 双声道方位回退）", fontSize = 14.sp, color = SpatialPalette.TextPrimary)
                Text("Agent 卡住时自动从其所在 3D 方位角触发双音提示", fontSize = 12.sp, color = SpatialPalette.TextMuted)
            }
            Switch(checked = isSpatialAudioEnabled, onCheckedChange = onToggleAudio)
        }

        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp)
        ) {
            Text("Mock 演进速率：${"%.1f".format(simulationSpeed)}x", fontSize = 14.sp, color = SpatialPalette.TextPrimary)
            listOf(0f to "暂停", 1f to "1x 标准", 2f to "2x 快进").forEach { (spd, label) ->
                Button(
                    modifier = Modifier.height(36.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (simulationSpeed == spd) SpatialPalette.CyanRunning else Color(0xFF1E293B),
                        contentColor = if (simulationSpeed == spd) Color.Black else Color.White
                    ),
                    onClick = { onChangeSpeed(spd) }
                ) {
                    Text(label, fontSize = 12.sp)
                }
            }
            Button(
                modifier = Modifier.height(36.dp).spatialHoverEffect(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = Color(0xFF475569),
                    contentColor = Color.White
                ),
                onClick = onResetDemo
            ) {
                Text("重置路演初始剧本", fontSize = 12.sp)
            }
        }

        Text(
            text = "最近语音控制器状态：$voiceHint",
            fontSize = 12.sp,
            color = SpatialPalette.TextSecondary
        )
    }
}

@Composable
private fun QuickTriageSubwindow(
    confirmations: List<com.persona.spatialcockpit.domain.model.PendingConfirmation>,
    gazedAgentId: String?,
    onDecision: (String, String, ConfirmationDecision) -> Unit,
    onFocusAgentId: (String) -> Unit,
    onClose: () -> Unit
) {
    Subwindow {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .clip(RoundedCornerShape(20.dp))
                .background(SpatialPalette.DeepSpaceBg)
                .padding(20.dp)
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text(
                    text = "Needs You · 空间待确认集中快审子窗口",
                    fontSize = 18.sp,
                    fontWeight = FontWeight.Bold,
                    color = SpatialPalette.AmberWaiting
                )
                IconButton(onClick = onClose) {
                    Icon(
                        painter = painterResource(R.drawable.ic_close),
                        contentDescription = "关闭子窗口",
                        tint = Color.White
                    )
                }
            }
            Spacer(Modifier.height(12.dp))
            PendingApprovalsList(
                confirmations = confirmations,
                gazedAgentId = gazedAgentId,
                onDecision = onDecision,
                onFocusAgentId = onFocusAgentId
            )
        }
    }
}
