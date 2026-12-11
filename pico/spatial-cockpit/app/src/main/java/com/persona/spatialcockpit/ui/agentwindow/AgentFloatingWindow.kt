package com.persona.spatialcockpit.ui.agentwindow

import androidx.compose.foundation.background
import androidx.compose.foundation.border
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
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.persona.spatialcockpit.R
import com.persona.spatialcockpit.app.BUNDLE_KEY_AGENT_ID
import com.persona.spatialcockpit.domain.model.AgentStep
import com.persona.spatialcockpit.domain.model.ChatMessage
import com.persona.spatialcockpit.domain.model.CommandInputMode
import com.persona.spatialcockpit.domain.model.MessageSender
import com.persona.spatialcockpit.domain.model.StepState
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
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.foundation.material.backgroundMaterial
import com.pico.spatial.ui.platform.Material
import com.pico.spatial.ui.platform.containers.LocalSpatialNavigator
import com.pico.spatial.ui.platform.containers.WindowContainerScope

@Composable
fun WindowContainerScope.AgentFloatingWindow(
    modifier: Modifier = Modifier,
    coordinator: CockpitCoordinator = CockpitCoordinator.instance
) {
    val context = LocalContext.current
    val spatialNavigator = LocalSpatialNavigator.current
    val agentId = remember {
        bundle?.getString(BUNDLE_KEY_AGENT_ID) ?: "agent_cipher_db"
    }

    val agents by coordinator.agentsFlow.collectAsState()
    val gazeMatch by coordinator.gazeMatch.collectAsState()
    val agent = agents.find { it.id == agentId } ?: agents.firstOrNull()
    var inputText by remember { mutableStateOf("") }

    DisposableEffect(agentId) {
        coordinator.markAgentWindowOpened(agentId)
        onDispose {
            coordinator.markAgentWindowClosed(agentId)
        }
    }

    if (agent == null) return

    val isGazed = gazeMatch?.agentId == agent.id
    val accent = SpatialPalette.statusColor(agent.status)

    Column(
        modifier = modifier
            .fillMaxSize()
            .clip(RoundedCornerShape(22.dp))
            .backgroundMaterial(true, Material.Regular)
            .background(SpatialPalette.DeepSpaceBg)
            .border(
                width = if (isGazed) 2.dp else 1.dp,
                color = if (isGazed) Color(0xFFFFF59D) else accent.copy(alpha = 0.6f),
                shape = RoundedCornerShape(22.dp)
            )
            .padding(18.dp)
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                StatusOrbDot(status = agent.status, modifier = Modifier.size(16.dp))
                Spacer(Modifier.width(10.dp))
                Column {
                    Text(
                        text = "${agent.name} · ${agent.projectName}",
                        fontSize = 18.sp,
                        fontWeight = FontWeight.ExtraBold,
                        color = SpatialPalette.TextPrimary
                    )
                    Text(
                        text = "${agent.roleTag} · 空间方位 ${agent.spatialSlot.directionLabel}",
                        fontSize = 12.sp,
                        color = SpatialPalette.TextMuted
                    )
                }
            }

            Row(verticalAlignment = Alignment.CenterVertically) {
                StatusPillBadge(agent.status)
                Spacer(Modifier.width(8.dp))
                IconButton(
                    onClick = {
                        coordinator.markAgentWindowClosed(agent.id)
                        spatialNavigator.closeWindowContainer()
                    }
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_close),
                        contentDescription = "关闭 Agent 窗口",
                        tint = Color.White
                    )
                }
            }
        }

        Spacer(Modifier.height(10.dp))
        LinearProgressIndicator(
            progress = { agent.progress },
            modifier = Modifier.fillMaxWidth().height(6.dp)
        )

        agent.pendingConfirmation?.let { pending ->
            Spacer(Modifier.height(10.dp))
            ConfirmationActionCard(
                confirmation = pending,
                isGazed = isGazed,
                onDecision = { dec ->
                    coordinator.resolveFromPanel(agent.id, pending.id, dec)
                },
                onFocusGaze = { coordinator.focusGazeOnAgent(agent) }
            )
        }

        Spacer(Modifier.height(10.dp))

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(12.dp))
                .background(SpatialPalette.GlassCardBg)
                .padding(12.dp),
            verticalArrangement = Arrangement.spacedBy(5.dp)
        ) {
            Text(
                text = "执行步骤流水线",
                fontSize = 12.sp,
                fontWeight = FontWeight.Bold,
                color = SpatialPalette.TextMuted
            )
            agent.steps.forEach { step ->
                StepRowItem(step = step)
            }
        }

        Spacer(Modifier.height(10.dp))

        Text(
            text = "实时对话与工具流",
            fontSize = 12.sp,
            fontWeight = FontWeight.Bold,
            color = SpatialPalette.TextMuted
        )
        Spacer(Modifier.height(6.dp))
        LazyColumn(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .clip(RoundedCornerShape(12.dp))
                .background(SpatialPalette.GlassCardBg)
                .padding(10.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
            contentPadding = PaddingValues(bottom = 8.dp)
        ) {
            items(agent.messages, key = { it.id }) { msg ->
                MessageBubbleRow(msg)
            }
        }

        Spacer(Modifier.height(10.dp))

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(6.dp)
        ) {
            listOf(
                "优先跑通增量单测",
                "跳过高危删除改走备份",
                "汇报当前阻塞根因"
            ).forEach { preset ->
                Button(
                    modifier = Modifier.height(32.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF1E293B),
                        contentColor = SpatialPalette.CyanRunning
                    ),
                    onClick = {
                        coordinator.sendCommand(agent.id, preset, CommandInputMode.QUICK_PRESET)
                    }
                ) {
                    Text(preset, fontSize = 11.sp)
                }
            }
        }

        Spacer(Modifier.height(8.dp))

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp)
        ) {
            Box(modifier = Modifier.weight(1f)) {
                TextField(
                    value = inputText,
                    onValueChange = { inputText = it },
                    placeholder = { Text("输入或用语音向 ${agent.name} 下达新指令…") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
            }
            Button(
                modifier = Modifier.height(42.dp).spatialHoverEffect(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = Color(0xFF0F766E),
                    contentColor = Color.White
                ),
                onClick = { coordinator.startVoiceForTarget(context, agent.id) }
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_mic),
                    contentDescription = "语音输入",
                    tint = Color.White,
                    modifier = Modifier.size(16.dp)
                )
            }
            Button(
                modifier = Modifier.height(42.dp).spatialHoverEffect(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = SpatialPalette.CyanRunning,
                    contentColor = Color(0xFF061325)
                ),
                onClick = {
                    if (inputText.isNotBlank()) {
                        coordinator.sendCommand(agent.id, inputText, CommandInputMode.TEXT)
                        inputText = ""
                    }
                }
            ) {
                Text("发送", fontSize = 13.sp, fontWeight = FontWeight.Bold)
            }
        }
    }
}

@Composable
private fun StepRowItem(step: AgentStep) {
    val dotColor = when (step.state) {
        StepState.COMPLETED -> SpatialPalette.EmeraldCompleted
        StepState.ACTIVE -> SpatialPalette.CyanRunning
        StepState.BLOCKED -> SpatialPalette.AmberWaiting
        StepState.FAILED -> SpatialPalette.CoralFailed
        StepState.PENDING -> SpatialPalette.TextMuted
    }
    Row(verticalAlignment = Alignment.CenterVertically) {
        Box(
            modifier = Modifier
                .size(8.dp)
                .clip(CircleShape)
                .background(dotColor)
        )
        Spacer(Modifier.width(8.dp))
        Text(
            text = "${step.index + 1}. ${step.title}",
            fontSize = 12.sp,
            fontWeight = if (step.state == StepState.ACTIVE || step.state == StepState.BLOCKED) {
                FontWeight.Bold
            } else {
                FontWeight.Normal
            },
            color = if (step.state == StepState.PENDING) SpatialPalette.TextMuted else SpatialPalette.TextPrimary
        )
    }
}

@Composable
private fun MessageBubbleRow(msg: ChatMessage) {
    val tagColor = when (msg.sender) {
        MessageSender.USER -> SpatialPalette.CyanRunning
        MessageSender.AGENT -> SpatialPalette.EmeraldCompleted
        MessageSender.TOOL -> SpatialPalette.AmberWaiting
        MessageSender.SYSTEM -> Color(0xFFC084FC)
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(10.dp))
            .background(Color(0x88131E33))
            .padding(horizontal = 10.dp, vertical = 6.dp)
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween
        ) {
            Text(
                text = if (msg.isVoiceOrigin) "${msg.sender.labelZh} · 🎤 语音" else msg.sender.labelZh,
                fontSize = 11.sp,
                fontWeight = FontWeight.Bold,
                color = tagColor
            )
            Text(
                text = msg.timestampLabel,
                fontSize = 10.sp,
                color = SpatialPalette.TextMuted
            )
        }
        Spacer(Modifier.height(2.dp))
        Text(
            text = msg.content,
            fontSize = 12.sp,
            color = SpatialPalette.TextPrimary
        )
    }
}
