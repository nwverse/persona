package com.persona.spatialcockpit.ui.components

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.persona.spatialcockpit.R
import com.persona.spatialcockpit.domain.model.AgentStatus
import com.persona.spatialcockpit.domain.model.ConfirmationDecision
import com.persona.spatialcockpit.domain.model.PendingConfirmation
import com.persona.spatialcockpit.domain.model.RiskLevel
import com.pico.spatial.core.math.Color4
import com.pico.spatial.ui.design.Badge
import com.pico.spatial.ui.design.BadgeDefaults
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect

object SpatialPalette {
    val DeepSpaceBg = Color(0xD90B1221)
    val GlassCardBg = Color(0xCC131E33)
    val GlassCardElevated = Color(0xE01A2842)
    val GlassBorder = Color(0x3894A3B8)

    val CyanRunning = Color(0xFF38BDF8)
    val AmberWaiting = Color(0xFFFBBF24)
    val AmberWaitingBg = Color(0x3DF59E0B)
    val EmeraldCompleted = Color(0xFF34D399)
    val CoralFailed = Color(0xFFF87171)

    val TextPrimary = Color(0xFFF8FAFC)
    val TextSecondary = Color(0xFFCBD5E1)
    val TextMuted = Color(0xFF94A3B8)

    fun statusColor(status: AgentStatus): Color = when (status) {
        AgentStatus.RUNNING -> CyanRunning
        AgentStatus.WAITING_CONFIRMATION -> AmberWaiting
        AgentStatus.COMPLETED -> EmeraldCompleted
        AgentStatus.FAILED -> CoralFailed
    }

    fun statusColor4(status: AgentStatus): Color4 = when (status) {
        AgentStatus.RUNNING -> Color4(0.18f, 0.75f, 0.98f, 1.0f)
        AgentStatus.WAITING_CONFIRMATION -> Color4(1.0f, 0.72f, 0.12f, 1.0f)
        AgentStatus.COMPLETED -> Color4(0.20f, 0.84f, 0.58f, 1.0f)
        AgentStatus.FAILED -> Color4(0.97f, 0.35f, 0.38f, 1.0f)
    }

    fun riskColor(risk: RiskLevel): Color = when (risk) {
        RiskLevel.LOW -> CyanRunning
        RiskLevel.MEDIUM -> AmberWaiting
        RiskLevel.HIGH -> CoralFailed
    }
}

@Composable
fun StatusOrbDot(status: AgentStatus, modifier: Modifier = Modifier) {
    val color = SpatialPalette.statusColor(status)
    Box(
        modifier = modifier
            .size(14.dp)
            .clip(CircleShape)
            .background(
                Brush.radialGradient(
                    colors = listOf(Color.White, color, color.copy(alpha = 0.45f))
                )
            )
            .border(1.dp, Color.White.copy(alpha = 0.7f), CircleShape)
    )
}

@Composable
fun StatusPillBadge(status: AgentStatus) {
    val color = SpatialPalette.statusColor(status)
    Badge(
        badgeColor = BadgeDefaults.badgeColors(
            backgroundColor = color.copy(alpha = 0.20f),
            contentColor = color
        ),
        radius = 12.dp,
        contentPadding = PaddingValues(horizontal = 10.dp, vertical = 4.dp)
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            StatusOrbDot(status = status, modifier = Modifier.size(8.dp))
            Spacer(Modifier.width(6.dp))
            Text(
                text = status.labelZh,
                fontSize = 12.sp,
                fontWeight = FontWeight.SemiBold,
                color = color
            )
        }
    }
}

@Composable
fun ConfirmationActionCard(
    confirmation: PendingConfirmation,
    isGazed: Boolean,
    onDecision: (ConfirmationDecision) -> Unit,
    onFocusGaze: () -> Unit,
    modifier: Modifier = Modifier
) {
    val borderCol = if (isGazed) Color(0xFFFFE082) else SpatialPalette.AmberWaiting
    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(14.dp))
            .background(SpatialPalette.AmberWaitingBg)
            .border(if (isGazed) 2.dp else 1.dp, borderCol, RoundedCornerShape(14.dp))
            .padding(14.dp)
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    painter = painterResource(R.drawable.ic_alert),
                    contentDescription = null,
                    tint = SpatialPalette.AmberWaiting,
                    modifier = Modifier.size(18.dp)
                )
                Spacer(Modifier.width(8.dp))
                Text(
                    text = "${confirmation.agentName} · ${confirmation.directionLabel}",
                    fontSize = 14.sp,
                    fontWeight = FontWeight.Bold,
                    color = SpatialPalette.AmberWaiting
                )
            }
            Text(
                text = "已等待 ${confirmation.waitingSeconds}s · ${confirmation.riskLevel.labelZh}",
                fontSize = 12.sp,
                fontWeight = FontWeight.Medium,
                color = SpatialPalette.riskColor(confirmation.riskLevel)
            )
        }

        Spacer(Modifier.height(6.dp))
        Text(
            text = confirmation.title,
            fontSize = 15.sp,
            fontWeight = FontWeight.SemiBold,
            color = SpatialPalette.TextPrimary
        )
        Spacer(Modifier.height(4.dp))
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(8.dp))
                .background(Color(0x99060B14))
                .padding(horizontal = 10.dp, vertical = 6.dp)
        ) {
            Text(
                text = confirmation.commandPreview,
                fontSize = 12.sp,
                color = Color(0xFF93C5FD)
            )
        }
        Spacer(Modifier.height(4.dp))
        Text(
            text = confirmation.impactSummary,
            fontSize = 12.sp,
            color = SpatialPalette.TextSecondary
        )

        Spacer(Modifier.height(10.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
            verticalAlignment = Alignment.CenterVertically
        ) {
            Button(
                modifier = Modifier
                    .weight(1f)
                    .height(40.dp)
                    .spatialHoverEffect()
                    .semantics { contentDescription = "approve_${confirmation.agentId}" },
                colors = ButtonDefaults.buttonColors(
                    containerColor = SpatialPalette.EmeraldCompleted,
                    contentColor = Color(0xFF042F2E)
                ),
                onClick = { onDecision(ConfirmationDecision.APPROVE) }
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_check),
                    contentDescription = null,
                    tint = Color(0xFF042F2E),
                    modifier = Modifier.size(16.dp)
                )
                Spacer(Modifier.width(6.dp))
                Text("允许（右手捏合）", fontSize = 13.sp, fontWeight = FontWeight.Bold)
            }

            Button(
                modifier = Modifier
                    .weight(1f)
                    .height(40.dp)
                    .spatialHoverEffect()
                    .semantics { contentDescription = "reject_${confirmation.agentId}" },
                colors = ButtonDefaults.buttonColors(
                    containerColor = SpatialPalette.CoralFailed.copy(alpha = 0.88f),
                    contentColor = Color.White
                ),
                onClick = { onDecision(ConfirmationDecision.REJECT) }
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_close),
                    contentDescription = null,
                    tint = Color.White,
                    modifier = Modifier.size(16.dp)
                )
                Spacer(Modifier.width(6.dp))
                Text("拒绝（左手捏合）", fontSize = 13.sp, fontWeight = FontWeight.Bold)
            }

            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(10.dp))
                    .background(
                        if (isGazed) SpatialPalette.CyanRunning.copy(alpha = 0.28f)
                        else Color(0x33FFFFFF)
                    )
                    .spatialHoverEffect()
                    .clickable { onFocusGaze() }
                    .padding(horizontal = 12.dp, vertical = 9.dp)
            ) {
                Text(
                    text = if (isGazed) "视线已锁定" else "转头注视",
                    fontSize = 12.sp,
                    fontWeight = FontWeight.SemiBold,
                    color = if (isGazed) SpatialPalette.CyanRunning else SpatialPalette.TextPrimary
                )
            }
        }
    }
}
