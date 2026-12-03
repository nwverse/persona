package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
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
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Chip
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.spacepro.R
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.AgentRepoGroup
import persona.spacepro.state.AgentWorktreeGroup
import persona.spacepro.state.MachineAgentTree
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/**
 * Agents workspace (Super Rule 4): designed for collaborating directly with live Claude Code,
 * Codex, Antigravity, Orca, and Herdr sessions across connected computers.
 * Renders the hierarchical Computer -> Repository -> Worktree -> Live Session tree with:
 * - Animated semantic status dots (Needs You / Running / Completed / Idle)
 * - 1-pinch inline Approve / Answer / Interrupt / Pop-Out actions (>=60dp targets, >=16dp gaps, >=24dp destructive separation)
 * - 1-pinch Remote Screen button on every computer header.
 */
@Composable
fun AgentsPane(
    state: SpatialUiState,
    onSelectFilter: (AgentQuickFilter) -> Unit,
    onInspectSession: (SessionKey) -> Unit,
    onPopOutSession: (SessionKey) -> Unit,
    onInterruptSession: (SessionKey) -> Unit,
    onStartQuickAgent: (String) -> Unit,
    onResolveInteraction: (Interaction, AnswerAction, AnswerDraft) -> Unit,
    onOpenRemoteScreen: (Machine) -> Unit,
    onConnectDetectedLocalHub: () -> Unit,
    onOpenManualPairing: () -> Unit,
) {
    val confirmHaptic = rememberSpatialConfirmHaptic()
    var showQuickStartBar by remember { mutableStateOf(false) }

    if (state.workspaceMode == WorkspaceMode.Unpaired) {
        Box(modifier = Modifier.fillMaxSize().padding(32.dp), contentAlignment = Alignment.Center) {
            Column(
                modifier = Modifier
                    .widthIn(max = 540.dp)
                    .glassCardSurface(radius = SpatialTokens.WindowRadius)
                    .padding(32.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Text(
                    text = stringResource(
                        if (state.localHubProbe.detected) R.string.spacepro_local_hub_detected_title
                        else R.string.spacepro_web_offline_title,
                    ),
                    style = spatialTitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                Text(
                    text = stringResource(
                        if (state.localHubProbe.detected) R.string.spacepro_local_hub_detected_subtitle
                        else R.string.spacepro_welcome_subtitle,
                    ),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                Button(
                    onClick = if (state.localHubProbe.detected) onConnectDetectedLocalHub else onOpenManualPairing,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = PicoTheme.colorScheme.fillPrimary,
                        contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                    ),
                ) {
                    Text(
                        text = stringResource(
                            if (state.localHubProbe.detected) R.string.spacepro_connect_mac_hub
                            else R.string.spacepro_connect_link_button,
                        ),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
        return
    }

    val machineLookup = state.machines.associateBy { it.id }
    val interactionsBySession = state.actionableInteractions.groupBy { it.sessionKey }
    val tree = state.agentTree
    val totalFiltered = state.filteredAgentSessions.size
    val primaryCardKey = state.selectedAgentSessionKey ?: state.filteredAgentSessions.firstOrNull()?.key

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(start = 24.dp, end = 24.dp, bottom = 24.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            FilterChipButton(
                label = stringResource(R.string.spacepro_filter_all),
                selected = state.agentFilter == AgentQuickFilter.All,
                onClick = { onSelectFilter(AgentQuickFilter.All) },
            )
            FilterChipButton(
                label = stringResource(R.string.spacepro_filter_needs_you),
                selected = state.agentFilter == AgentQuickFilter.NeedsYou,
                onClick = { onSelectFilter(AgentQuickFilter.NeedsYou) },
            )
            FilterChipButton(
                label = stringResource(R.string.spacepro_filter_working),
                selected = state.agentFilter == AgentQuickFilter.Working,
                onClick = { onSelectFilter(AgentQuickFilter.Working) },
            )
            Spacer(modifier = Modifier.weight(1f))
            Text(
                text = stringResource(R.string.spacepro_sessions_count, totalFiltered),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
            )
            Button(
                onClick = { showQuickStartBar = !showQuickStartBar },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (showQuickStartBar) PicoTheme.colorScheme.fillPrimary else PicoTheme.colorScheme.fillSecondary,
                    contentColor = if (showQuickStartBar) PicoTheme.colorScheme.labelPrimaryLight else PicoTheme.colorScheme.labelPrimary,
                ),
                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_add) },
            ) {
                Text(
                    text = stringResource(R.string.spacepro_new_agent_session),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }

        AnimatedVisibility(
            visible = showQuickStartBar && tree.isNotEmpty(),
            enter = expandVertically() + fadeIn(),
            exit = shrinkVertically() + fadeOut(),
        ) {
            QuickStartAgentStrip(
                starting = state.startingQuickAgent,
                onLaunch = { runtime ->
                    confirmHaptic()
                    onStartQuickAgent(runtime)
                    showQuickStartBar = false
                },
            )
        }

        if (tree.isEmpty()) {
            Box(modifier = Modifier.weight(1f).fillMaxWidth().padding(24.dp), contentAlignment = Alignment.Center) {
                Column(
                    modifier = Modifier.widthIn(max = 580.dp),
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_no_agents),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    QuickStartAgentStrip(
                        starting = state.startingQuickAgent,
                        onLaunch = { runtime ->
                            confirmHaptic()
                            onStartQuickAgent(runtime)
                        },
                    )
                }
            }
        } else {
            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapRelaxed),
            ) {
                items(tree, key = { "tree-${it.machineId}" }) { machineNode ->
                    val machine = machineLookup[machineNode.machineId]
                    MachineTreeSection(
                        node = machineNode,
                        machine = machine,
                        selectedKey = state.selectedAgentSessionKey,
                        primaryCardKey = primaryCardKey,
                        interactionsBySession = interactionsBySession,
                        onInspect = onInspectSession,
                        onPopOut = onPopOutSession,
                        onInterrupt = onInterruptSession,
                        onQuickApprove = { interaction ->
                            confirmHaptic()
                            onResolveInteraction(interaction, AnswerAction.Allow, AnswerDraft())
                        },
                        onOpenRemoteScreen = machine?.let { m -> { onOpenRemoteScreen(m) } },
                    )
                }
            }
        }
    }
}

@Composable
private fun QuickStartAgentStrip(
    starting: Boolean,
    onLaunch: (String) -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .glassCardSurface(
                fill = SpatialAccents.NeutralSurface,
                border = SpatialAccents.GlassBorderElevated,
                radius = SpatialTokens.CardRadius,
            )
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            PulsingStatusDot(
                color = if (starting) SpatialAccents.UnreadBlue else SpatialAccents.WorkingGreen,
                pulsing = starting,
                size = 9.dp,
            )
            Text(
                text = stringResource(
                    if (starting) R.string.spacepro_starting_agent_session
                    else R.string.spacepro_quick_start_prompt,
                ),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Button(
                onClick = { onLaunch("claude") },
                enabled = !starting,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_runtime_claude), style = spatialBodyStyle(), maxLines = 1)
            }
            Button(
                onClick = { onLaunch("codex") },
                enabled = !starting,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
            ) {
                Text(text = stringResource(R.string.spacepro_runtime_codex), style = spatialBodyStyle(), maxLines = 1)
            }
            Button(
                onClick = { onLaunch("antigravity") },
                enabled = !starting,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
            ) {
                Text(text = stringResource(R.string.spacepro_runtime_antigravity), style = spatialBodyStyle(), maxLines = 1)
            }
        }
    }
}

@Composable
private fun MachineTreeSection(
    node: MachineAgentTree,
    machine: Machine?,
    selectedKey: SessionKey?,
    primaryCardKey: SessionKey?,
    interactionsBySession: Map<SessionKey, List<Interaction>>,
    onInspect: (SessionKey) -> Unit,
    onPopOut: (SessionKey) -> Unit,
    onInterrupt: (SessionKey) -> Unit,
    onQuickApprove: (Interaction) -> Unit,
    onOpenRemoteScreen: (() -> Unit)?,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .glassCardSurface(
                fill = SpatialAccents.NeutralSurfaceSoft,
                border = SpatialAccents.GlassBorderSubtle,
                radius = SpatialTokens.CardRadius,
            )
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        // Level 1: Computer Header
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            PulsingStatusDot(
                color = if (node.online) SpatialAccents.WorkingGreen else PicoTheme.colorScheme.labelQuaternary,
                pulsing = node.online && node.workingCount > 0,
                size = 10.dp,
            )
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = node.machineName,
                    style = spatialTitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    Text(
                        text = stringResource(
                            if (node.online) R.string.spacepro_computer_online else R.string.spacepro_computer_offline,
                        ),
                        style = spatialMetaStyle(),
                        color = if (node.online) SpatialAccents.WorkingGreen else PicoTheme.colorScheme.labelTertiary,
                    )
                    if (node.needsYouCount > 0) {
                        Text(
                            text = stringResource(R.string.spacepro_waiting_badge, node.needsYouCount),
                            style = spatialMetaStyle(),
                            color = SpatialAccents.AttentionAmber,
                        )
                    }
                    if (node.workingCount > 0) {
                        Text(
                            text = stringResource(R.string.spacepro_running_badge, node.workingCount),
                            style = spatialMetaStyle(),
                            color = SpatialAccents.WorkingGreen,
                        )
                    }
                }
            }
            if (onOpenRemoteScreen != null) {
                Button(
                    onClick = onOpenRemoteScreen,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_screen) },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_open_remote_screen),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }

        // Level 2: Repositories inside Computer
        node.repos.forEach { repo ->
            RepoTreeBlock(
                repo = repo,
                machine = machine,
                selectedKey = selectedKey,
                primaryCardKey = primaryCardKey,
                interactionsBySession = interactionsBySession,
                onInspect = onInspect,
                onPopOut = onPopOut,
                onInterrupt = onInterrupt,
                onQuickApprove = onQuickApprove,
            )
        }
    }
}

@Composable
private fun RepoTreeBlock(
    repo: AgentRepoGroup,
    machine: Machine?,
    selectedKey: SessionKey?,
    primaryCardKey: SessionKey?,
    interactionsBySession: Map<SessionKey, List<Interaction>>,
    onInspect: (SessionKey) -> Unit,
    onPopOut: (SessionKey) -> Unit,
    onInterrupt: (SessionKey) -> Unit,
    onQuickApprove: (Interaction) -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 6.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_folder),
                contentDescription = null,
                modifier = Modifier.size(18.dp),
                tint = PicoTheme.colorScheme.labelSecondary,
            )
            Text(
                text = repo.repoLabel,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
        }

        // Level 3: Worktrees / Branches inside Repository
        repo.worktrees.forEach { worktree ->
            WorktreeTreeBlock(
                worktree = worktree,
                repoLabel = repo.repoLabel,
                machine = machine,
                selectedKey = selectedKey,
                primaryCardKey = primaryCardKey,
                interactionsBySession = interactionsBySession,
                onInspect = onInspect,
                onPopOut = onPopOut,
                onInterrupt = onInterrupt,
                onQuickApprove = onQuickApprove,
            )
        }
    }
}

@Composable
private fun WorktreeTreeBlock(
    worktree: AgentWorktreeGroup,
    repoLabel: String,
    machine: Machine?,
    selectedKey: SessionKey?,
    primaryCardKey: SessionKey?,
    interactionsBySession: Map<SessionKey, List<Interaction>>,
    onInspect: (SessionKey) -> Unit,
    onPopOut: (SessionKey) -> Unit,
    onInterrupt: (SessionKey) -> Unit,
    onQuickApprove: (Interaction) -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 14.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        val showWorktreeBadge = worktree.worktreeLabel.isNotBlank() && worktree.worktreeLabel != repoLabel
        if (showWorktreeBadge) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_branch),
                    contentDescription = null,
                    modifier = Modifier.size(15.dp),
                    tint = SpatialAccents.UnreadBlue,
                )
                Text(
                    text = worktree.worktreeLabel,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                )
            }
        }

        // Level 4: Live Agent Sessions (Claude Code / Codex / Antigravity / Herdr / Orca)
        worktree.sessions.forEach { session ->
            val pending = interactionsBySession[session.key]?.firstOrNull()
            AgentSessionCard(
                session = session,
                machine = machine,
                pendingInteraction = pending,
                selected = selectedKey == session.key,
                isPrimaryCta = session.key == primaryCardKey,
                onInspect = { onInspect(session.key) },
                onPopOut = { onPopOut(session.key) },
                onInterrupt = { onInterrupt(session.key) },
                onQuickApprove = pending?.takeIf { it.kind == "permission" }?.let { item ->
                    { onQuickApprove(item) }
                },
            )
        }
    }
}

@Composable
private fun FilterChipButton(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
) {
    Chip(
        label = { Text(text = label, style = spatialBodyStyle(), maxLines = 1) },
        onClick = onClick,
        modifier = Modifier
            .spatialHitTarget()
            .then(
                if (selected) {
                    Modifier
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(SpatialAccents.SelectedSurface)
                } else {
                    Modifier
                },
            ),
    )
}

@Composable
private fun AgentSessionCard(
    session: Session,
    machine: Machine?,
    pendingInteraction: Interaction?,
    selected: Boolean,
    isPrimaryCta: Boolean,
    onInspect: () -> Unit,
    onPopOut: () -> Unit,
    onInterrupt: () -> Unit,
    onQuickApprove: (() -> Unit)?,
) {
    val stateColor = agentStateColor(session.foldedState)
    val isPulsing = session.foldedState == AgentState.NeedsYou || session.foldedState == AgentState.Working
    val surfaceColor = if (selected) SpatialAccents.SelectedSurface else SpatialAccents.NeutralSurface
    val borderColor = when {
        session.foldedState == AgentState.NeedsYou -> SpatialAccents.AttentionAmberBorder
        selected -> SpatialAccents.GlassBorderElevated
        else -> SpatialAccents.GlassBorderSubtle
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .glassCardSurface(fill = surfaceColor, border = borderColor, radius = SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(onClick = onInspect)
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            PulsingStatusDot(
                color = stateColor,
                pulsing = isPulsing,
                size = 11.dp,
            )
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = session.displayTitle,
                        style = spatialSubtitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        maxLines = 1,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    val runtimeLabel = session.agentLabel.takeIf(String::isNotBlank)
                    if (runtimeLabel != null) {
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                .background(SpatialAccents.NeutralSurface)
                                .padding(horizontal = 10.dp, vertical = 3.dp),
                        ) {
                            Text(
                                text = runtimeLabel,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 1,
                            )
                        }
                    }
                }
                val subtitle = listOfNotNull(
                    machine?.displayName,
                    session.branch?.takeIf(String::isNotBlank),
                    session.folderName.takeIf(String::isNotBlank),
                ).joinToString(" · ")
                if (subtitle.isNotEmpty()) {
                    Text(
                        text = subtitle,
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                        maxLines = 1,
                    )
                }
            }
            Text(
                text = stringResource(agentStateLabelRes(session.foldedState)),
                style = spatialMetaStyle(),
                color = stateColor,
                maxLines = 1,
            )
        }

        val preview = pendingInteraction?.summary
            ?: session.reasonPreview
            ?: session.activity?.takeIf(String::isNotBlank)
            ?: session.asks?.takeIf(String::isNotBlank)
            ?: session.lastText?.trim()?.take(140)
        if (!preview.isNullOrBlank()) {
            Text(
                text = preview,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
            )
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            // Inline 1-pinch Approve for permission requests, or Answer/Inspect for questions/plans.
            if (onQuickApprove != null) {
                Button(
                    onClick = onQuickApprove,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialAccents.AttentionAmber,
                        contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                    ),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_check) },
                ) {
                    Text(text = stringResource(R.string.spacepro_approve_now), style = spatialBodyStyle(), maxLines = 1)
                }
            } else if (pendingInteraction != null) {
                Button(
                    onClick = onInspect,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialAccents.AttentionAmberContainer,
                        contentColor = SpatialAccents.AttentionAmber,
                    ),
                ) {
                    Text(text = stringResource(R.string.spacepro_answer_now), style = spatialBodyStyle(), maxLines = 1)
                }
            }

            Button(
                onClick = onInspect,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = if (isPrimaryCta && pendingInteraction == null) {
                    ButtonDefaults.buttonColors(
                        containerColor = PicoTheme.colorScheme.fillPrimary,
                        contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                    )
                } else {
                    ButtonDefaults.buttonColors(
                        containerColor = PicoTheme.colorScheme.fillSecondary,
                        contentColor = PicoTheme.colorScheme.labelPrimary,
                    )
                },
            ) {
                Text(text = stringResource(R.string.spacepro_inspect_subwindow), style = spatialBodyStyle(), maxLines = 1)
            }

            Button(
                onClick = onPopOut,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_popout) },
            ) {
                Text(text = stringResource(R.string.spacepro_popout_window), style = spatialBodyStyle(), maxLines = 1)
            }

            if (session.foldedState == AgentState.Working) {
                Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap))
                Spacer(modifier = Modifier.weight(1f))
                Button(
                    onClick = onInterrupt,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = SpatialAccents.DangerContainer,
                        contentColor = SpatialAccents.DangerRed,
                    ),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_stop, tint = SpatialAccents.DangerRed) },
                ) {
                    Text(text = stringResource(R.string.spacepro_interrupt), style = spatialBodyStyle(), maxLines = 1)
                }
            }
        }
    }
}
