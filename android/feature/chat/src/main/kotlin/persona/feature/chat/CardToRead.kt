package persona.feature.chat

import android.content.res.Resources
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.text.selection.DisableSelection
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.CompositingStrategy
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Question
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SettingsApprovalDiff
import persona.core.designsystem.HostingEngine
import persona.core.designsystem.JHostingEngineMark
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCodeBlock
import persona.core.designsystem.JIcon
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.QuestionEvidence
import persona.core.designsystem.SelectableOnItsOwn
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.text
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.ParsedScreenDialog
import persona.core.domain.answer.ParsedScreenOption
import persona.core.domain.answer.answerInDisplayName
import persona.core.domain.answer.normalizedPreview
import persona.core.domain.answer.parseReadOnlyQuestions
import persona.core.domain.answer.permissionSummary
import persona.core.domain.answer.requestCommand
import persona.core.domain.sort.canInterrupt
import java.time.Instant

/**
 * Resolves the exact session a read-only card's Stop button interrupts ([Interaction.sessionKey]) and gates
 * Stop on that session's own [Session.canInterrupt] and reachability (#41762).
 *
 * Returns null (hiding Stop) whenever the card is not `terminal_only`, the page is read-only or offline,
 * the requesting session cannot be resolved by exact [Interaction.sessionKey], that session cannot be
 * interrupted, or its owning manager is offline. Never falls back to [chatSession] for a child task or
 * folded side-session request.
 */
internal fun cardStopSession(
    request: Interaction,
    chatSession: Session?,
    sessionList: List<Session>,
    childSessions: Map<SessionKey, Session> = emptyMap(),
    sideSessions: List<Session> = emptyList(),
    taskAgentSessions: Map<SessionKey, Session> = emptyMap(),
    lookupSessions: List<Session> = emptyList(),
    chatKey: SessionKey? = chatSession?.key,
    readOnly: Boolean = false,
    online: Boolean = true,
    managerOffline: (Session) -> Boolean = { false },
): Session? {
    if (!request.isTerminalOnly || readOnly || !online) return null
    val targetKey = request.sessionKey
    if (targetKey.machineId.isBlank() || targetKey.sessionId.isBlank()) return null
    val target = chatSession?.takeIf { it.key == targetKey }
        ?: sessionList.firstOrNull { it.key == targetKey }
        ?: childSessions[targetKey]
        ?: sideSessions.firstOrNull { it.key == targetKey }
        ?: lookupSessions.firstOrNull { it.key == targetKey }
        ?: taskAgentSessions[GroupKeys.rawKey(targetKey)]
            ?.takeIf {
                chatKey == null || GroupKeys.namespaceOf(targetKey.machineId) == GroupKeys.namespaceOf(chatKey.machineId)
            }
            ?.let { if (it.machineId == targetKey.machineId) it else it.copy(machineId = targetKey.machineId) }
        ?: return null
    if (!target.canInterrupt || managerOffline(target)) return null
    return target
}

/** Soft bottom fade for a scrollable read-only card body when more content remains below (#41220). */
internal fun Modifier.cardToReadScrollFade(enabled: Boolean, ink: Color): Modifier = if (!enabled) this else this
    .graphicsLayer { compositingStrategy = CompositingStrategy.Offscreen }
    .drawWithContent {
        drawContent()
        val fadeStart = (size.height - Tokens.Space.xl.toPx()).coerceAtLeast(0f)
        drawRect(
            Brush.verticalGradient(
                listOf(ink, Tokens.Android.RichText.transparent),
                startY = fadeStart,
                endY = size.height,
            ),
            blendMode = BlendMode.DstIn,
        )
    }

/** Localized guidance saying where a `terminal_only` / `answer_in` card must be answered (#41220). */
fun cardToReadMessage(res: Resources, interaction: Interaction): String =
    interaction.answerInDisplayName?.let { app ->
        res.getString(R.string.chat_card_answer_in_app, app)
    } ?: if (interaction.kind == "screen") {
        res.getString(R.string.chat_card_terminal_only_hooks)
    } else {
        res.getString(R.string.chat_card_terminal_only)
    }

/**
 * Single guidance line under a card that can only be answered in another app or on the computer (#41220),
 * paired with Stop where interrupting the chat still works. Stacks cleanly on phone widths and enlarged
 * font sizes so the Stop button never squeezes the guidance text.
 */
@Composable
fun CardToReadNote(
    interaction: Interaction,
    modifier: Modifier = Modifier,
    onStop: (() -> Unit)? = null,
    stopping: Boolean = false,
) {
    val palette = PersonaTheme.palette
    val res = LocalResources.current
    val message = cardToReadMessage(res, interaction)
    val engine = interaction.answerInDisplayName?.let { HostingEngine.fromId(it) }
    val iconTop = if (LocalDensity.current.fontScale >= 1.2f) Tokens.Space.xs else Tokens.Space.xxs
    val guidance: @Composable (Modifier) -> Unit = { m ->
        Row(
            m.testTag("interaction-card-to-read").semantics(mergeDescendants = true) {},
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalAlignment = Alignment.Top,
        ) {
            if (engine is HostingEngine.Known) {
                JHostingEngineMark(engine.known, Tokens.Size.iconXS, Modifier.padding(top = iconTop))
            } else JIcon(
                PersonaIcons.screen,
                null,
                modifier = Modifier.padding(top = iconTop),
                size = Tokens.Size.markS,
                tint = palette.detailInk,
                decorative = true,
            )
            Text(
                message,
                modifier = Modifier.weight(1f),
                style = PersonaTheme.type.caption,
                color = palette.ink,
            )
        }
    }
    if (onStop == null) {
        guidance(modifier.fillMaxWidth())
        return
    }
    val fontScale = LocalDensity.current.fontScale
    BoxWithConstraints(modifier.fillMaxWidth()) {
        val stack = maxWidth < Tokens.Size.splitPageMin || fontScale >= 1.3f
        val stopButton: @Composable () -> Unit = {
            DisableSelection {
                JButton(
                    text = stringResource(R.string.chat_card_stop),
                    onClick = onStop,
                    modifier = Modifier.testTag("interaction-card-stop"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    enabled = !stopping,
                    loading = stopping,
                )
            }
        }
        if (stack) {
            Column(
                Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                guidance(Modifier.fillMaxWidth())
                Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.CenterEnd) {
                    stopButton()
                }
            }
        } else {
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                guidance(Modifier.weight(1f))
                stopButton()
            }
        }
    }
}

private const val CollapsedCommandLines = 4

/**
 * Read-only permission body for a card answered elsewhere (#41220): shows the description, expandable
 * selectable command or tool summary, and expandable raw tool input without any answer controls.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun CardToReadPermissionBody(interaction: Interaction, full: Boolean) {
    val palette = PersonaTheme.palette
    val diff = remember(interaction) { SettingsApprovalDiff.from(interaction) }
    val summary = remember(interaction) { interaction.permissionSummary() }
    val input = interaction.toolInput as? JsonObject
    val bashCommand = if (interaction.toolName == "Bash") {
        (input?.get("command") as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
    } else null
    val whole = interaction.showsWholeCardLinks
    val codeText = if (diff == null) bashCommand ?: summary.text.text().takeIf { summary.monospace } else null
    var expanded by rememberSaveable(interaction.id, codeText) { mutableStateOf(false) }
    var overflows by remember(interaction.id, codeText) { mutableStateOf(false) }
    val folds = codeText != null && !full && (expanded || overflows)
    var showInput by remember(interaction.id, interaction.toolInput) { mutableStateOf(false) }

    SelectableOnItsOwn {
        Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            interaction.reason?.takeIf { interaction.fromOtherAgent && it.isNotBlank() }?.let {
                CardLinkText(
                    it,
                    style = PersonaTheme.type.callout.copy(color = palette.detailInk),
                    whole = whole,
                )
            }
            if (diff != null) {
                SettingsApprovalDiffView(diff)
            } else if (codeText != null) {
                summary.description?.let { desc ->
                    CardLinkText(
                        desc,
                        style = PersonaTheme.type.callout.copy(color = palette.detailInk),
                        whole = whole,
                    )
                }
                JCodeBlock(
                    remember(codeText) { AnnotatedString(codeText) },
                    modifier = Modifier.testTag("card-to-read-command"),
                    maxLines = if (full || expanded) Int.MAX_VALUE else CollapsedCommandLines,
                    onTextLayout = { result ->
                        // Wrapping depends on the actual phone width, script and text size.
                        overflows = result.lineCount > CollapsedCommandLines ||
                            result.isLineEllipsized(result.lineCount - 1)
                    },
                )
                val extra = summary.text.text()
                if (bashCommand != null && extra != bashCommand && extra != summary.description) {
                    CardLinkText(
                        extra,
                        style = PersonaTheme.type.callout.copy(color = palette.detailInk),
                        whole = whole,
                    )
                }
            } else {
                CardLinkText(
                    summary.text.text(),
                    style = PersonaTheme.type.body.copy(color = palette.ink),
                    whole = whole,
                )
                summary.description?.let { desc ->
                    CardLinkText(
                        desc,
                        style = PersonaTheme.type.caption.copy(color = palette.detailInk),
                        whole = whole,
                    )
                }
            }
            if (folds || interaction.toolInput != null) {
                DisableSelection {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        if (folds) {
                            val toggleExpanded = { expanded = !expanded }
                            JTextButton(
                                text = stringResource(
                                    if (expanded) R.string.chat_command_ask_collapse
                                    else R.string.chat_command_ask_show_all,
                                ),
                                onClick = toggleExpanded,
                                modifier = Modifier.testTag("card-to-read-command-toggle"),
                            )
                        }
                        if (interaction.toolInput != null) {
                            val toggleExpanded = { showInput = !showInput }
                            JTextButton(
                                text = stringResource(
                                    if (showInput) R.string.chat_permission_hide_input
                                    else R.string.chat_permission_show_input,
                                ),
                                onClick = toggleExpanded,
                                modifier = Modifier.testTag("card-to-read-input-toggle"),
                            )
                        }
                    }
                }
            }
            interaction.toolInput?.takeIf { showInput }?.let { rawInput ->
                JCodeBlock(rawInput.toString())
            }
        }
    }
}

/**
 * Read-only questions body for a card answered elsewhere (#41220): displays every question (structured
 * or parsed from orcahost's flattened multi-question payload) with all of its choices, descriptions,
 * and previews in a single selectable block with no answer controls or paging traps.
 */
@Composable
internal fun CardToReadQuestionsBody(interaction: Interaction, full: Boolean) {
    val palette = PersonaTheme.palette
    val blocks = remember(interaction.terminalOnly, interaction.answerIn, interaction.questions) {
        parseReadOnlyQuestions(interaction)
    }
    val recommendedTag = stringResource(persona.core.designsystem.R.string.designsystem_decision_recommended)

    SelectableOnItsOwn {
        Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            if (blocks.isEmpty()) {
                interaction.summary?.takeIf(String::isNotBlank)?.let { summary ->
                    CardLinkText(summary, style = PersonaTheme.type.body.copy(color = palette.ink), inlineCodeStyle = true)
                }
                return@Column
            }
            val multiple = blocks.size > 1
            blocks.forEachIndexed { index, block ->
                key(interaction.id, interaction.createdAt, index) {
                    val itemModifier = if (multiple) {
                        Modifier
                            .fillMaxWidth()
                            .clip(PersonaTheme.shapes.controlShape)
                            .background(palette.sunken)
                            .padding(Tokens.Space.m)
                    } else {
                        Modifier.fillMaxWidth()
                    }
                    Column(itemModifier, verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                        val tags = listOfNotNull(
                            block.header?.takeIf(String::isNotBlank),
                            stringResource(R.string.chat_question_multi).takeIf { block.multiSelect },
                        )
                        if (tags.isNotEmpty()) {
                            DisableSelection {
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                                    tags.forEach { JTag(it) }
                                }
                            }
                        }
                        if (block.question.isNotBlank()) {
                            val asQuestion = Question(
                                question = block.question,
                                header = block.header,
                                body = block.body,
                                bodyFormat = block.bodyFormat,
                                options = block.options,
                                multiSelect = block.multiSelect,
                            )
                            if (interaction.format == "markdown" || !block.body.isNullOrBlank()) {
                                QuestionText(asQuestion, interaction.format)
                            } else {
                                CardLinkText(
                                    block.question,
                                    style = PersonaTheme.type.body.copy(
                                        fontWeight = if (multiple) FontWeight.Medium else FontWeight.Normal,
                                        color = palette.ink,
                                    ),
                                    inlineCodeStyle = true,
                                )
                            }
                        }
                        if (index == 0) QuestionEvidence(interaction.contextView)
                        if (block.options.isNotEmpty()) {
                            Column(
                                Modifier
                                    .fillMaxWidth()
                                    .padding(start = Tokens.Space.s, top = Tokens.Space.xxs),
                                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                            ) {
                                block.options.forEachIndexed { optionIndex, option ->
                                    val display = AnswerBuilder.display(option.label)
                                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                        val bulletLine = if (display.recommended) {
                                            "• ${display.text} ($recommendedTag)"
                                        } else {
                                            "• ${display.text}"
                                        }
                                        CardLinkText(
                                            bulletLine,
                                            style = PersonaTheme.type.callout.copy(
                                                fontWeight = FontWeight.Medium,
                                                color = palette.ink,
                                            ),
                                            inlineCodeStyle = true,
                                        )
                                        option.description?.takeIf(String::isNotBlank)?.let { desc ->
                                            CardLinkText(
                                                desc,
                                                modifier = Modifier.padding(start = Tokens.Space.m),
                                                style = PersonaTheme.type.caption.copy(color = palette.detailInk),
                                                inlineCodeStyle = true,
                                            )
                                        }
                                        option.normalizedPreview?.let { preview ->
                                            QuestionOptionPreview(
                                                preview = preview,
                                                optionLabel = display.text,
                                                identity = "ctr:${interaction.id}:${interaction.createdAt.orEmpty()}:$index:$optionIndex:${if (full) 1 else 0}",
                                                modifier = Modifier.padding(top = Tokens.Space.xs, bottom = Tokens.Space.xs),
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

/** Read-only terminal/screen card body (e.g. Codex hooks review) with selectable text and choices. */
@Composable
internal fun CardToReadScreenBody(
    interaction: Interaction,
    items: List<Item>,
    fallback: ParsedScreenDialog?,
    options: List<ParsedScreenOption>,
    now: Instant,
) {
    val palette = PersonaTheme.palette
    SelectableOnItsOwn {
        Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            if (interaction.secret == true) {
                Text(stringResource(R.string.chat_screen_password_needed), style = PersonaTheme.type.body, color = palette.ink)
                return@Column
            }
            val ask = interaction.dialog?.commandAsk
            if (ask != null) {
                CommandAskContent(ask, now)
            } else {
                interaction.dialog?.header?.takeIf(String::isNotBlank)?.let {
                    DisableSelection { JTag(it) }
                }
                CardLinkText(
                    interaction.dialog?.question ?: fallback?.question ?: interaction.headline.text(),
                    inlineCodeStyle = true,
                )
                val command = interaction.requestCommand(items)
                if (command != null) {
                    Text(stringResource(R.string.chat_screen_full_command), style = PersonaTheme.type.headline, color = palette.ink)
                    JCodeBlock(command.command)
                    Text(
                        stringResource(R.string.chat_screen_command_ids, command.requestId, command.toolUseId),
                        style = PersonaTheme.type.caption,
                        color = palette.detailInk,
                    )
                } else {
                    (interaction.dialog?.detail ?: fallback?.detail)?.let { CardLinkText(it) }
                }
            }
            if (options.isNotEmpty()) {
                Column(
                    Modifier.fillMaxWidth().padding(start = Tokens.Space.s),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    options.forEach { option ->
                        val display = AnswerBuilder.display(option.label)
                        CardLinkText(
                            "• ${numberedOption(option.key, display.text)}",
                            style = PersonaTheme.type.callout.copy(color = palette.ink),
                        )
                        option.detail?.takeIf(String::isNotBlank)?.let { detail ->
                            CardLinkText(
                                detail,
                                modifier = Modifier.padding(start = Tokens.Space.m),
                                style = PersonaTheme.type.caption.copy(color = palette.detailInk),
                            )
                        }
                    }
                }
            }
        }
    }
}
