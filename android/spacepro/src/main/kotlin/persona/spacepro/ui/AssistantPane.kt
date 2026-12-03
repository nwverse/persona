package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.scale
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.IconButton
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.spacepro.R
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.PairingStatus
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.projectTranscriptRows

/**
 * Everyday-first Assistant experience (Super Rule 4):
 * - Plain language, zero developer jargon or debug controls.
 * - Zero-friction Mac Hub auto-discovery & auto-pair progress instead of an intimidating pairing form.
 * - Collapsed-by-default tool execution (Super Rule 2) with smooth manual expand/collapse.
 * - Immediate local Processing feedback (Super Rule 5) & preserved drafts.
 * - Seamless 1-pinch Voice Orb summon directly inside the composer.
 */
@Composable
fun AssistantPane(
    state: SpatialUiState,
    onConnectDetectedLocalHub: () -> Unit,
    onRetryLocalProbe: () -> Unit,
    onScanQr: () -> Unit,
    onOpenManualPairing: () -> Unit,
    onStartPasswordLogin: () -> Unit,
    onOpenVoiceOrb: () -> Unit,
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String) -> Unit,
    onToggleToolGroup: (String) -> Unit,
) {
    if (state.workspaceMode == WorkspaceMode.Unpaired) {
        ZeroFrictionOnboardingPane(
            state = state,
            onConnectDetectedLocalHub = onConnectDetectedLocalHub,
            onRetryLocalProbe = onRetryLocalProbe,
            onScanQr = onScanQr,
            onOpenManualPairing = onOpenManualPairing,
            onStartPasswordLogin = onStartPasswordLogin,
        )
        return
    }

    val activeSession = state.activeAssistantSession
    if (activeSession == null) {
        Box(modifier = Modifier.fillMaxSize().padding(32.dp), contentAlignment = Alignment.Center) {
            Text(
                text = stringResource(R.string.spacepro_empty_chat),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
        return
    }

    ConversationPane(
        session = activeSession,
        state = state,
        composerPlaceholder = stringResource(R.string.spacepro_composer_placeholder),
        showQuickPromptChips = true,
        onOpenVoiceOrb = onOpenVoiceOrb,
        onUpdateDraft = onUpdateDraft,
        onSendMessage = onSendMessage,
        onToggleToolGroup = onToggleToolGroup,
    )
}

@Composable
private fun ZeroFrictionOnboardingPane(
    state: SpatialUiState,
    onConnectDetectedLocalHub: () -> Unit,
    onRetryLocalProbe: () -> Unit,
    onScanQr: () -> Unit,
    onOpenManualPairing: () -> Unit,
    onStartPasswordLogin: () -> Unit,
) {
    val isConnecting = state.autoPairingInProgress || state.pairingStatus is PairingStatus.Connecting
    val probe = state.localHubProbe

    Box(
        modifier = Modifier.fillMaxSize().padding(32.dp),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = 640.dp)
                .glassCardSurface(
                    fill = SpatialAccents.NeutralSurface,
                    border = SpatialAccents.GlassBorderElevated,
                    radius = SpatialTokens.WindowRadius,
                )
                .padding(36.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapRelaxed),
        ) {
            when {
                isConnecting -> {
                    ConnectingMacHubVisual(
                        title = stringResource(R.string.spacepro_connecting_mac_hub_title),
                        subtitle = stringResource(R.string.spacepro_connecting_mac_hub_subtitle),
                    )
                    Button(
                        onClick = onOpenManualPairing,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = PicoTheme.colorScheme.fillSecondary,
                            contentColor = PicoTheme.colorScheme.labelPrimary,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_other_connect_ways),
                            style = spatialBodyStyle(),
                            maxLines = 1,
                        )
                    }
                }

                probe.detected -> {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        PulsingStatusDot(
                            color = SpatialAccents.WorkingGreen,
                            pulsing = true,
                            size = 11.dp,
                        )
                        Text(
                            text = probe.hubName?.takeIf(String::isNotBlank)
                                ?: stringResource(R.string.spacepro_local_hub_detected_title),
                            style = spatialHeroTitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                    }
                    Text(
                        text = stringResource(R.string.spacepro_local_hub_detected_subtitle),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    if (state.pairingStatus is PairingStatus.Failed) {
                        Text(
                            text = localizedPairingError(state.pairingStatus.message),
                            style = spatialMetaStyle(),
                            color = SpatialAccents.DangerRed,
                        )
                    }
                    Spacer(modifier = Modifier.height(4.dp))
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        Button(
                            onClick = onConnectDetectedLocalHub,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = PicoTheme.colorScheme.fillPrimary,
                                contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                            ),
                            trailingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right) },
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_connect_mac_hub),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                        Button(
                            onClick = onStartPasswordLogin,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = PicoTheme.colorScheme.fillSecondary,
                                contentColor = PicoTheme.colorScheme.labelPrimary,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_password_login_button),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        Button(
                            onClick = onScanQr,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_qr) },
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_scan_qr_button),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                        Button(
                            onClick = onOpenManualPairing,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_other_connect_ways),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                }

                probe.probing -> {
                    ConnectingMacHubVisual(
                        title = stringResource(R.string.spacepro_checking_local_hub),
                        subtitle = stringResource(R.string.spacepro_welcome_subtitle),
                    )
                    Button(
                        onClick = onOpenManualPairing,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = PicoTheme.colorScheme.fillSecondary,
                            contentColor = PicoTheme.colorScheme.labelPrimary,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_connect_link_button),
                            style = spatialBodyStyle(),
                            maxLines = 1,
                        )
                    }
                }

                else -> {
                    Text(
                        text = stringResource(R.string.spacepro_welcome_title),
                        style = spatialHeroTitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    Text(
                        text = stringResource(R.string.spacepro_welcome_subtitle),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    if (state.pairingStatus is PairingStatus.Failed) {
                        Text(
                            text = localizedPairingError(state.pairingStatus.message),
                            style = spatialMetaStyle(),
                            color = SpatialAccents.DangerRed,
                        )
                    }
                    Spacer(modifier = Modifier.height(4.dp))
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        Button(
                            onClick = onScanQr,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = PicoTheme.colorScheme.fillPrimary,
                                contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                            ),
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_qr) },
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_scan_qr_button),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                        Button(
                            onClick = onOpenManualPairing,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = PicoTheme.colorScheme.fillSecondary,
                                contentColor = PicoTheme.colorScheme.labelPrimary,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_connect_link_button),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        Button(
                            onClick = onRetryLocalProbe,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_refresh) },
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_retry_discovery),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                        Button(
                            onClick = onStartPasswordLogin,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_password_login_button),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun ConnectingMacHubVisual(
    title: String,
    subtitle: String,
) {
    val infinite = rememberInfiniteTransition(label = "mac_hub_connect_pulse")
    val pulseScale by infinite.animateFloat(
        initialValue = 0.92f,
        targetValue = 1.24f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1600, easing = FastOutSlowInEasing),
            repeatMode = RepeatMode.Reverse,
        ),
        label = "pulse_scale",
    )
    val pulseAlpha by infinite.animateFloat(
        initialValue = 0.42f,
        targetValue = 0.14f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1600, easing = FastOutSlowInEasing),
            repeatMode = RepeatMode.Reverse,
        ),
        label = "pulse_alpha",
    )

    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(20.dp),
    ) {
        Box(
            modifier = Modifier.size(64.dp),
            contentAlignment = Alignment.Center,
        ) {
            Box(
                modifier = Modifier
                    .size(56.dp)
                    .scale(pulseScale)
                    .clip(CircleShape)
                    .background(SpatialAccents.UnreadBlue.copy(alpha = pulseAlpha)),
            )
            Box(
                modifier = Modifier
                    .size(34.dp)
                    .clip(CircleShape)
                    .background(SpatialAccents.UserBubbleSurface),
                contentAlignment = Alignment.Center,
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_assistant),
                    contentDescription = null,
                    modifier = Modifier.size(18.dp),
                    tint = SpatialAccents.UnreadBlue,
                )
            }
        }
        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Text(
                text = title,
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Text(
                text = subtitle,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
    }
}

@Composable
fun ConversationPane(
    session: Session,
    state: SpatialUiState,
    composerPlaceholder: String,
    showQuickPromptChips: Boolean = false,
    onOpenVoiceOrb: (() -> Unit)? = null,
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String) -> Unit,
    onToggleToolGroup: (String) -> Unit,
) {
    val rawItems = state.itemsBySession[session.key].orEmpty()
    val optimistic = state.optimisticMessages[session.key].orEmpty()
    val rows = remember(rawItems, optimistic) { projectTranscriptRows(rawItems, optimistic) }
    val draft = state.drafts[session.key].orEmpty()
    val statusPrompt = stringResource(R.string.spacepro_voice_prompt_status)
    val summaryPrompt = stringResource(R.string.spacepro_voice_prompt_summary)
    val listState = rememberLazyListState()

    LaunchedEffect(session.key, rows.size) {
        if (rows.isNotEmpty()) {
            listState.animateScrollToItem(rows.lastIndex)
        }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(start = 24.dp, end = 24.dp, bottom = 24.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (rows.isEmpty()) {
            Box(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_empty_chat),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
        } else {
            LazyColumn(
                state = listState,
                modifier = Modifier.weight(1f).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                items(rows, key = { it.stableId }) { row ->
                    when (row) {
                        is TranscriptRow.MessageRow -> ChatBubbleRow(row)
                        is TranscriptRow.ToolGroupRow -> CollapsedToolsRow(
                            row = row,
                            expanded = row.stableId in state.expandedToolGroups,
                            onToggle = { onToggleToolGroup(row.stableId) },
                        )
                    }
                }
            }
        }

        if (showQuickPromptChips && rows.size < 4) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Button(
                    onClick = { onSendMessage(session.key, statusPrompt) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                ) {
                    Text(text = statusPrompt, style = spatialMetaStyle(), maxLines = 1)
                }
                Button(
                    onClick = { onSendMessage(session.key, summaryPrompt) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                ) {
                    Text(text = summaryPrompt, style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (onOpenVoiceOrb != null) {
                IconButton(
                    onClick = onOpenVoiceOrb,
                    modifier = Modifier
                        .spatialIconTarget()
                        .clip(CircleShape)
                        .background(SpatialAccents.NeutralSurface),
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_voice),
                        contentDescription = stringResource(R.string.spacepro_voice_button_desc),
                        modifier = Modifier.size(22.dp),
                    )
                }
            }
            TextField(
                value = draft,
                onValueChange = { onUpdateDraft(session.key, it) },
                modifier = Modifier.weight(1f).defaultMinSize(minHeight = SpatialTokens.HitMin),
                placeholder = { Text(text = composerPlaceholder, style = spatialBodyStyle()) },
                singleLine = true,
            )
            // Single primary filled CTA for the conversation composer (CE-010/CE-014)
            Button(
                onClick = { onSendMessage(session.key, draft) },
                enabled = draft.isNotBlank(),
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_send) },
            ) {
                Text(text = stringResource(R.string.spacepro_send), style = spatialBodyStyle(), maxLines = 1)
            }
        }
    }
}

@Composable
private fun ChatBubbleRow(row: TranscriptRow.MessageRow) {
    val alignment = if (row.isUser) Alignment.End else Alignment.Start
    val surfaceColor = if (row.isUser) SpatialAccents.UserBubbleSurface else SpatialAccents.NeutralSurface

    Column(
        modifier = Modifier.fillMaxWidth(),
        horizontalAlignment = alignment,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = 680.dp)
                .glassCardSurface(
                    fill = surfaceColor,
                    border = if (row.isUser) SpatialAccents.UnreadBlue.copy(alpha = 0.35f) else SpatialAccents.GlassBorderSubtle,
                    radius = SpatialTokens.CardRadius,
                )
                .padding(horizontal = 18.dp, vertical = 14.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = row.text,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            row.optimisticStatus?.let { status ->
                val statusRes = when (status) {
                    OptimisticStatus.Processing -> R.string.spacepro_processing
                    OptimisticStatus.Held -> R.string.spacepro_held
                    OptimisticStatus.Delivered -> R.string.spacepro_delivered
                    OptimisticStatus.Failed -> R.string.spacepro_failed_to_send
                }
                val statusColor = when (status) {
                    OptimisticStatus.Processing -> SpatialAccents.AttentionAmber
                    OptimisticStatus.Held -> SpatialAccents.UnreadBlue
                    OptimisticStatus.Delivered -> PicoTheme.colorScheme.labelTertiary
                    OptimisticStatus.Failed -> SpatialAccents.DangerRed
                }
                Text(
                    text = stringResource(statusRes),
                    style = spatialMetaStyle(),
                    color = statusColor,
                )
            }
        }
    }
}

/** Super Rule 2: collapsed by default into one expandable summary line; manual inspection always available. */
@Composable
private fun CollapsedToolsRow(
    row: TranscriptRow.ToolGroupRow,
    expanded: Boolean,
    onToggle: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .glassCardSurface(
                fill = PicoTheme.colorScheme.fillTertiary,
                border = SpatialAccents.GlassBorderSubtle,
                radius = SpatialTokens.CardRadius,
            )
            .spatialHoverEffect()
            .clickable(onClick = onToggle)
            .padding(horizontal = 18.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        val label = if (expanded) {
            stringResource(R.string.spacepro_tools_summary_expanded, row.steps.size)
        } else {
            stringResource(R.string.spacepro_tools_summary_collapsed, row.steps.size)
        }
        Text(
            text = label,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        AnimatedVisibility(
            visible = expanded,
            enter = expandVertically() + fadeIn(),
            exit = shrinkVertically() + fadeOut(),
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                row.steps.forEach { step ->
                    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(
                            text = step.name,
                            style = spatialMetaStyle(),
                            color = if (step.isError) SpatialAccents.DangerRed else PicoTheme.colorScheme.labelPrimary,
                        )
                        if (step.detail.isNotBlank()) {
                            Text(
                                text = step.detail,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                    }
                }
            }
        }
    }
}
