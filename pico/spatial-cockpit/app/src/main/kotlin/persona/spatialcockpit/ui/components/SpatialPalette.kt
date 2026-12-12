package persona.spatialcockpit.ui.components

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
import androidx.compose.foundation.layout.heightIn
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
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import persona.spatialcockpit.R
import persona.spatialcockpit.domain.model.AgentStatus
import persona.spatialcockpit.domain.model.ConfirmationDecision
import persona.spatialcockpit.domain.model.PendingConfirmation
import persona.spatialcockpit.domain.model.RiskLevel
import com.pico.spatial.core.math.Color4
import com.pico.spatial.ui.design.Badge
import com.pico.spatial.ui.design.BadgeDefaults
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect

/**
 * Colours and sizes for dark glass panels read at about 1.75 m in a headset.
 *
 * Every text colour here keeps a WCAG AA contrast of at least 4.5:1 on the glass backgrounds (including the amber
 * confirmation tint), and every filled button keeps 4.5:1 between its label and its fill.
 */
object SpatialPalette {
    // Slightly more opaque than the prototype so text stays readable over bright passthrough in the MR stage.
    val DeepSpaceBg = Color(0xE60B1221)
    val GlassCardBg = Color(0xCC131E33)
    val GlassCardElevated = Color(0xE01A2842)
    val GlassBorder = Color(0x3894A3B8)

    val CyanRunning = Color(0xFF38BDF8)
    val AmberWaiting = Color(0xFFFBBF24)
    val AmberWaitingBg = Color(0x3DF59E0B)
    val EmeraldCompleted = Color(0xFF34D399)
    val CoralFailed = Color(0xFFF87171)

    /** Coral for text and icons: plain [CoralFailed] falls below 4.5:1 on the amber confirmation tint. */
    val CoralText = Color(0xFFFCA5A5)
    val VioletAccent = Color(0xFFA78BFA)
    val OrchidAccent = Color(0xFFC084FC)
    val TealAccent = Color(0xFF2DD4BF)
    val GazeHighlight = Color(0xFFFFF59D)

    val TextPrimary = Color(0xFFF8FAFC)
    val TextSecondary = Color(0xFFCBD5E1)
    val TextMuted = Color(0xFF94A3B8)

    /** Dark ink for labels on bright fills (emerald, cyan, amber): above 7:1 on each. */
    val InkOnBright = Color(0xFF061325)

    /** The one filled call to action of a panel when it is not an approval (white label, 6.3:1). */
    val PrimaryFill = Color(0xFF4F46E5)

    /** Neutral filled buttons (white label, above 7:1). */
    val NeutralFill = Color(0xFF1E293B)
    val NeutralStrongFill = Color(0xFF475569)

    /** Tinted (tonal) button fill: accent text on the accent at this alpha stays above 4.5:1 on every glass layer. */
    const val TONAL_ALPHA = 0.16f

    /** Interaction sizes from the repository's PICO guidance (gaze + pinch at about 1.75 m). */
    val HitMin = 60.dp
    val DestructiveGap = 24.dp

    fun statusColor(status: AgentStatus): Color = when (status) {
        AgentStatus.RUNNING -> CyanRunning
        AgentStatus.WAITING_CONFIRMATION -> AmberWaiting
        AgentStatus.COMPLETED -> EmeraldCompleted
        AgentStatus.FAILED -> CoralFailed
    }

    /** [statusColor] for text on tinted glass. */
    fun statusTextColor(status: AgentStatus): Color =
        if (status == AgentStatus.FAILED) CoralText else statusColor(status)

    fun statusColor4(status: AgentStatus): Color4 = when (status) {
        AgentStatus.RUNNING -> Color4(0.18f, 0.75f, 0.98f, 1.0f)
        AgentStatus.WAITING_CONFIRMATION -> Color4(1.0f, 0.72f, 0.12f, 1.0f)
        AgentStatus.COMPLETED -> Color4(0.20f, 0.84f, 0.58f, 1.0f)
        AgentStatus.FAILED -> Color4(0.97f, 0.35f, 0.38f, 1.0f)
    }

    fun riskColor(risk: RiskLevel): Color = when (risk) {
        RiskLevel.LOW -> CyanRunning
        RiskLevel.MEDIUM -> AmberWaiting
        RiskLevel.HIGH -> CoralText
    }
}

/** A tinted button: [accent] at [SpatialPalette.TONAL_ALPHA] behind a label in [content]. */
@Composable
fun tonalButtonColors(accent: Color, content: Color = accent) = ButtonDefaults.buttonColors(
    containerColor = accent.copy(alpha = SpatialPalette.TONAL_ALPHA),
    contentColor = content
)

/**
 * Buttons on the system Toolbar: its glass is light, so a translucent tonal fill leaves an accent label unreadable
 * (about 1.5:1 measured on the emulator). An opaque slate fill keeps every accent label above 4.5:1.
 */
@Composable
fun toolbarButtonColors(accent: Color) = ButtonDefaults.buttonColors(
    containerColor = SpatialPalette.NeutralFill,
    contentColor = accent
)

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
    val color = SpatialPalette.statusTextColor(status)
    Badge(
        badgeColor = BadgeDefaults.badgeColors(
            backgroundColor = SpatialPalette.statusColor(status).copy(alpha = SpatialPalette.TONAL_ALPHA),
            contentColor = color
        ),
        radius = 14.dp,
        contentPadding = PaddingValues(horizontal = 12.dp, vertical = 6.dp)
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            StatusOrbDot(status = status, modifier = Modifier.size(10.dp))
            Spacer(Modifier.width(6.dp))
            Text(
                text = status.label.resolve(),
                fontSize = 14.sp,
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
    modifier: Modifier = Modifier,
    /** For the 360 dp Needs You subwindow: no button icons and no pinch hint, so both labels fit on one line. */
    compact: Boolean = false
) {
    val borderCol = if (isGazed) Color(0xFFFFE082) else SpatialPalette.AmberWaiting
    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(16.dp))
            .background(SpatialPalette.AmberWaitingBg)
            .border(if (isGazed) 2.dp else 1.dp, borderCol, RoundedCornerShape(16.dp))
            .padding(16.dp)
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Row(
                modifier = Modifier.weight(1f),
                verticalAlignment = Alignment.CenterVertically
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_alert),
                    contentDescription = null,
                    tint = SpatialPalette.AmberWaiting,
                    modifier = Modifier.size(20.dp)
                )
                Spacer(Modifier.width(8.dp))
                Text(
                    text = stringResource(
                        R.string.ui_joined_pair,
                        confirmation.agentName,
                        confirmation.direction.resolve()
                    ),
                    fontSize = 17.sp,
                    fontWeight = FontWeight.Bold,
                    color = SpatialPalette.AmberWaiting
                )
            }
            Spacer(Modifier.width(12.dp))
            Text(
                text = stringResource(
                    R.string.ui_waiting_seconds_risk,
                    confirmation.waitingSeconds,
                    confirmation.riskLevel.label.resolve()
                ),
                fontSize = 14.sp,
                fontWeight = FontWeight.Medium,
                color = SpatialPalette.riskColor(confirmation.riskLevel)
            )
        }

        Spacer(Modifier.height(8.dp))
        Text(
            text = confirmation.title.resolve(),
            fontSize = 17.sp,
            fontWeight = FontWeight.SemiBold,
            color = SpatialPalette.TextPrimary
        )
        Spacer(Modifier.height(6.dp))
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(10.dp))
                .background(Color(0x99060B14))
                .padding(horizontal = 12.dp, vertical = 8.dp)
        ) {
            // The exact command is shown verbatim, never translated.
            Text(
                text = confirmation.commandPreview,
                fontSize = 15.sp,
                color = Color(0xFF93C5FD)
            )
        }
        Spacer(Modifier.height(6.dp))
        Text(
            text = confirmation.impactSummary.resolve(),
            fontSize = 15.sp,
            color = SpatialPalette.TextSecondary
        )

        Spacer(Modifier.height(12.dp))
        // One filled call to action (approve); reject is tinted and kept DestructiveGap away from it.
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialPalette.DestructiveGap),
            verticalAlignment = Alignment.CenterVertically
        ) {
            Button(
                modifier = Modifier
                    .weight(1f)
                    .heightIn(min = SpatialPalette.HitMin)
                    .spatialHoverEffect()
                    .testTag("approve_${confirmation.agentId}"),
                colors = ButtonDefaults.buttonColors(
                    containerColor = SpatialPalette.EmeraldCompleted,
                    contentColor = SpatialPalette.InkOnBright
                ),
                onClick = { onDecision(ConfirmationDecision.APPROVE) }
            ) {
                if (!compact) {
                    Icon(
                        painter = painterResource(R.drawable.ic_check),
                        contentDescription = null,
                        tint = SpatialPalette.InkOnBright,
                        modifier = Modifier.size(20.dp)
                    )
                    Spacer(Modifier.width(8.dp))
                }
                Text(stringResource(R.string.ui_approve), fontSize = 17.sp, fontWeight = FontWeight.Bold)
            }

            Button(
                modifier = Modifier
                    .weight(1f)
                    .heightIn(min = SpatialPalette.HitMin)
                    .spatialHoverEffect()
                    .testTag("reject_${confirmation.agentId}"),
                colors = tonalButtonColors(SpatialPalette.CoralFailed, SpatialPalette.CoralText),
                onClick = { onDecision(ConfirmationDecision.REJECT) }
            ) {
                if (!compact) {
                    Icon(
                        painter = painterResource(R.drawable.ic_close),
                        contentDescription = null,
                        tint = SpatialPalette.CoralText,
                        modifier = Modifier.size(20.dp)
                    )
                    Spacer(Modifier.width(8.dp))
                }
                Text(stringResource(R.string.ui_reject), fontSize = 17.sp, fontWeight = FontWeight.Bold)
            }
        }

        Spacer(Modifier.height(10.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalAlignment = Alignment.CenterVertically
        ) {
            if (compact) {
                Spacer(Modifier.weight(1f))
            } else {
                Text(
                    text = stringResource(R.string.ui_pinch_hint),
                    fontSize = 14.sp,
                    color = SpatialPalette.TextSecondary,
                    modifier = Modifier.weight(1f)
                )
            }
            Box(
                modifier = Modifier
                    .heightIn(min = SpatialPalette.HitMin)
                    .clip(RoundedCornerShape(12.dp))
                    .background(
                        if (isGazed) SpatialPalette.CyanRunning.copy(alpha = 0.28f)
                        else Color(0x33FFFFFF)
                    )
                    .spatialHoverEffect()
                    .clickable { onFocusGaze() }
                    .padding(horizontal = 16.dp),
                contentAlignment = Alignment.Center
            ) {
                Text(
                    text = stringResource(if (isGazed) R.string.ui_gaze_locked else R.string.ui_look_at_agent),
                    fontSize = 16.sp,
                    fontWeight = FontWeight.SemiBold,
                    // Primary text on both fills: cyan on the cyan tint drops to about 3:1.
                    color = SpatialPalette.TextPrimary
                )
            }
        }
    }
}
