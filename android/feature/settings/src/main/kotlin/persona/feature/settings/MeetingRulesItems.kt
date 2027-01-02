package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.ImeAction
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.api.ChannelFeature
import persona.core.contracts.api.HubChannel
import persona.core.contracts.api.MeetingRulesSettings
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingRuleKind
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.contracts.parseTime
import persona.core.designsystem.*
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.secondaryPlacementForm

/** The Lark bot's switch the rules depend on: Join online meetings (`hub-channels.feature_meetings`). */
internal const val MeetingsFeature = "meetings"

/** What the channel's page shows of the auto-join rules; [model] is null while the bot joins no meetings. */
internal class MeetingRulesSection(val model: MeetingRulesModel?, val state: MeetingRulesState)

/**
 * The rules' section of [channel]'s page, or null where there is none: another channel, a bot nobody paired, a client or
 * demo without the API, or the section's optional placement hidden, as it is until the owner shows it in Settings ›
 * Interface layout. Nothing is asked of the hub until it shows and the bot joins meetings.
 */
@Composable
internal fun rememberMeetingRulesSection(api: MeetingRulesSettings?, channel: HubChannel?, scope: CoroutineScope): MeetingRulesSection? {
    val feature = channel?.meetingsFeature()
    if (api == null || feature == null || channel.account == null || !meetingRulesShown()) return null
    if (!feature.on) return MeetingRulesSection(null, MeetingRulesState())
    val model = remember(api, scope) { MeetingRulesModel(api, scope) }
    val state by model.state.collectAsStateWithLifecycle()
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    // Read when the page shows, and again quietly each time the app comes back to it.
    LaunchedEffect(model, lifecycle) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) { model.load(quiet = model.state.value.ready != null) }
    }
    val feedback = LocalAppFeedback.current
    val res = LocalResources.current
    LaunchedEffect(model, state.error) {
        val error = state.error ?: return@LaunchedEffect
        feedback?.notice(error.resolve(res), FeedbackStyle.Error)
        model.errorShown()
    }
    return MeetingRulesSection(model, state)
}

internal fun HubChannel.meetingsFeature(): ChannelFeature? =
    features.firstOrNull { it.id == MeetingsFeature }.takeIf { id == LarkBotEntry.CHANNEL }

/** Whether the owner's layout for this window shows the rules; hidden until read, and on a hub without the entry. */
@Composable
private fun meetingRulesShown(): Boolean {
    val placements = LocalConversationPlacements.current ?: return false
    val source = LocalUIPlacementState.current ?: return false
    val state: UIPlacementEditorState = key(source) { source.collectAsStateWithLifecycle().value }
    return placements.meetingAutoJoin(state, secondaryPlacementForm())?.rows.orEmpty().any { it.choice != UIPlacementVisibility.Hidden }
}

/** The rules, right under Join online meetings. Changes run in [scope], the page's; [busy] while the page saves another. */
internal fun LazyListScope.meetingRulesItems(section: MeetingRulesSection, busy: Boolean, scope: CoroutineScope) {
    val model = section.model
    val state = section.state
    if (model == null) {
        item("meeting-rules-off") {
            // Nothing to tap, and not dimmed: the line says what to do first.
            JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.m)) {
                JRow(stringResource(R.string.settings_meeting_rules_title), Modifier.testTag("meeting-rules-off"),
                    subtitle = stringResource(R.string.settings_meeting_rules_needs_join), subtitleLines = Int.MAX_VALUE)
            }
        }
        return
    }
    when (val read = state.read) {
        MeetingRulesRead.Hidden -> Unit
        MeetingRulesRead.Loading -> item("meeting-rules-loading") {
            RulesHeader()
            JGroupItem(GroupPosition.Single) { JRow(stringResource(R.string.settings_meeting_rules_loading), trailing = { JSpinner() }) }
        }
        MeetingRulesRead.Failed -> item("meeting-rules-failed") {
            RulesHeader()
            JNotice(stringResource(R.string.settings_meeting_rules_failed), status = Status.NeedsYou,
                actionLabel = stringResource(R.string.settings_meeting_rules_retry), onAction = { scope.launch { model.load() } })
        }
        is MeetingRulesRead.Ready -> {
            val enabled = !busy && !state.saving
            rules(model, state, enabled, scope)
            exclusions(model, state, read, enabled, scope)
            if (read.set.joins) comingUp(model, state, read, enabled, scope)
        }
    }
}

@Composable
private fun RulesHeader() = JSectionHeader(stringResource(R.string.settings_meeting_rules_title), Modifier.padding(top = Tokens.Space.l))

@Composable
private fun RulesNote(text: String) = SettingsCaption(text, Modifier.padding(horizontal = rowPadding, vertical = Tokens.Space.s))

private fun LazyListScope.rules(model: MeetingRulesModel, state: MeetingRulesState, enabled: Boolean, scope: CoroutineScope) {
    item("meeting-rules-title") {
        RulesHeader()
        RulesNote(stringResource(R.string.settings_meeting_rules_intro))
    }
    itemsIndexed(MeetingRuleKind.ALL, key = { _, it -> "meeting-rule-${it.raw}" }) { index, kind ->
        val on = state.isOn(kind)
        val last = index == MeetingRuleKind.ALL.lastIndex
        val (title, hint) = ruleWords(kind) ?: return@itemsIndexed
        val fields = kind == MeetingRuleKind.Title && on
        JGroupItem(GroupPosition(first = index == 0, last = last && !fields)) {
            JSwitchRow(stringResource(title), on, { scope.launch { model.setRule(kind, it) } }, Modifier.testTag("meeting-rule-${kind.raw}"),
                subtitle = stringResource(hint), enabled = enabled, subtitleLines = Int.MAX_VALUE, titleLines = Int.MAX_VALUE)
        }
        if (fields) JGroupItem(GroupPosition(first = false, last = last)) {
            WordsField(
                "meeting-rules-title-words", state.titleWords, enabled,
                label = stringResource(R.string.settings_meeting_rules_words),
                hint = stringResource(if (state.titleWanted) R.string.settings_meeting_rules_words_needed else R.string.settings_meeting_rules_words_hint),
                placeholder = stringResource(R.string.settings_meeting_rules_words_placeholder),
                onEdit = model::editTitleWords, onSave = { scope.launch { model.saveTitleWords() } },
            )
        }
    }
}

private fun ruleWords(kind: MeetingRuleKind): Pair<Int, Int>? = when (kind) {
    MeetingRuleKind.Organizer -> R.string.settings_meeting_rules_organizer to R.string.settings_meeting_rules_organizer_hint
    MeetingRuleKind.Title -> R.string.settings_meeting_rules_by_title to R.string.settings_meeting_rules_by_title_hint
    MeetingRuleKind.Accepted -> R.string.settings_meeting_rules_accepted to R.string.settings_meeting_rules_accepted_hint
    is MeetingRuleKind.Unknown -> null
}

/** What no rule joins. A switch on keeps those meetings out; the hub keeps the opposite, what it includes. */
private fun LazyListScope.exclusions(
    model: MeetingRulesModel, state: MeetingRulesState, read: MeetingRulesRead.Ready, enabled: Boolean, scope: CoroutineScope,
) {
    item("meeting-rules-never") {
        JSectionHeader(stringResource(R.string.settings_meeting_rules_never), Modifier.padding(top = Tokens.Space.l))
        RulesNote(stringResource(R.string.settings_meeting_rules_declined))
    }
    item("meeting-rules-exclude") {
        JGroupItem(GroupPosition(first = true, last = false)) {
            WordsField(
                "meeting-rules-exclude-words", state.excludeWords, enabled,
                label = stringResource(R.string.settings_meeting_rules_exclude),
                hint = stringResource(R.string.settings_meeting_rules_exclude_hint),
                placeholder = stringResource(R.string.settings_meeting_rules_exclude_placeholder),
                onEdit = model::editExcludeWords, onSave = { scope.launch { model.saveExcludeWords() } },
            )
        }
    }
    item("meeting-rules-private") {
        JGroupItem(GroupPosition(first = false, last = false)) {
            JSwitchRow(stringResource(R.string.settings_meeting_rules_skip_private), read.set.includePrivate != true,
                { scope.launch { model.setSkipPrivate(it) } }, Modifier.testTag("meeting-rules-skip-private"),
                subtitle = stringResource(R.string.settings_meeting_rules_skip_private_hint), enabled = enabled, subtitleLines = Int.MAX_VALUE)
        }
    }
    item("meeting-rules-unanswered") {
        JGroupItem(GroupPosition(first = false, last = true)) {
            JSwitchRow(stringResource(R.string.settings_meeting_rules_skip_unanswered), read.set.includeUnanswered != true,
                { scope.launch { model.setSkipUnanswered(it) } }, Modifier.testTag("meeting-rules-skip-unanswered"),
                subtitle = stringResource(R.string.settings_meeting_rules_skip_unanswered_hint), enabled = enabled,
                subtitleLines = Int.MAX_VALUE, titleLines = Int.MAX_VALUE)
        }
    }
}

/** One list of words typed in a field, sent with Save or the keyboard's Done once it differs from what is kept. */
@Composable
private fun WordsField(
    tag: String, words: MeetingWords, enabled: Boolean, label: String, hint: String, placeholder: String,
    onEdit: (String) -> Unit, onSave: () -> Unit,
) {
    val problem = when (words.problem) {
        MeetingKeywordsProblem.TooMany -> pluralStringResource(R.plurals.settings_meeting_rules_words_too_many, MaxMeetingKeywords, MaxMeetingKeywords)
        MeetingKeywordsProblem.TooLong -> pluralStringResource(R.plurals.settings_meeting_rules_words_too_long, MaxMeetingKeywordLength, MaxMeetingKeywordLength)
        null -> null
    }
    val canSave = enabled && words.canSave
    Column(Modifier.fillMaxWidth().padding(horizontal = rowPadding, vertical = Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        JTextField(words.text, onEdit, Modifier.fillMaxWidth().testTag(tag), label = label, placeholder = placeholder,
            supportingText = problem ?: hint, isError = problem != null, singleLine = true, enabled = enabled,
            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done), keyboardActions = KeyboardActions(onDone = { if (canSave) onSave() }))
        JButton(stringResource(R.string.settings_meeting_rules_save), onSave, Modifier.align(Alignment.End).testTag("$tag-save"),
            kind = JButtonKind.Secondary, size = JButtonSize.Medium, enabled = canSave)
    }
}

/** The meetings the rules booked, next first, each with when, why and Skip. */
private fun LazyListScope.comingUp(
    model: MeetingRulesModel, state: MeetingRulesState, read: MeetingRulesRead.Ready, enabled: Boolean, scope: CoroutineScope,
) {
    val matches = state.matches
    item("meeting-rules-coming-up") {
        JSectionHeader(stringResource(R.string.settings_meeting_rules_coming_up), Modifier.padding(top = Tokens.Space.l))
        val blocked = when (read.calendar) {
            MeetingCalendarAccess.NeedsGrant -> R.string.settings_meeting_rules_calendar_needed
            MeetingCalendarAccess.Unavailable -> R.string.settings_meeting_rules_calendar_unavailable
            else -> null
        }
        if (blocked != null) JInlineStatus(stringResource(blocked), Modifier.padding(vertical = Tokens.Space.s), tone = InlineTone.Caution, maxLines = Int.MAX_VALUE)
        else RulesNote(stringResource(if (matches.isEmpty()) R.string.settings_meeting_rules_no_matches else R.string.settings_meeting_rules_coming_up_hint))
    }
    if (matches.isNotEmpty()) item("meeting-rules-matches") {
        var all by remember { mutableStateOf(false) }
        val shown = if (all) matches else matches.take(ShownMeetingMatches)
        val more = matches.size - shown.size
        Column {
            shown.forEachIndexed { index, booking ->
                key(booking.id) {
                    JGroupItem(GroupPosition(first = index == 0, last = more == 0 && index == shown.lastIndex)) {
                        MatchRow(booking, enabled) { scope.launch { model.skip(booking.id) } }
                    }
                }
            }
            if (more > 0) JGroupItem(GroupPosition(first = false, last = true)) {
                JRow(stringResource(R.string.settings_meeting_rules_show_all), Modifier.testTag("meeting-rules-show-all"),
                    subtitle = pluralStringResource(R.plurals.settings_meeting_rules_more, more, more), chevron = false, onClick = { all = true })
            }
        }
    }
}

@Composable
private fun MatchRow(booking: MeetingBooking, enabled: Boolean, onSkip: () -> Unit) {
    val name = booking.title?.takeIf { it.isNotBlank() } ?: booking.meetingDisplay?.takeIf { it.isNotBlank() }
        ?: stringResource(R.string.settings_meeting_rules_unnamed)
    val at = parseTime(booking.next?.start)?.let { LocalizedFormats.format(it, LocalizedFormats.MONTH_DAY_TIME, currentLocale) }
    val why = when (booking.rule) {
        MeetingRuleKind.Organizer -> stringResource(R.string.settings_meeting_rules_why_organizer)
        MeetingRuleKind.Title -> stringResource(R.string.settings_meeting_rules_why_title)
        MeetingRuleKind.Accepted -> stringResource(R.string.settings_meeting_rules_why_accepted)
        is MeetingRuleKind.Unknown, null -> null
    }
    val skip = stringResource(R.string.settings_meeting_rules_skip_named, name)
    JRow(name, Modifier.testTag("meeting-rules-match-${booking.id.raw}"), subtitle = listOfNotNull(at, why).joinToString(" · ").ifEmpty { null },
        subtitleLines = 2, titleLines = 2, trailing = {
            JButton(stringResource(R.string.settings_meeting_rules_skip), onSkip,
                Modifier.semantics { contentDescription = skip }.testTag("meeting-rules-skip-${booking.id.raw}"),
                kind = JButtonKind.Secondary, size = JButtonSize.Small, enabled = enabled)
        })
}
