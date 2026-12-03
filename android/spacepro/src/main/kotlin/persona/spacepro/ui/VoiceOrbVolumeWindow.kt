package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.sizeIn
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
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.pico.spatial.core.ecs.resource.ResourceLoadingException
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.content.SpatialView
import com.pico.spatial.ui.foundation.layout.requiredDepth
import persona.spacepro.R
import persona.spacepro.state.SpatialAppController
import persona.spacepro.voice.VoiceOrbState
import persona.spacepro.voice.VoiceOrbVisuals

/**
 * Volumetric Spatial Voice Orb container (`Form.Volumetric`, `persona_voice_orb_window`).
 * Provides a compact floating voice-command orb and quick 1-tap hands-free prompts linked to Persona Assistant.
 * The orb is a 3D scene ([VoiceOrbScene]) whose look per state comes from [VoiceOrbVisuals]; when the engine cannot
 * load it the window shows the flat orb instead of an empty stage.
 */
@Composable
fun VoiceOrbVolumeWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val state by controller.state.collectAsState()
    val context = LocalContext.current
    DisposableEffect(controller) {
        onDispose { controller.cancelVoice(context) }
    }
    val statusPrompt = stringResource(R.string.spacepro_voice_prompt_status)
    val summaryPrompt = stringResource(R.string.spacepro_voice_prompt_summary)

    Box(
        modifier = modifier
            .fillMaxSize()
            .padding(24.dp),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            modifier = Modifier
                .clip(RoundedCornerShape(SpatialTokens.WindowRadius))
                .background(SpatialAccents.NeutralSurface)
                .padding(24.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            // Weighted, so the Column measures the title, status and buttons first and the stage takes what is left:
            // a long status line shrinks the orb instead of squashing Listen/Stop or the quick prompts.
            VoiceOrb3D(orb = state.voiceOrb, modifier = Modifier.weight(1f, fill = false))

            Text(
                text = stringResource(R.string.spacepro_voice_orb_title),
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            val orb = state.voiceOrb
            val status = when (orb) {
                VoiceOrbState.Starting -> stringResource(R.string.spacepro_voice_orb_partial_hint)
                is VoiceOrbState.Listening -> orb.partial.ifBlank { stringResource(R.string.spacepro_voice_orb_partial_hint) }
                is VoiceOrbState.Dispatching -> orb.text
                is VoiceOrbState.Unavailable -> stringResource(
                    when (orb.reason) {
                        VoiceOrbState.Reason.Permission -> R.string.spacepro_voice_orb_permission_denied
                        VoiceOrbState.Reason.NotConnected -> R.string.spacepro_voice_orb_not_connected
                        VoiceOrbState.Reason.Recognizer -> R.string.spacepro_voice_orb_unavailable
                    },
                )
                is VoiceOrbState.Error -> stringResource(R.string.spacepro_voice_orb_error)
                VoiceOrbState.Idle -> stringResource(R.string.spacepro_voice_orb_subtitle)
            }
            Text(
                text = status,
                style = spatialMetaStyle(),
                color = if (orb is VoiceOrbState.Unavailable || orb is VoiceOrbState.Error) {
                    SpatialAccents.AttentionAmber
                } else {
                    PicoTheme.colorScheme.labelSecondary
                },
                maxLines = 3,
            )

            // Single primary filled CTA for the Voice Orb volume (CE-010/CE-014)
            Button(
                onClick = { controller.toggleVoiceListening(context) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (state.voiceListening) SpatialAccents.AttentionAmber else PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (state.voiceListening) R.string.spacepro_voice_orb_stop
                        else R.string.spacepro_voice_orb_listen,
                    ),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }

            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Button(
                    onClick = { controller.dispatchQuickVoicePrompt(context, statusPrompt) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                ) {
                    Text(text = stringResource(R.string.spacepro_state_needs_you), style = spatialMetaStyle(), maxLines = 1)
                }
                Button(
                    onClick = { controller.dispatchQuickVoicePrompt(context, summaryPrompt) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                ) {
                    Text(text = stringResource(R.string.spacepro_nav_agents), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }
    }
}

/** The 3D orb: built once in `initial`, restyled in `update` only when the state's visual changes. */
@Composable
private fun VoiceOrb3D(orb: VoiceOrbState, modifier: Modifier = Modifier) {
    val visual = remember(orb) { VoiceOrbVisuals.of(orb) }
    val scene = remember { VoiceOrbScene() }
    var sceneFailed by remember { mutableStateOf(false) }
    DisposableEffect(scene) {
        onDispose { scene.close() }
    }
    if (sceneFailed) {
        VoiceOrbFlatFallback(listening = orb.isListening, modifier = modifier)
        return
    }
    val description = stringResource(R.string.spacepro_voice_orb_title)
    SpatialView(
        modifier = modifier
            .sizeIn(maxWidth = SpatialTokens.OrbStage, maxHeight = SpatialTokens.OrbStage)
            .aspectRatio(1f, matchHeightConstraintsFirst = true)
            .requiredDepth(SpatialTokens.OrbStage)
            .semantics { contentDescription = description },
        update = { _, _ -> if (!sceneFailed) scene.apply(visual) },
        initial = { content, _ ->
            try {
                content.addEntity(scene.create(visual))
            } catch (e: ResourceLoadingException) {
                sceneFailed = true
            }
        },
    )
}

/** The flat orb from Phase 1, kept for when the 3D scene cannot load. */
@Composable
private fun VoiceOrbFlatFallback(listening: Boolean, modifier: Modifier = Modifier) {
    Box(
        modifier = modifier
            .size(SpatialTokens.OrbFallbackSize)
            .clip(CircleShape)
            .background(
                if (listening) SpatialAccents.AttentionAmberContainer
                else SpatialAccents.UserBubbleSurface,
            ),
        contentAlignment = Alignment.Center,
    ) {
        Icon(
            painter = painterResource(R.drawable.ic_spacepro_voice),
            contentDescription = stringResource(R.string.spacepro_voice_orb_title),
            modifier = Modifier.size(SpatialTokens.OrbFallbackIcon),
            tint = if (listening) SpatialAccents.AttentionAmber else PicoTheme.colorScheme.labelPrimary,
        )
    }
}
