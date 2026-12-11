package com.persona.spatialcockpit.ui.stage

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.persona.spatialcockpit.spatial.ecs.AgentOrbConstellationView
import com.persona.spatialcockpit.ui.components.SpatialPalette
import com.persona.spatialcockpit.ui.viewmodel.CockpitCoordinator
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Slider
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.platform.containers.closeStage
import kotlinx.coroutines.launch

@Composable
fun MrCommandStageScreen(
    coordinator: CockpitCoordinator = CockpitCoordinator.instance
) {
    val context = LocalContext.current
    val coroutineScope = rememberCoroutineScope()
    val banner by coordinator.lastActionBanner.collectAsState()
    val gazeMatch by coordinator.gazeMatch.collectAsState()
    val simulatedYaw by coordinator.simulatedYawDeg.collectAsState()
    val pending by coordinator.pendingConfirmationsFlow.collectAsState()

    Box(modifier = Modifier.fillMaxSize()) {
        AgentOrbConstellationView(
            isFullStage = true,
            coordinator = coordinator,
            modifier = Modifier.fillMaxSize()
        )

        Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .padding(bottom = 36.dp)
                .width(760.dp)
                .clip(RoundedCornerShape(20.dp))
                .background(SpatialPalette.DeepSpaceBg)
                .border(1.dp, SpatialPalette.GlassBorder, RoundedCornerShape(20.dp))
                .padding(18.dp)
        ) {
            Text(
                text = "MR 混合现实环绕指挥场 · 待确认 ${pending.size} 项",
                fontSize = 16.sp,
                fontWeight = FontWeight.ExtraBold,
                color = SpatialPalette.TextPrimary
            )
            Spacer(Modifier.height(4.dp))
            Text(
                text = gazeMatch?.let {
                    "视线已锁定：${it.agentName}（右手捏合=允许 / 左手捏合或双手旋拧=拒绝）"
                } ?: banner,
                fontSize = 13.sp,
                color = SpatialPalette.AmberWaiting
            )

            Spacer(Modifier.height(8.dp))
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                Text(
                    text = "模拟器视线角 ${simulatedYaw.toInt()}°",
                    fontSize = 12.sp,
                    color = SpatialPalette.TextSecondary
                )
                Slider(
                    value = (simulatedYaw + 60f) / 120f,
                    onValueChange = { norm -> coordinator.updateSimulatedHeadYaw(norm * 120f - 60f) },
                    modifier = Modifier.width(220.dp)
                )

                Button(
                    modifier = Modifier.height(38.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialPalette.EmeraldCompleted,
                        contentColor = Color(0xFF042F2E)
                    ),
                    onClick = { coordinator.simulateGazePinchDecision(approve = true) }
                ) {
                    Text("右手捏合（允许）", fontSize = 12.sp, fontWeight = FontWeight.Bold)
                }

                Button(
                    modifier = Modifier.height(38.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialPalette.CoralFailed,
                        contentColor = Color.White
                    ),
                    onClick = { coordinator.simulateGazePinchDecision(approve = false) }
                ) {
                    Text("左手捏合（拒绝）", fontSize = 12.sp, fontWeight = FontWeight.Bold)
                }

                Button(
                    modifier = Modifier.height(38.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF0F766E),
                        contentColor = Color.White
                    ),
                    onClick = { coordinator.startVoiceForTarget(context, null) }
                ) {
                    Text("语音指令", fontSize = 12.sp)
                }

                Button(
                    modifier = Modifier.height(38.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF334155),
                        contentColor = Color.White
                    ),
                    onClick = {
                        coroutineScope.launch { closeStage() }
                    }
                ) {
                    Text("返回多窗口舱", fontSize = 12.sp)
                }
            }
        }
    }
}
