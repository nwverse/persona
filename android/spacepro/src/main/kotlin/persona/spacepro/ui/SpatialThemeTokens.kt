package persona.spacepro.ui

import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.spring
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.scale
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.platform.HandController
import com.pico.spatial.ui.platform.HandControllerHapticType
import com.pico.spatial.ui.platform.LocalHandControllerHaptic
import androidx.compose.runtime.remember
import persona.core.contracts.AgentState
import persona.spacepro.R

/**
 * Calm visionOS -> PICO OS 6 Cloud Crystal spatial ergonomics tokens shared across every `:spacepro` container.
 * - Hit targets >= 60 dp (>= 56 dp minimum) for effortless eye-gaze + pinch comfort at ~1.75 m.
 * - Adjacent interactive spacing >= 16 dp; Approve vs Deny / destructive separation >= 24 dp.
 * - Concentric radii: outer WindowRadius (28 dp) - CardInset (12 dp) = CardRadius (16 dp).
 * - Calm micro-OLED typography: >= 17 sp Medium+ body, >= 14 sp Medium metadata.
 */
object SpatialTokens {
    val HitMin = 60.dp
    val CompactHitMin = 56.dp
    val GapMin = 16.dp
    val GapCozy = 12.dp
    val GapRelaxed = 20.dp
    val DestructiveGap = 24.dp
    val WindowRadius = 28.dp
    val CardInset = 12.dp
    val CardRadius = 16.dp
    val ControlRadius = 14.dp
    val PillRadius = 999.dp
    val BodyFontSize = 17.sp
    val MetaFontSize = 14.sp
    val SubTitleFontSize = 18.sp
    val TitleFontSize = 22.sp
    val HeroTitleFontSize = 28.sp
}

/**
 * Purposeful, calm spatial motion tokens matching Apple visionOS & PICO OS 6 spring physics.
 */
object SpatialMotion {
    val GentleSpring = spring<Float>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessLow,
    )

    val SnappySpring = spring<Float>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessMediumLow,
    )

    val OrnamentSlideSpring = spring<IntOffset>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessMediumLow,
    )

    val OrnamentEnter: EnterTransition =
        fadeIn(animationSpec = tween(durationMillis = 220, easing = FastOutSlowInEasing)) +
            slideInVertically(initialOffsetY = { it / 2 }, animationSpec = OrnamentSlideSpring) +
            scaleIn(initialScale = 0.94f, animationSpec = SnappySpring)

    val OrnamentExit: ExitTransition =
        fadeOut(animationSpec = tween(durationMillis = 180, easing = FastOutSlowInEasing)) +
            slideOutVertically(targetOffsetY = { it / 2 }, animationSpec = OrnamentSlideSpring) +
            scaleOut(targetScale = 0.94f, animationSpec = SnappySpring)
}

fun Modifier.spatialHitTarget(): Modifier =
    defaultMinSize(minWidth = SpatialTokens.HitMin, minHeight = SpatialTokens.HitMin)

fun Modifier.spatialCompactHitTarget(): Modifier =
    defaultMinSize(minWidth = SpatialTokens.CompactHitMin, minHeight = SpatialTokens.CompactHitMin)

fun Modifier.spatialIconTarget(): Modifier =
    size(SpatialTokens.HitMin)

/** Subtle translucent glass card border for crisp micro-OLED layer separation without visual noise. */
fun Modifier.glassCardSurface(
    fill: Color = SpatialAccents.NeutralSurface,
    border: Color = SpatialAccents.GlassBorderSubtle,
    radius: Dp = SpatialTokens.CardRadius,
): Modifier = clip(RoundedCornerShape(radius))
    .background(fill)
    .border(width = 1.dp, color = border, shape = RoundedCornerShape(radius))

@Composable
fun SpatialLeadingIcon(
    @DrawableRes drawableRes: Int,
    contentDescription: String? = null,
    tint: Color = Color.Unspecified,
) {
    if (tint == Color.Unspecified) {
        Icon(
            painter = painterResource(drawableRes),
            contentDescription = contentDescription,
            modifier = Modifier.size(20.dp),
        )
    } else {
        Icon(
            painter = painterResource(drawableRes),
            contentDescription = contentDescription,
            modifier = Modifier.size(20.dp),
            tint = tint,
        )
    }
}

@Composable
fun spatialBodyStyle(): TextStyle = PicoTheme.typography.bodyLargeMultiline.copy(
    fontSize = SpatialTokens.BodyFontSize,
    fontWeight = FontWeight.Medium,
    lineHeight = 25.sp,
)

@Composable
fun spatialMetaStyle(): TextStyle = PicoTheme.typography.labelMedium.copy(
    fontSize = SpatialTokens.MetaFontSize,
    fontWeight = FontWeight.Medium,
)

@Composable
fun spatialSubtitleStyle(): TextStyle = PicoTheme.typography.titleMedium.copy(
    fontSize = SpatialTokens.SubTitleFontSize,
    fontWeight = FontWeight.SemiBold,
)

@Composable
fun spatialTitleStyle(): TextStyle = PicoTheme.typography.titleLarge.copy(
    fontSize = SpatialTokens.TitleFontSize,
    fontWeight = FontWeight.SemiBold,
)

@Composable
fun spatialHeroTitleStyle(): TextStyle = PicoTheme.typography.titleLarge.copy(
    fontSize = SpatialTokens.HeroTitleFontSize,
    fontWeight = FontWeight.SemiBold,
    lineHeight = 34.sp,
)

/**
 * Semantic accent tokens layered cleanly onto PICO OS 6 Cloud Crystal (`PicoTheme`).
 * Approvals and Needs You use calm amber attention accents rather than error red (CE-005 / Persona color hierarchy).
 */
object SpatialAccents {
    val AttentionAmber = Color(0xFFF59E0B)
    val AttentionAmberContainer = Color(0x33F59E0B)
    val AttentionAmberBorder = Color(0x66F59E0B)
    val WorkingGreen = Color(0xFF34D399)
    val WorkingGreenContainer = Color(0x2E34D399)
    val ConnectedEmeraldText = Color(0xFF0F7A47)
    val UnreadBlue = Color(0xFF60A5FA)
    val UnreadBlueContainer = Color(0x2E60A5FA)
    val OrbIndigo = Color(0xFF818CF8)
    val OrbCyan = Color(0xFF38BDF8)
    val NeutralSurface = Color(0x1CFFFFFF)
    val NeutralSurfaceSoft = Color(0x12FFFFFF)
    val SelectedSurface = Color(0x2EFFFFFF)
    val GlassBorderSubtle = Color(0x22FFFFFF)
    val GlassBorderElevated = Color(0x38FFFFFF)
    val OrnamentGlassSurface = Color(0xD9141923)
    val OrnamentOnDark = Color(0xFFF4F7FC)
    val OrnamentOnAmber = Color(0xFF0F172A)
    val UserBubbleSurface = Color(0x383B82F6)
    val TerminalSurface = Color(0xD9090D16)
    val TerminalText = Color(0xFFE2E8F0)
    val TerminalPrompt = Color(0xFF38BDF8)
    val DangerRed = Color(0xFFEF4444)
    val DangerContainer = Color(0x33EF4444)
}

/**
 * Calm animated status dot: pulses softly for active states (`Working` / `NeedsYou`) without distraction.
 */
@Composable
fun PulsingStatusDot(
    color: Color,
    pulsing: Boolean,
    size: Dp = 10.dp,
    modifier: Modifier = Modifier,
) {
    if (!pulsing) {
        Box(
            modifier = modifier
                .size(size)
                .clip(CircleShape)
                .background(color),
        )
        return
    }
    val infinite = rememberInfiniteTransition(label = "status_dot")
    val ringScale by infinite.animateFloat(
        initialValue = 1f,
        targetValue = 1.95f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1500, easing = FastOutSlowInEasing),
            repeatMode = RepeatMode.Restart,
        ),
        label = "ring_scale",
    )
    val ringAlpha by infinite.animateFloat(
        initialValue = 0.55f,
        targetValue = 0f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1500, easing = FastOutSlowInEasing),
            repeatMode = RepeatMode.Restart,
        ),
        label = "ring_alpha",
    )
    Box(
        modifier = modifier.size(size * 2),
        contentAlignment = Alignment.Center,
    ) {
        Box(
            modifier = Modifier
                .size(size)
                .scale(ringScale)
                .clip(CircleShape)
                .background(color.copy(alpha = ringAlpha)),
        )
        Box(
            modifier = Modifier
                .size(size)
                .clip(CircleShape)
                .background(color),
        )
    }
}

@Composable
fun agentStateColor(state: AgentState): Color = when (state) {
    AgentState.NeedsYou -> SpatialAccents.AttentionAmber
    AgentState.Working -> SpatialAccents.WorkingGreen
    AgentState.Unread -> SpatialAccents.UnreadBlue
    AgentState.Idle -> PicoTheme.colorScheme.labelTertiary
    AgentState.Offline -> PicoTheme.colorScheme.labelQuaternary
    AgentState.Unknown -> PicoTheme.colorScheme.labelQuaternary
}

@StringRes
fun agentStateLabelRes(state: AgentState): Int = when (state) {
    AgentState.NeedsYou -> R.string.spacepro_state_needs_you
    AgentState.Working -> R.string.spacepro_state_working
    AgentState.Unread -> R.string.spacepro_state_unread
    AgentState.Idle -> R.string.spacepro_state_seen
    AgentState.Offline -> R.string.spacepro_state_offline
    AgentState.Unknown -> R.string.spacepro_state_unknown
}

@Composable
fun interactionKindLabel(kind: String): String = stringResource(
    when (kind) {
        "permission" -> R.string.spacepro_request_kind_permission
        "plan" -> R.string.spacepro_request_kind_plan
        "question" -> R.string.spacepro_request_kind_question
        "screen" -> R.string.spacepro_request_kind_screen
        else -> R.string.spacepro_request_kind_other
    },
)

/** Formats large token counts compactly (e.g. 12.4K, 1.8M, 10.4B) for calm spatial summaries. */
fun formatCompactTokens(tokens: Long): String = when {
    tokens >= 1_000_000_000L -> String.format(java.util.Locale.US, "%.1fB", tokens / 1_000_000_000.0)
    tokens >= 1_000_000L -> String.format(java.util.Locale.US, "%.1fM", tokens / 1_000_000.0)
    tokens >= 1_000L -> String.format(java.util.Locale.US, "%.1fK", tokens / 1_000.0)
    else -> tokens.toString()
}

/**
 * Crisp 6DoF controller tactile confirmation for explicit high-intent actions
 * (Needs You Approve / Voice Orb Send). Never invoked on hover (zero hover buzz).
 */
@Composable
fun rememberSpatialConfirmHaptic(): () -> Unit {
    val haptic = LocalHandControllerHaptic.current
    return remember(haptic) {
        {
            try {
                haptic.feedback(HandControllerHapticType.Press, HandController.Right)
                haptic.feedback(HandControllerHapticType.Press, HandController.Left)
            } catch (_: Throwable) {
                // Non-spatial preview hosts without controller haptics degrade silently.
            }
        }
    }
}

/** Maps canonical core/hub error codes (or fallback text) to localized string resources. */
@Composable
fun localizedNotice(raw: String): String {
    val trimmed = raw.trim()
    val resId = coreOrHubErrorRes(trimmed.lowercase())
    return if (resId != null) stringResource(resId) else trimmed
}

@StringRes
private fun coreOrHubErrorRes(lower: String): Int? = when (lower) {
    "core_err_start_rejected" -> R.string.spacepro_err_core_start_rejected
    "core_err_api_no_gpu" -> R.string.spacepro_err_core_api_no_gpu
    "core_err_api_overloaded" -> R.string.spacepro_err_core_api_overloaded
    "core_err_api_login" -> R.string.spacepro_err_core_api_login
    "core_err_api_rate_limited" -> R.string.spacepro_err_core_api_rate_limited
    "core_err_api_timeout" -> R.string.spacepro_err_core_api_timeout
    "core_err_api_connection" -> R.string.spacepro_err_core_api_connection
    "core_err_api_bad_request" -> R.string.spacepro_err_core_api_bad_request
    "core_err_api_unavailable" -> R.string.spacepro_err_core_api_unavailable
    "core_err_api_failed" -> R.string.spacepro_err_core_api_failed
    "core_err_request_expired" -> R.string.spacepro_err_core_request_expired
    "hub_err_connection_refused" -> R.string.spacepro_err_hub_connection_refused
    "hub_err_address_not_found" -> R.string.spacepro_err_hub_address_not_found
    "hub_err_unreachable" -> R.string.spacepro_err_hub_unreachable
    "hub_err_timeout" -> R.string.spacepro_err_hub_timeout
    "hub_err_certificate_mismatch" -> R.string.spacepro_err_hub_certificate_mismatch
    "hub_err_pairing_expired" -> R.string.spacepro_err_hub_pairing_expired
    "hub_err_hub_mismatch" -> R.string.spacepro_err_hub_hub_mismatch
    "hub_err_tls_required" -> R.string.spacepro_err_hub_tls_required
    "hub_err_incompatible" -> R.string.spacepro_err_hub_incompatible
    "hub_err_local_network_permission" -> R.string.spacepro_err_hub_local_network_permission
    "hub_err_no_network" -> R.string.spacepro_err_hub_no_network
    "hub_err_rate_limited" -> R.string.spacepro_err_hub_rate_limited
    "hub_err_access_rejected" -> R.string.spacepro_err_hub_access_rejected
    "hub_err_server" -> R.string.spacepro_err_hub_server
    "hub_err_protocol" -> R.string.spacepro_err_hub_protocol
    "hub_err_transport" -> R.string.spacepro_err_hub_transport
    else -> null
}

/** Maps core pairing, OPAQUE password-login, and network/TLS errors to friendly localized copy. */
@Composable
fun localizedPairingError(rawCode: String): String {
    val lower = rawCode.trim().lowercase()
    coreOrHubErrorRes(lower)?.let { return stringResource(it) }
    return when {
        lower == "invalid_input" -> stringResource(R.string.spacepro_settings_pair_invalid)
        lower == "invalid_https_address" -> stringResource(R.string.spacepro_pair_error_https_required)
        lower == "invalid_hub_endpoint" -> stringResource(R.string.spacepro_pair_error_invalid_endpoint)
        lower == "secure_storage_unavailable" -> stringResource(R.string.spacepro_pair_error_storage_unavailable)
        lower == "password_login_in_progress" -> stringResource(R.string.spacepro_pair_error_password_in_progress)
        lower == "password_login_unavailable" -> stringResource(R.string.spacepro_pair_error_password_unavailable)
        lower == "password_login_disabled" -> stringResource(R.string.spacepro_pair_error_password_disabled)
        lower == "password_login_invalid_code" -> stringResource(R.string.spacepro_pair_error_password_invalid_code)
        lower == "password_login_expired" -> stringResource(R.string.spacepro_pair_error_password_expired)
        lower == "password_login_certificate" -> stringResource(R.string.spacepro_pair_error_password_cert)
        lower == "password_login_protocol" -> stringResource(R.string.spacepro_pair_error_password_protocol)
        lower.startsWith("password_login_") -> stringResource(R.string.spacepro_pair_error_password_failed)
        lower.contains("timeout") || lower.contains("timed out") ->
            stringResource(R.string.spacepro_pair_error_timeout)
        lower.contains("ssl") || lower.contains("tls") || lower.contains("certificate") || lower.contains("pin") ->
            stringResource(R.string.spacepro_pair_error_tls)
        lower.contains("401") || lower.contains("403") || lower.contains("unauthorized") || lower.contains("invalid token") ->
            stringResource(R.string.spacepro_pair_error_unauthorized)
        lower.contains("connect") || lower.contains("unknownhost") || lower.contains("refused") || lower.contains("unreachable") || lower.contains("route to host") || lower.contains("socket") ->
            stringResource(R.string.spacepro_pair_error_unreachable)
        else -> stringResource(R.string.spacepro_settings_pair_failed, rawCode)
    }
}

/** Maps core SpaceProVoiceEngine error codes to localized user-facing copy (never raw snake_case). */
@Composable
fun localizedVoiceError(rawCode: String?): String = when (rawCode) {
    "record_audio_permission_required" -> stringResource(R.string.spacepro_voice_error_permission_required)
    "record_audio_permission_denied" -> stringResource(R.string.spacepro_voice_error_permission_denied)
    "audio_record_init_failed" -> stringResource(R.string.spacepro_voice_error_mic_init)
    "audio_record_failed" -> stringResource(R.string.spacepro_voice_error_mic_read)
    null, "" -> stringResource(R.string.spacepro_voice_error_generic)
    else -> if (rawCode.all { it.isLowerCase() || it.isDigit() || it == '_' }) {
        stringResource(R.string.spacepro_voice_error_generic)
    } else {
        rawCode
    }
}
