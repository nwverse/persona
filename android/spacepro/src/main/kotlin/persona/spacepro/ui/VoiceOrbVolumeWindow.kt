package persona.spacepro.ui

import android.os.Build
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.core.ecs.ModelEntity
import com.pico.spatial.core.ecs.TransformComponent
import com.pico.spatial.core.ecs.resource.BlendingMode
import com.pico.spatial.core.ecs.resource.MeshResource
import com.pico.spatial.core.ecs.resource.UnlitMaterial
import com.pico.spatial.core.math.Color4
import com.pico.spatial.core.math.Vector3
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.content.SpatialView
import com.pico.spatial.ui.foundation.effect3d.scale3D
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.foundation.layout.Box3D
import com.pico.spatial.ui.foundation.layout.DepthAlignment
import com.pico.spatial.ui.foundation.layout.offset
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.roundToInt
import kotlin.math.sin

/**
 * Volumetric Spatial 3D Voice Orb container (`Form.Volumetric`, `persona_voice_orb_window`).
 * Pulses live with `SpaceProVoiceEngine`'s real 16kHz PCM `AudioRecord` RMS amplitude & 16-band spectrum,
 * renders a true Z-layered 3D volumetric orb (real PICO `SpatialView` sphere core + multi-plane
 * `Box3D` luminous halo), displays the live speech transcript ribbon, and provides 1-pinch
 * Listen / Send / Interrupt controls with crisp 6DoF tactile confirmation.
 */
@Composable
fun VoiceOrbVolumeWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val state by controller.state.collectAsState()
    val baseContext = LocalContext.current
    DisposableEffect(controller, baseContext) {
        onDispose { controller.cancelVoice(baseContext) }
    }
    val localizedContext = remember(baseContext, state.selectedLanguageTag) {
        SpatialLocale.wrapContext(baseContext, state.selectedLanguageTag)
    }

    CompositionLocalProvider(LocalContext provides localizedContext) {
        val context = LocalContext.current
        val voice = state.voiceState
        val recognition = state.voiceOrb
        val confirmHaptic = rememberSpatialConfirmHaptic()

        // Smooth exponential RMS damping (fast attack, calm release) + no-bounce spring physics.
        var dampedRms by remember { mutableFloatStateOf(0f) }
        LaunchedEffect(voice.rmsAmplitude, voice.isListening) {
            val target = if (voice.isListening) voice.rmsAmplitude.coerceIn(0f, 1f) else 0f
            val alpha = if (target > dampedRms) 0.42f else 0.18f
            dampedRms = dampedRms + (target - dampedRms) * alpha
        }
        val smoothRms by animateFloatAsState(
            targetValue = dampedRms,
            animationSpec = SpatialMotion.SnappySpring,
            label = "voice_rms_spring",
        )

        Box(
            modifier = modifier
                .fillMaxSize()
                .padding(20.dp),
            contentAlignment = Alignment.Center,
        ) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .glassCardSurface(
                        fill = SpatialAccents.OrnamentGlassSurface,
                        border = if (voice.isListening) SpatialAccents.OrbCyan.copy(alpha = 0.5f) else SpatialAccents.GlassBorderElevated,
                        radius = SpatialTokens.WindowRadius,
                    )
                    .padding(horizontal = 24.dp, vertical = 22.dp),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                // Volumetric 3D Audio-Reactive Orb
                VolumetricAudioOrb(
                    voice = voice,
                    smoothRms = smoothRms,
                    onTapOrb = {
                        if (voice.permissionRequired || voice.status == VoiceCaptureStatus.PermissionRequired) {
                            controller.requestRecordAudioPermission(context)
                        } else {
                            controller.toggleVoiceListening(context)
                        }
                    },
                )

                // Status Title + AEC / Live Mic Readout
                Column(
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    val statusTitle = when (voice.status) {
                        VoiceCaptureStatus.Listening -> stringResource(R.string.spacepro_voice_orb_listening_title)
                        VoiceCaptureStatus.Processing -> stringResource(R.string.spacepro_voice_orb_processing_title)
                        VoiceCaptureStatus.PermissionRequired -> stringResource(R.string.spacepro_voice_orb_permission_title)
                        VoiceCaptureStatus.Error, VoiceCaptureStatus.Idle -> stringResource(R.string.spacepro_voice_orb_ready_title)
                    }
                    Text(
                        text = statusTitle,
                        style = spatialTitleStyle(),
                        color = when (voice.status) {
                            VoiceCaptureStatus.Listening -> SpatialAccents.OrbCyan
                            VoiceCaptureStatus.Processing -> SpatialAccents.AttentionAmber
                            VoiceCaptureStatus.Error -> SpatialAccents.DangerRed
                            else -> PicoTheme.colorScheme.labelPrimary
                        },
                        maxLines = 1,
                    )

                    val micLevelPct = (smoothRms * 100f).roundToInt().coerceIn(0, 100)
                    val statusMeta = when {
                        voice.status == VoiceCaptureStatus.PermissionRequired ->
                            stringResource(R.string.spacepro_voice_orb_permission_desc)
                        recognition is RecognitionState.Unavailable -> stringResource(
                            when (recognition.reason) {
                                RecognitionState.Reason.Permission -> R.string.spacepro_voice_orb_permission_denied
                                RecognitionState.Reason.NotConnected -> R.string.spacepro_voice_orb_not_connected
                                RecognitionState.Reason.Recognizer -> R.string.spacepro_voice_orb_unavailable
                            },
                        )
                        voice.status == VoiceCaptureStatus.Error ->
                            localizedVoiceError(voice.errorMessage)
                        recognition is RecognitionState.Error ->
                            stringResource(R.string.spacepro_voice_orb_error)
                        voice.isListening && voice.aecAttached ->
                            "${stringResource(R.string.spacepro_voice_orb_mic_live, micLevelPct)} · ${stringResource(R.string.spacepro_voice_orb_aec_active)}"
                        voice.isListening ->
                            stringResource(R.string.spacepro_voice_orb_mic_live, micLevelPct)
                        else -> stringResource(R.string.spacepro_voice_orb_speak_hint)
                    }
                    Text(
                        text = statusMeta,
                        style = spatialMetaStyle(),
                        color = if (voice.status == VoiceCaptureStatus.Error) SpatialAccents.DangerRed else PicoTheme.colorScheme.labelSecondary,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }

                // Live 16-band Audio Waveform Ribbon driven by real PCM bands + RMS
                LiveSpeechWaveformRibbon(
                    bands = voice.waveformBands,
                    isListening = voice.isListening,
                    smoothRms = smoothRms,
                    isSpeechDetected = voice.isSpeechDetected,
                )

                // Live Transcript Glass Ribbon
                val transcript = voice.activeTranscript
                AnimatedVisibility(
                    visible = transcript.isNotBlank(),
                    enter = fadeIn(),
                    exit = fadeOut(),
                ) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .glassCardSurface(
                                fill = SpatialAccents.NeutralSurface,
                                border = SpatialAccents.GlassBorderSubtle,
                                radius = SpatialTokens.CardRadius,
                            )
                            .padding(horizontal = 16.dp, vertical = 12.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Text(
                            text = transcript,
                            style = spatialBodyStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 3,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                    }
                }

                // Controls: Permission CTA OR 1-pinch Listen / Send / Interrupt
                if (voice.permissionRequired || voice.status == VoiceCaptureStatus.PermissionRequired) {
                    Button(
                        onClick = { controller.requestRecordAudioPermission(context) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = PicoTheme.colorScheme.fillPrimary,
                            contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                        ),
                        leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_voice) },
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_voice_orb_grant_permission),
                            style = spatialBodyStyle(),
                            maxLines = 1,
                        )
                    }
                } else {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.Center,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        // Primary 1-pinch Send (when transcript ready) or Listen/Stop toggle
                        if (transcript.isNotBlank()) {
                            Button(
                                onClick = {
                                    confirmHaptic()
                                    controller.sendVoiceTranscript()
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = PicoTheme.colorScheme.fillPrimary,
                                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                                ),
                                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_send) },
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_voice_orb_send),
                                    style = spatialBodyStyle(),
                                    maxLines = 1,
                                )
                            }
                            Spacer(modifier = Modifier.width(SpatialTokens.GapMin))
                            Button(
                                onClick = { controller.toggleVoiceListening(context) },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                            ) {
                                Text(
                                    text = stringResource(
                                        if (voice.isListening) R.string.spacepro_voice_orb_stop
                                        else R.string.spacepro_voice_orb_listen,
                                    ),
                                    style = spatialBodyStyle(),
                                    maxLines = 1,
                                )
                            }
                        } else {
                            Button(
                                onClick = { controller.toggleVoiceListening(context) },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = if (voice.isListening) SpatialAccents.AttentionAmber else PicoTheme.colorScheme.fillPrimary,
                                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                                ),
                                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_voice) },
                            ) {
                                Text(
                                    text = stringResource(
                                        if (voice.isListening) R.string.spacepro_voice_orb_stop
                                        else R.string.spacepro_voice_orb_listen,
                                    ),
                                    style = spatialBodyStyle(),
                                    maxLines = 1,
                                )
                            }
                        }

                        // Separated (>=24dp) 1-pinch Interrupt control
                        Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap))
                        Button(
                            onClick = { controller.interruptVoiceOrAssistant() },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = SpatialAccents.DangerContainer,
                                contentColor = SpatialAccents.DangerRed,
                            ),
                            leadingIcon = {
                                SpatialLeadingIcon(R.drawable.ic_spacepro_stop, tint = SpatialAccents.DangerRed)
                            },
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_voice_orb_interrupt),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                }
                if (voice.status == VoiceCaptureStatus.Idle && transcript.isBlank()) {
                    val statusPrompt = stringResource(R.string.spacepro_voice_prompt_status)
                    val summaryPrompt = stringResource(R.string.spacepro_voice_prompt_summary)
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        Button(
                            onClick = { controller.dispatchQuickVoicePrompt(context, statusPrompt) },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                        ) {
                            Text(stringResource(R.string.spacepro_state_needs_you), style = spatialMetaStyle())
                        }
                        Button(
                            onClick = { controller.dispatchQuickVoicePrompt(context, summaryPrompt) },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                        ) {
                            Text(stringResource(R.string.spacepro_nav_agents), style = spatialMetaStyle())
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun VolumetricAudioOrb(
    voice: VoiceOrbState,
    smoothRms: Float,
    onTapOrb: () -> Unit,
) {
    val infinite = rememberInfiniteTransition(label = "voice_orb_motion")
    val phaseRad by infinite.animateFloat(
        initialValue = 0f,
        targetValue = (2.0 * PI).toFloat(),
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 4800, easing = LinearEasing),
            repeatMode = RepeatMode.Restart,
        ),
        label = "orb_phase",
    )
    val idleBreath by infinite.animateFloat(
        initialValue = 0f,
        targetValue = 1f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 2200, easing = FastOutSlowInEasing),
            repeatMode = RepeatMode.Reverse,
        ),
        label = "orb_breath",
    )

    val coreColor = when {
        voice.status == VoiceCaptureStatus.Error -> SpatialAccents.DangerRed
        voice.status == VoiceCaptureStatus.Processing -> SpatialAccents.AttentionAmber
        voice.isListening && voice.isSpeechDetected -> SpatialAccents.OrbCyan
        voice.isListening -> SpatialAccents.WorkingGreen
        else -> SpatialAccents.OrbIndigo
    }
    val secondaryColor = when {
        voice.isListening -> SpatialAccents.OrbIndigo
        else -> SpatialAccents.UnreadBlue
    }
    val orbScale = 1f + if (voice.isListening) smoothRms * 0.28f else idleBreath * 0.05f

    val isPicoDevice = remember {
        Build.MANUFACTURER.contains("pico", ignoreCase = true) ||
            Build.BRAND.contains("pico", ignoreCase = true)
    }

    Box3D(
        modifier = Modifier
            .size(168.dp)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = onTapOrb),
        depthAlignment = DepthAlignment.DepthCenter,
    ) {
        // Real 3D SpatialView sphere core on PICO Space Pro hardware
        if (isPicoDevice) {
            SpatialOrb3DCore(
                scale = orbScale,
                isListening = voice.isListening,
                isSpeechDetected = voice.isSpeechDetected,
                modifier = Modifier.size(144.dp),
            )
        }

        // Back Z-depth volumetric glow plane (-24dp Z)
        Canvas(
            modifier = Modifier
                .size(168.dp)
                .offset(z = (-24).dp)
                .scale3D(orbScale),
        ) {
            val center = Offset(size.width / 2f, size.height / 2f)
            val maxR = size.minDimension / 2f
            drawCircle(
                brush = Brush.radialGradient(
                    colors = listOf(
                        coreColor.copy(alpha = 0.42f + smoothRms * 0.34f),
                        secondaryColor.copy(alpha = 0.22f + smoothRms * 0.22f),
                        Color.Transparent,
                    ),
                    center = center,
                    radius = maxR,
                ),
                radius = maxR,
                center = center,
            )
        }

        // Mid Z-depth harmonic orbital rings & glowing crystalline sphere (0dp Z)
        Canvas(
            modifier = Modifier
                .size(152.dp)
                .scale3D(orbScale),
        ) {
            val center = Offset(size.width / 2f, size.height / 2f)
            val baseR = size.minDimension * 0.31f
            val dynamicR = baseR * (1f + smoothRms * 0.24f)

            // Outer harmonic energy rings modulated by phase + real RMS
            for (ringIdx in 0..2) {
                val ringOffset = phaseRad + ringIdx * 2.1f
                val wobble = sin(ringOffset) * (2.5f + smoothRms * 8f)
                val ringRadius = dynamicR + 12.dp.toPx() + ringIdx * 8.dp.toPx() + wobble
                val alpha = (0.36f - ringIdx * 0.09f + smoothRms * 0.28f).coerceIn(0.08f, 0.72f)
                drawCircle(
                    color = if (ringIdx % 2 == 0) coreColor.copy(alpha = alpha) else secondaryColor.copy(alpha = alpha),
                    radius = ringRadius.coerceAtMost(size.minDimension * 0.48f),
                    center = center,
                    style = Stroke(width = (2.2f - ringIdx * 0.4f).dp.toPx(), cap = StrokeCap.Round),
                )
            }

            // Luminous inner volumetric sphere with off-center specular highlight
            val highlightOffset = Offset(
                x = center.x - dynamicR * 0.28f + cos(phaseRad) * 4f,
                y = center.y - dynamicR * 0.30f + sin(phaseRad) * 4f,
            )
            drawCircle(
                brush = Brush.radialGradient(
                    colors = listOf(
                        Color.White.copy(alpha = 0.85f),
                        coreColor.copy(alpha = 0.90f),
                        secondaryColor.copy(alpha = 0.72f),
                        Color(0x55121826),
                    ),
                    center = highlightOffset,
                    radius = dynamicR * 1.35f,
                ),
                radius = dynamicR,
                center = center,
            )
        }

        // Front Z-depth floating tactile mic emblem (+22dp Z)
        Box(
            modifier = Modifier
                .size(64.dp)
                .offset(z = 22.dp)
                .clip(CircleShape)
                .background(Color(0x360A0F1A)),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_voice),
                contentDescription = stringResource(R.string.spacepro_voice_orb_title),
                modifier = Modifier.size(28.dp),
                tint = Color.White,
            )
        }
    }
}

/**
 * Hardware 3D ECS volumetric sphere rendered inside PICO Spatial SDK's `SpatialView`,
 * dynamically scaled & tinted with live microphone RMS on Space Pro hardware.
 */
@Composable
private fun SpatialOrb3DCore(
    scale: Float,
    isListening: Boolean,
    isSpeechDetected: Boolean,
    modifier: Modifier = Modifier,
) {
    var coreEntity by remember { mutableStateOf<ModelEntity?>(null) }
    var coreMaterial by remember { mutableStateOf<UnlitMaterial?>(null) }

    SpatialView(
        modifier = modifier,
        update = { _, _ ->
            try {
                val entity = coreEntity
                if (entity != null) {
                    val clamped = scale.coerceIn(0.85f, 1.45f)
                    entity.components.get(TransformComponent::class.java)?.setScaleVector(
                        Vector3(clamped, clamped, clamped),
                    )
                    coreMaterial?.setBaseColor(
                        when {
                            isListening && isSpeechDetected -> Color4(0.22f, 0.74f, 0.97f, 0.78f)
                            isListening -> Color4(0.20f, 0.83f, 0.60f, 0.72f)
                            else -> Color4(0.51f, 0.55f, 0.97f, 0.56f)
                        },
                    )
                }
            } catch (_: Throwable) {
                // Keep 2D/3D Compose volumetric layers animating cleanly if ECS is unavailable.
            }
        },
        initial = { content, _ ->
            try {
                val mesh = MeshResource.createSphere(0.048f)
                val mat = UnlitMaterial.create(BlendingMode.TRANSPARENT).apply {
                    setBaseColor(Color4(0.51f, 0.55f, 0.97f, 0.56f))
                    setOpacity(0.72f)
                }
                val entity = ModelEntity(mesh, mat).apply {
                    setName("persona_voice_orb_core")
                }
                content.addEntity(entity)
                coreEntity = entity
                coreMaterial = mat
            } catch (_: Throwable) {
                // Keep 2D/3D Compose volumetric layers active if hardware ECS cannot initialize.
            }
        },
    )
}

@Composable
private fun LiveSpeechWaveformRibbon(
    bands: List<Float>,
    isListening: Boolean,
    smoothRms: Float,
    isSpeechDetected: Boolean,
) {
    val barCount = 16
    val barColor = when {
        isListening && isSpeechDetected -> SpatialAccents.OrbCyan
        isListening -> SpatialAccents.WorkingGreen
        else -> PicoTheme.colorScheme.labelTertiary
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .height(44.dp)
            .glassCardSurface(
                fill = SpatialAccents.NeutralSurfaceSoft,
                border = SpatialAccents.GlassBorderSubtle,
                radius = SpatialTokens.ControlRadius,
            )
            .padding(horizontal = 18.dp, vertical = 8.dp),
        horizontalArrangement = Arrangement.spacedBy(6.dp, Alignment.CenterHorizontally),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        for (i in 0 until barCount) {
            val rawBand = bands.getOrNull(i) ?: 0f
            // Mirror gently around center and mix live RMS so speech creates a clear organic wave.
            val centerWeight = 1f - kotlin.math.abs((i - (barCount - 1) / 2f) / (barCount / 2f)) * 0.45f
            val targetHeight = if (isListening) {
                (0.16f + (rawBand * 0.75f + smoothRms * 0.45f) * centerWeight).coerceIn(0.14f, 1f)
            } else {
                0.16f
            }
            val animatedFrac by animateFloatAsState(
                targetValue = targetHeight,
                animationSpec = SpatialMotion.SnappySpring,
                label = "wave_bar_$i",
            )
            Box(
                modifier = Modifier
                    .width(6.dp)
                    .height(28.dp * animatedFrac)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(barColor.copy(alpha = if (isListening) 0.55f + 0.45f * animatedFrac else 0.35f)),
            )
        }
    }
}
