package persona.spacepro.ui

import androidx.annotation.DrawableRes
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.Crossfade
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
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
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Divider
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.IconButton
import com.pico.spatial.ui.design.LocalContentColor
import com.pico.spatial.ui.design.NumberBadge
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TitleBar
import com.pico.spatial.ui.design.windows.Subwindow
import com.pico.spatial.ui.design.windows.SubwindowPlacement
import com.pico.spatial.ui.design.windows.TabBar
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.platform.ViewPoint
import kotlinx.coroutines.delay
import persona.core.contracts.Machine
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SettingsSection
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.WorkspaceMode

private enum class MainContentSlot {
    Settings,
    WebParity,
    Assistant,
    Agents,
}

/**
 * Primary Shared Space Planar WindowContainer (`persona_main_window`, 1280x780dp, ~1.75m reading distance).
 * Faithfully matches Persona's Super Rule 3 and `docs/apple/vision.md` Vision Pro shell:
 * - Leading vertical spatial `TabBar` with ONLY Assistant and Agents (each carrying its own live Needs You badge).
 * - Calm Cloud Crystal glass sidebar with Assistant conversations + secondary workspace destinations
 *   (Inbox, To-dos, Knowledge, Token usage, Machines & Files, Extensions) and Settings footer.
 * - Signature Vision Pro Floating Bottom "Needs You" Glass Ornament with live combined sum badge +
 *   1-pinch "Go" action jumping straight to the longest-waiting item, smoothly hidden when count == 0.
 * - On-demand right companion `Subwindow` for live Agent terminal, chat, and approval review.
 */
@Composable
fun MainCockpitWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val state by controller.state.collectAsState()
    val baseContext = LocalContext.current
    val localizedContext = remember(baseContext, state.selectedLanguageTag) {
        SpatialLocale.wrapContext(baseContext, state.selectedLanguageTag)
    }

    CompositionLocalProvider(LocalContext provides localizedContext) {
        CockpitContent(
            state = state,
            controller = controller,
            modifier = modifier,
        )
    }
}

@Composable
private fun CockpitContent(
    state: SpatialUiState,
    controller: SpatialAppController,
    modifier: Modifier,
) {
    val context = LocalContext.current
    val isRtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val followPoints = remember(isRtl) {
        setOf(ViewPoint.Front, if (isRtl) ViewPoint.Right else ViewPoint.Left)
    }

    val activeSlot = when {
        state.settingsOpen -> MainContentSlot.Settings
        state.primaryDestination == PrimaryDestination.Assistant && state.activeWebDestination != null ->
            MainContentSlot.WebParity
        state.primaryDestination == PrimaryDestination.Assistant -> MainContentSlot.Assistant
        else -> MainContentSlot.Agents
    }

    Box(modifier = modifier.fillMaxSize()) {
        Row(modifier = Modifier.fillMaxSize()) {
            CockpitContextPane(
                state = state,
                controller = controller,
                onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
            )

            Column(modifier = Modifier.weight(1f).fillMaxHeight()) {
                CockpitTitleBar(
                    state = state,
                    activeSlot = activeSlot,
                    onCloseSettings = controller::closeSettings,
                    onCloseWebDestination = { controller.openHubWebDestination(null) },
                    onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                    onExitDemo = controller::exitDemo,
                )

                AnimatedVisibility(visible = state.bannerNotice != null) {
                    state.bannerNotice?.let { notice ->
                        NoticeStrip(notice = localizedNotice(notice), onDismiss = controller::dismissBannerNotice)
                    }
                }

                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    Crossfade(
                        targetState = activeSlot,
                        animationSpec = tween(durationMillis = 180),
                        label = "main_slot_crossfade",
                    ) { slot ->
                        when (slot) {
                            MainContentSlot.Settings -> SettingsPane(
                                state = state,
                                onSelectSection = controller::selectSettingsSection,
                                onUpdateLink = controller::updatePairingLinkInput,
                                onUpdateToken = controller::updatePairingTokenInput,
                                onConnectHub = { controller.pairFromInputs(context) },
                                onConnectDetectedLocalHub = { controller.connectDetectedLocalHub(context) },
                                onRetryLocalProbe = controller::probeLocalMacHub,
                                onStartPasswordLogin = { address -> controller.startPasswordLogin(context, address) },
                                onDisconnectHub = { controller.disconnectHub(context) },
                                onConfirmPendingPairLink = { controller.confirmPendingPairLink(context) },
                                onDismissPendingPairLink = controller::dismissPendingPairLink,
                                onScanQr = { QrPairingScanActivity.launch(context) },
                                onEnterDemo = { controller.enterDemo(context) },
                                onExitDemo = controller::exitDemo,
                                onSelectLanguage = { tag -> controller.setLanguageSelection(context, tag) },
                                onLaunchSystemQr = {
                                    if (!PicoOsHooks.launchPicoSystemQrCenter(context)) {
                                        QrPairingScanActivity.launch(context)
                                    }
                                },
                                onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                            )

                            MainContentSlot.WebParity -> {
                                val dest = state.activeWebDestination ?: HubWebDestination.Inbox
                                HubParityWebPane(
                                    destination = dest,
                                    state = state,
                                    onOpenConnectionSettings = {
                                        controller.openHubWebDestination(null)
                                        controller.openSettings(SettingsSection.Connection)
                                    },
                                )
                            }

                            MainContentSlot.Assistant -> AssistantPane(
                                state = state,
                                onConnectDetectedLocalHub = { controller.connectDetectedLocalHub(context) },
                                onRetryLocalProbe = controller::probeLocalMacHub,
                                onScanQr = { QrPairingScanActivity.launch(context) },
                                onOpenManualPairing = controller::openManualPairingSettings,
                                onStartPasswordLogin = {
                                    val httpsEndpoint = state.pairingLinkInput.takeIf {
                                        SpaceProPasswordLogin.normalizeHttpsHubAddress(it) != null
                                    }
                                    if (httpsEndpoint != null) {
                                        controller.startPasswordLogin(context, httpsEndpoint)
                                    } else {
                                        controller.openManualPairingSettings()
                                    }
                                },
                                onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                                onUpdateDraft = controller::updateDraft,
                                onSendMessage = controller::sendMessage,
                                onToggleToolGroup = controller::toggleToolGroupExpanded,
                            )

                            MainContentSlot.Agents -> AgentsPane(
                                state = state,
                                onSelectFilter = controller::selectAgentFilter,
                                onInspectSession = { key -> controller.openAgentInSubwindow(key) },
                                onPopOutSession = { key -> controller.popOutAgentWindow(context, key) },
                                onInterruptSession = controller::interruptSession,
                                onStartQuickAgent = { agentKind ->
                                    controller.startQuickAgentSession(
                                        machineId = state.selectedMachineFilterId,
                                        agent = agentKind,
                                    )
                                },
                                onResolveInteraction = controller::resolveInteraction,
                                onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
                                onConnectDetectedLocalHub = { controller.connectDetectedLocalHub(context) },
                                onOpenManualPairing = controller::openManualPairingSettings,
                            )
                        }
                    }
                }
            }
        }

        // Super Rule 3 & docs/apple/vision.md: Assistant and Agents are the only primary destinations in TabBar.
        val assistantTabLabel = stringResource(R.string.spacepro_nav_assistant)
        val agentsTabLabel = stringResource(R.string.spacepro_nav_agents)
        TabBar(followViewpoints = followPoints) {
            item(
                selected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Assistant,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                },
                modifier = Modifier.semantics(mergeDescendants = true) {
                    contentDescription = assistantTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_assistant),
                        contentDescription = null,
                        tint = LocalContentColor.current,
                    )
                },
                badge = if (state.assistantNeedsYouCount > 0) {
                    { NumberBadge(number = state.assistantNeedsYouCount) }
                } else null,
                supportContent = { Text(text = assistantTabLabel, style = spatialMetaStyle()) },
            )
            item(
                selected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Agents,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Agents)
                },
                modifier = Modifier.semantics(mergeDescendants = true) {
                    contentDescription = agentsTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_agents),
                        contentDescription = null,
                        tint = LocalContentColor.current,
                    )
                },
                badge = if (state.agentNeedsYouCount > 0) {
                    { NumberBadge(number = state.agentNeedsYouCount) }
                } else null,
                supportContent = { Text(text = agentsTabLabel, style = spatialMetaStyle()) },
            )
        }

        // Attached companion Subwindow (right side, 360dp, native Cloud Crystal Material.Regular).
        if (state.subwindowMode != SubwindowMode.None) {
            Subwindow(
                followViewpoints = setOf(ViewPoint.Front, ViewPoint.Right),
                placement = SubwindowPlacement.Right,
            ) {
                CompanionSubwindowContent(
                    state = state,
                    mode = state.subwindowMode,
                    onClose = controller::closeSubwindow,
                    onSwitchTab = controller::switchSubwindowTab,
                    onPopOutAgent = { key -> controller.popOutAgentWindow(context, key) },
                    onInterruptSession = controller::interruptSession,
                    onSendTerminalKeys = controller::sendTerminalKeys,
                    onUpdateDraft = controller::updateDraft,
                    onSendMessage = controller::sendMessage,
                    onToggleToolGroup = controller::toggleToolGroupExpanded,
                    onMarkPlanRead = controller::markPlanReviewed,
                    onResolveInteraction = controller::resolveInteraction,
                    onLaunchSystemQr = {
                        if (!PicoOsHooks.launchPicoSystemQrCenter(context)) {
                            QrPairingScanActivity.launch(context)
                        }
                    },
                    onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                )
            }
        }

        // Signature Vision Pro Floating Bottom "Needs You" Glass Ornament (smoothly hidden when count == 0).
        VisionNeedsYouOrnament(
            waitingCount = state.needsYouCount,
            followPoints = followPoints,
            onGo = controller::reviewNextNeedsYou,
        )
    }
}

@Composable
private fun CockpitContextPane(
    state: SpatialUiState,
    controller: SpatialAppController,
    onOpenRemoteScreen: (Machine) -> Unit,
) {
    val workspaceItems = remember {
        listOf(
            HubWebDestination.Inbox,
            HubWebDestination.Todos,
            HubWebDestination.Knowledge,
            HubWebDestination.TokenUsage,
            HubWebDestination.Machines,
            HubWebDestination.Extensions,
        )
    }

    Column(
        modifier = Modifier
            .fillMaxHeight()
            .width(308.dp)
            .padding(start = SpatialTokens.CardInset, top = SpatialTokens.CardInset, bottom = SpatialTokens.CardInset)
            .glassCardSurface(
                fill = SpatialAccents.NeutralSurface,
                border = SpatialAccents.GlassBorderSubtle,
                radius = SpatialTokens.CardRadius,
            )
            .padding(SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        BrandStatusHeader(state = state)

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(vertical = 2.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            if (state.primaryDestination == PrimaryDestination.Assistant) {
                val sessions = state.assistantSessions
                if (sessions.isNotEmpty()) {
                    item(key = "assistant-header") {
                        SidebarSectionHeader(text = stringResource(R.string.spacepro_recent_chats))
                    }
                    items(sessions.take(6), key = { "asst-${it.key.path}" }) { session ->
                        val isMain = session.sessionId == state.mainAssistantSessionId
                        val title = if (isMain) stringResource(R.string.spacepro_main_chat) else session.displayTitle
                        val pendingCount = state.actionableInteractions.count { it.sessionKey == session.key }
                        val isSelected = !state.settingsOpen &&
                            state.activeWebDestination == null &&
                            state.activeAssistantSession?.key == session.key
                        ContextPaneRow(
                            label = title,
                            selected = isSelected,
                            leading = {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_assistant),
                                    contentDescription = null,
                                    modifier = Modifier.size(20.dp),
                                    tint = if (isSelected) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                                )
                            },
                            trailing = if (pendingCount > 0) {
                                { CountPill(count = pendingCount, accent = SpatialAccents.AttentionAmber) }
                            } else null,
                            onClick = {
                                controller.openHubWebDestination(null)
                                controller.selectAssistantSession(session.key)
                            },
                        )
                    }
                }

                item(key = "workspace-divider") {
                    Spacer(modifier = Modifier.height(4.dp))
                    Divider(modifier = Modifier.fillMaxWidth())
                    Spacer(modifier = Modifier.height(4.dp))
                    SidebarSectionHeader(text = stringResource(R.string.spacepro_section_workspace))
                }

                items(workspaceItems, key = { "ws-${it.name}" }) { dest ->
                    val badgeMeta = workspaceBadgeMeta(state, dest)
                    val isSelected = !state.settingsOpen && state.activeWebDestination == dest
                    ContextPaneRow(
                        label = stringResource(hubWebDestinationTitleRes(dest)),
                        selected = isSelected,
                        leading = {
                            Icon(
                                painter = painterResource(hubWebDestinationIconRes(dest)),
                                contentDescription = null,
                                modifier = Modifier.size(20.dp),
                                tint = if (isSelected) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                            )
                        },
                        trailing = badgeMeta?.let { meta ->
                            {
                                Text(
                                    text = meta,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        },
                        onClick = {
                            controller.closeSettings()
                            controller.openHubWebDestination(dest)
                        },
                    )
                }
            } else {
                item(key = "computers-header") {
                    SidebarSectionHeader(text = stringResource(R.string.spacepro_computers_heading))
                }
                item(key = "computers-all") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_all_computers),
                        selected = !state.settingsOpen && state.selectedMachineFilterId == null,
                        trailing = if (state.agentSessions.isNotEmpty()) {
                            {
                                Text(
                                    text = state.agentSessions.size.toString(),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        } else null,
                        onClick = { controller.selectMachineFilter(null) },
                    )
                }
                items(state.machines, key = { "machine-${it.id}" }) { machine ->
                    val machinePending = state.actionableInteractions.count { it.sessionKey.machineId == machine.id }
                    ContextPaneRow(
                        label = machine.displayName,
                        selected = !state.settingsOpen && state.selectedMachineFilterId == machine.id,
                        leading = {
                            PulsingStatusDot(
                                color = if (machine.online) SpatialAccents.WorkingGreen else PicoTheme.colorScheme.labelQuaternary,
                                pulsing = machine.online && machinePending > 0,
                                size = 9.dp,
                            )
                        },
                        trailing = {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                if (machinePending > 0) {
                                    CountPill(count = machinePending, accent = SpatialAccents.AttentionAmber)
                                }
                                IconButton(
                                    onClick = { onOpenRemoteScreen(machine) },
                                    modifier = Modifier.spatialCompactHitTarget(),
                                ) {
                                    Icon(
                                        painter = painterResource(R.drawable.ic_spacepro_screen),
                                        contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                        modifier = Modifier.size(20.dp),
                                    )
                                }
                            }
                        },
                        onClick = { controller.selectMachineFilter(machine.id) },
                    )
                }
            }
        }

        Divider(modifier = Modifier.fillMaxWidth())
        ContextPaneRow(
            label = stringResource(R.string.spacepro_nav_settings),
            selected = state.settingsOpen,
            leading = {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_settings),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = if (state.settingsOpen) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                )
            },
            onClick = {
                controller.openHubWebDestination(null)
                controller.openSettings(SettingsSection.Connection)
            },
        )
    }
}

@Composable
private fun BrandStatusHeader(state: SpatialUiState) {
    val (statusRes, dotColor, isPulsing) = when (val mode = state.workspaceMode) {
        WorkspaceMode.Unpaired -> when {
            state.autoPairingInProgress -> Triple(R.string.spacepro_connecting_badge, SpatialAccents.UnreadBlue, true)
            state.localHubProbe.detected -> Triple(R.string.spacepro_local_hub_detected_title, SpatialAccents.WorkingGreen, true)
            state.localHubProbe.probing -> Triple(R.string.spacepro_connecting_badge, SpatialAccents.UnreadBlue, true)
            else -> Triple(R.string.spacepro_offline_badge, PicoTheme.colorScheme.labelTertiary, false)
        }
        WorkspaceMode.Demo -> Triple(R.string.spacepro_demo_badge, SpatialAccents.UnreadBlue, false)
        is WorkspaceMode.Live -> when (mode.connectionState) {
            ConnectionState.Online -> Triple(R.string.spacepro_hub_live_connected, SpatialAccents.WorkingGreen, false)
            ConnectionState.Connecting -> Triple(R.string.spacepro_connecting_badge, SpatialAccents.UnreadBlue, true)
            else -> Triple(R.string.spacepro_offline_badge, PicoTheme.colorScheme.labelTertiary, false)
        }
    }
    val labelColor = if (dotColor == SpatialAccents.WorkingGreen) {
        SpatialAccents.ConnectedEmeraldText
    } else {
        PicoTheme.colorScheme.labelSecondary
    }

    Column(
        modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_app_name),
            style = spatialTitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
        )
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            PulsingStatusDot(color = dotColor, pulsing = isPulsing, size = 8.dp)
            Text(
                text = stringResource(statusRes),
                style = spatialMetaStyle(),
                color = labelColor,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun SidebarSectionHeader(text: String) {
    Text(
        text = text,
        style = spatialMetaStyle(),
        color = PicoTheme.colorScheme.labelSecondary,
        modifier = Modifier.padding(horizontal = 10.dp, vertical = 2.dp),
        maxLines = 1,
    )
}

private fun workspaceBadgeMeta(state: SpatialUiState, destination: HubWebDestination): String? = when (destination) {
    HubWebDestination.Inbox -> state.hubParity.openInboxCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Todos -> state.hubParity.openTodosCount.takeIf { it > 0 }?.toString()
    HubWebDestination.TokenUsage -> state.hubParity.tokenUsage.todayTokens.takeIf { it > 0L }?.let(::formatCompactTokens)
    HubWebDestination.Machines -> state.machines.count { it.online }.takeIf { it > 0 }?.toString()
    HubWebDestination.Extensions -> state.hubParity.enabledExtensionsCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Knowledge, HubWebDestination.Settings -> null
}

@Composable
private fun CountPill(
    count: Int,
    accent: androidx.compose.ui.graphics.Color,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(accent.copy(alpha = 0.22f))
            .padding(horizontal = 10.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = count.toString(),
            style = spatialMetaStyle(),
            color = accent,
            maxLines = 1,
        )
    }
}

@Composable
private fun ContextPaneRow(
    label: String,
    selected: Boolean,
    leading: (@Composable () -> Unit)? = null,
    trailing: (@Composable () -> Unit)? = null,
    onClick: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (selected) SpatialAccents.SelectedSurface else SpatialAccents.NeutralSurfaceSoft)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        leading?.invoke()
        Text(
            text = label,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            modifier = Modifier.weight(1f),
        )
        trailing?.invoke()
    }
}

@Composable
private fun CockpitTitleBar(
    state: SpatialUiState,
    activeSlot: MainContentSlot,
    onCloseSettings: () -> Unit,
    onCloseWebDestination: () -> Unit,
    onOpenVoiceOrb: () -> Unit,
    onExitDemo: () -> Unit,
) {
    val titleText = when (activeSlot) {
        MainContentSlot.Settings -> stringResource(R.string.spacepro_nav_settings)
        MainContentSlot.WebParity -> stringResource(
            hubWebDestinationTitleRes(state.activeWebDestination ?: HubWebDestination.Inbox),
        )
        MainContentSlot.Assistant -> {
            val active = state.activeAssistantSession
            if (active == null || active.sessionId == state.mainAssistantSessionId) {
                stringResource(R.string.spacepro_main_chat)
            } else {
                active.displayTitle
            }
        }
        MainContentSlot.Agents -> stringResource(R.string.spacepro_nav_agents)
    }

    TitleBar(
        title = {
            Text(
                text = titleText,
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
        },
        leadingActions = when (activeSlot) {
            MainContentSlot.Settings -> {
                {
                    IconButton(onClick = onCloseSettings, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_close),
                            contentDescription = stringResource(R.string.spacepro_close),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            MainContentSlot.WebParity -> {
                {
                    IconButton(onClick = onCloseWebDestination, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_back),
                            contentDescription = stringResource(R.string.spacepro_web_back),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            else -> null
        },
        trailingActions = when {
            state.workspaceMode == WorkspaceMode.Demo -> {
                {
                    Button(
                        onClick = onExitDemo,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                    ) {
                        Text(text = stringResource(R.string.spacepro_exit_demo), style = spatialBodyStyle(), maxLines = 1)
                    }
                }
            }
            activeSlot == MainContentSlot.Assistant && state.workspaceMode is WorkspaceMode.Live -> {
                {
                    IconButton(onClick = onOpenVoiceOrb, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_voice),
                            contentDescription = stringResource(R.string.spacepro_voice_button_desc),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            else -> null
        },
    )
}

@Composable
private fun NoticeStrip(notice: String, onDismiss: () -> Unit) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 24.dp, vertical = 6.dp)
            .glassCardSurface(radius = SpatialTokens.CardRadius)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = notice,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
            modifier = Modifier.weight(1f),
            maxLines = 2,
        )
        IconButton(onClick = onDismiss, modifier = Modifier.spatialIconTarget()) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_close),
                contentDescription = stringResource(R.string.spacepro_close),
                modifier = Modifier.size(22.dp),
            )
        }
    }
}

/**
 * Signature Vision Pro Floating Bottom "Needs You" Glass Ornament (`docs/apple/vision.md` / `VisionShell.swift`):
 * - Displays the combined live sum of Assistant + Agent pending approvals/questions and a 1-pinch "Go" action
 *   jumping straight to the longest-waiting item.
 * - Smoothly animates in/out with spring physics (`SpatialMotion.OrnamentEnter` / `OrnamentExit`) and cleanly
 *   unmounts the floating bottom ornament container when `waitingCount == 0` so zero clutter remains.
 */
@Composable
private fun VisionNeedsYouOrnament(
    waitingCount: Int,
    followPoints: Set<ViewPoint>,
    onGo: () -> Unit,
) {
    var mounted by remember { mutableStateOf(waitingCount > 0) }
    var visible by remember { mutableStateOf(waitingCount > 0) }
    var displayedCount by remember { mutableStateOf(waitingCount.coerceAtLeast(1)) }

    LaunchedEffect(waitingCount) {
        if (waitingCount > 0) {
            displayedCount = waitingCount
            mounted = true
            visible = true
        } else if (mounted) {
            visible = false
            delay(220L)
            mounted = false
        }
    }

    if (!mounted) return

    Toolbar(followViewpoints = followPoints) {
        AnimatedVisibility(
            visible = visible,
            enter = SpatialMotion.OrnamentEnter,
            exit = SpatialMotion.OrnamentExit,
        ) {
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(SpatialAccents.OrnamentGlassSurface)
                    .padding(start = 18.dp, end = 8.dp, top = 6.dp, bottom = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                PulsingStatusDot(
                    color = SpatialAccents.AttentionAmber,
                    pulsing = true,
                    size = 9.dp,
                )
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_bell),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = SpatialAccents.AttentionAmber,
                )
                Text(
                    text = stringResource(R.string.spacepro_needs_you_summary),
                    style = spatialSubtitleStyle(),
                    color = SpatialAccents.OrnamentOnDark,
                    maxLines = 1,
                )
                CountPill(count = displayedCount, accent = SpatialAccents.AttentionAmber)
                Spacer(modifier = Modifier.width(2.dp))
                Button(
                    onClick = onGo,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialAccents.AttentionAmber,
                        contentColor = SpatialAccents.OrnamentOnAmber,
                    ),
                    trailingIcon = {
                        SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right)
                    },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_needs_you_go),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
    }
}
