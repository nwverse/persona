package com.persona.spatialcockpit.ui.volume

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.persona.spatialcockpit.spatial.ecs.AgentOrbConstellationView
import com.persona.spatialcockpit.ui.components.SpatialPalette
import com.persona.spatialcockpit.ui.viewmodel.CockpitCoordinator
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.platform.containers.LocalSpatialNavigator
import com.pico.spatial.ui.platform.containers.WindowContainerScope

@Composable
fun WindowContainerScope.OrbRadarVolumeScreen(
    modifier: Modifier = Modifier,
    coordinator: CockpitCoordinator = CockpitCoordinator.instance
) {
    val spatialNavigator = LocalSpatialNavigator.current
    val gazeMatch by coordinator.gazeMatch.collectAsState()
    val isAmbientOn by coordinator.isAmbientAudioEnabled.collectAsState()

    DisposableEffect(Unit) {
        coordinator.markOrbVolumeOpen(true)
        onDispose {
            coordinator.markOrbVolumeOpen(false)
        }
    }

    Box(modifier = modifier.fillMaxSize()) {
        AgentOrbConstellationView(
            isFullStage = false,
            coordinator = coordinator,
            modifier = Modifier.fillMaxSize()
        )

        Toolbar(cornerSize = 28.dp) {
            Row(
                modifier = Modifier.padding(horizontal = 12.dp, vertical = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp)
            ) {
                Text(
                    text = gazeMatch?.let { "3D 注视：${it.agentName}" } ?: "点选光球=允许 · 旋拧=拒绝",
                    fontSize = 12.sp,
                    fontWeight = FontWeight.SemiBold,
                    color = SpatialPalette.TextPrimary
                )
                Spacer(Modifier.width(4.dp))
                Button(
                    modifier = Modifier.height(34.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (isAmbientOn) SpatialPalette.CyanRunning else Color(0xFF1E293B),
                        contentColor = if (isAmbientOn) Color.Black else Color.White
                    ),
                    onClick = { coordinator.toggleAmbientAudio(!isAmbientOn) }
                ) {
                    Text(if (isAmbientOn) "环境音开" else "环境音关", fontSize = 11.sp)
                }
                Button(
                    modifier = Modifier.height(34.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialPalette.EmeraldCompleted,
                        contentColor = Color(0xFF042F2E)
                    ),
                    onClick = { coordinator.simulateGazePinchDecision(approve = true) }
                ) {
                    Text("捏合允许", fontSize = 11.sp, fontWeight = FontWeight.Bold)
                }
                Button(
                    modifier = Modifier.height(34.dp).spatialHoverEffect(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color(0xFF475569),
                        contentColor = Color.White
                    ),
                    onClick = {
                        coordinator.markOrbVolumeOpen(false)
                        spatialNavigator.closeWindowContainer()
                    }
                ) {
                    Text("关闭体积窗", fontSize = 11.sp)
                }
            }
        }
    }
}
