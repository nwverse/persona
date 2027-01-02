package persona.feature.settings

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.MeetingRulesSettings
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingSource
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingProviderID
import persona.core.contracts.generated.MeetingRule
import persona.core.contracts.generated.MeetingRuleKind
import persona.core.contracts.generated.MeetingRuleSet
import persona.core.designsystem.failureReasonText

// The owner's auto-join rules in the Lark bot's channel page (docs/protocol/protocol.md "Auto-join rules", web
// `meeting-rules.ts`): the hub decides what a rule matches and books, this keeps the edits made here. Drawn by
// MeetingRulesItems.kt.

/** The provider these rules are for: the one the Lark bot joins meetings at. */
internal val MeetingRulesProvider = MeetingProviderID(LarkBotEntry.CHANNEL)

/** The most words one list takes, and the longest one: the hub refuses more. */
internal const val MaxMeetingKeywords = 20
internal const val MaxMeetingKeywordLength = 40

/** How many of the meetings the rules booked are listed before Show all. */
internal const val ShownMeetingMatches = 5

/** How long after a change the matches are read once more: the hub may read the calendar first. */
internal const val MeetingMatchesRereadMillis = 4_000L

/** The separators people type in any language: commas, the ideographic comma, semicolons and new lines. */
private val KeywordSeparators = Regex("[,\uFF0C\u3001;\uFF1B\n]")
private val Spaces = Regex("[\\s\\p{Z}]+")

/** The words typed in one field: one-spaced, without empty ones or repeats in any case. */
internal fun parseMeetingKeywords(text: String): List<String> =
    text.split(KeywordSeparators).map { it.replace(Spaces, " ").trim() }.filter { it.isNotEmpty() }.distinctBy { it.lowercase() }

internal fun meetingKeywordsText(words: List<String>?): String = words.orEmpty().joinToString(", ")

/** Why a list cannot be sent, null when it can. */
internal enum class MeetingKeywordsProblem { TooMany, TooLong }

internal fun meetingKeywordsProblem(words: List<String>): MeetingKeywordsProblem? = when {
    words.size > MaxMeetingKeywords -> MeetingKeywordsProblem.TooMany
    words.any { it.codePointCount(0, it.length) > MaxMeetingKeywordLength } -> MeetingKeywordsProblem.TooLong
    else -> null
}

/** The rule of [kind]; off when the hub listed none. */
internal fun MeetingRuleSet.rule(kind: MeetingRuleKind): MeetingRule = rules.firstOrNull { it.kind == kind } ?: MeetingRule(kind)

/**
 * This set with the rule of [kind] changed: every kind this app knows once, in the hub's order, then the ones only the
 * hub knows as they came. The set is sent whole, so a rule left out would be turned off.
 */
internal fun MeetingRuleSet.withRule(kind: MeetingRuleKind, change: (MeetingRule) -> MeetingRule): MeetingRuleSet =
    copy(rules = MeetingRuleKind.ALL.map { if (it == kind) change(rule(it)) else rule(it) } + rules.filter { it.kind !in MeetingRuleKind.ALL })

/** Whether some rule joins meetings: a title rule does only with a word. */
internal val MeetingRuleSet.joins: Boolean
    get() = rules.any { it.on == true && (it.kind != MeetingRuleKind.Title || !it.keywords.isNullOrEmpty()) }

/** The bookings the rules made at [provider], in the hub's order (the next one first). */
internal fun List<MeetingBooking>.ofRules(provider: MeetingProviderID = MeetingRulesProvider): List<MeetingBooking> =
    filter { it.source == MeetingBookingSource.Rule && it.provider == provider && it.next != null }

internal sealed interface MeetingRulesRead {
    data object Loading : MeetingRulesRead
    /** This hub has no rules to show here: an older one, or one that joins no meetings at the provider. */
    data object Hidden : MeetingRulesRead
    data object Failed : MeetingRulesRead
    /** [calendar] is null until asked, which is once a rule joins meetings, or when it could not be read. */
    data class Ready(
        val set: MeetingRuleSet,
        val matches: List<MeetingBooking> = emptyList(),
        val calendar: MeetingCalendarAccess? = null,
    ) : MeetingRulesRead
}

internal data class MeetingRulesState(
    val read: MeetingRulesRead = MeetingRulesRead.Loading,
    /** A change is under way: shown already, and put back when the hub refuses it. */
    val saving: Boolean = false,
    /** The title rule was turned on without a word: its field is open, and nothing is sent until one is saved. */
    val titleWanted: Boolean = false,
    /** What is typed in the two word fields; null follows what the hub keeps. */
    val titleDraft: String? = null,
    val excludeDraft: String? = null,
    /** Meetings being skipped: off the list already, back on it when the hub refuses. */
    val skipping: Set<MeetingBookingID> = emptySet(),
    /** Why the last change did not go; said once. */
    val error: ResText? = null,
) {
    val ready: MeetingRulesRead.Ready? get() = read as? MeetingRulesRead.Ready
    val matches: List<MeetingBooking> get() = ready?.matches.orEmpty().filter { it.id !in skipping }

    fun isOn(kind: MeetingRuleKind): Boolean =
        ready?.set?.rule(kind)?.on == true || (kind == MeetingRuleKind.Title && titleWanted)

    val titleWords: MeetingWords get() = MeetingWords(ready?.set?.rule(MeetingRuleKind.Title)?.keywords, titleDraft)
    val excludeWords: MeetingWords get() = MeetingWords(ready?.set?.excludeKeywords, excludeDraft)
}

/** One word field: what the hub keeps and what is typed over it. */
internal class MeetingWords(kept: List<String>?, draft: String?) {
    private val keptText = meetingKeywordsText(kept)
    val text: String = draft ?: keptText
    val words: List<String> = parseMeetingKeywords(text)
    val problem: MeetingKeywordsProblem? = meetingKeywordsProblem(words)
    val canSave: Boolean = problem == null && meetingKeywordsText(words) != keptText
}

/** Its changes run one at a time; what a change starts afterwards (reading the matches again) runs in [scope], the page's. */
internal class MeetingRulesModel(private val api: MeetingRulesSettings, private val scope: CoroutineScope) {
    private val mutable = MutableStateFlow(MeetingRulesState())
    val state = mutable.asStateFlow()

    // Each read keeps its number: an answer that a later read or change overtook is dropped.
    private var loads = 0
    private var matchReads = 0
    private var later: Job? = null

    /** Reads the rules and what they booked. [quiet] keeps the rules on screen, also when this read fails. */
    suspend fun load(quiet: Boolean = false) {
        if (state.value.saving) return
        val n = ++loads
        if (!quiet) mutable.update { it.copy(read = MeetingRulesRead.Loading) }
        val read = read()
        if (n != loads) return
        mutable.update { if (read == MeetingRulesRead.Failed && it.ready != null) it else it.copy(read = read) }
    }

    private suspend fun read(): MeetingRulesRead = try {
        val set = api.rules()?.sets?.firstOrNull { it.provider == MeetingRulesProvider }
        if (set == null) MeetingRulesRead.Hidden else coroutineScope {
            val calendar = if (set.joins) async { calendar() } else null
            MeetingRulesRead.Ready(set, api.bookings().bookings.ofRules(), calendar?.await())
        }
    } catch (cancelled: CancellationException) { throw cancelled }
    catch (_: Exception) { MeetingRulesRead.Failed }

    private suspend fun calendar(): MeetingCalendarAccess? = try {
        api.calendars().providers.firstOrNull { it.provider == MeetingRulesProvider }?.calendar
    } catch (cancelled: CancellationException) { throw cancelled }
    catch (_: Exception) { null }

    private suspend fun readMatches() {
        val n = ++matchReads
        val matches = try { api.bookings().bookings.ofRules() }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (_: Exception) { return } // the list keeps what it shows; the next visit reads it again
        if (n == matchReads) ready { it.copy(matches = matches) }
    }

    private fun ready(change: (MeetingRulesRead.Ready) -> MeetingRulesRead.Ready) =
        mutable.update { s -> s.ready?.let { s.copy(read = change(it)) } ?: s }

    suspend fun setRule(kind: MeetingRuleKind, on: Boolean) {
        val set = state.value.ready?.set ?: return
        if (kind == MeetingRuleKind.Title) {
            if (on && set.rule(kind).keywords.isNullOrEmpty()) return mutable.update { it.copy(titleWanted = true) }
            // Turned off before a word was saved: the hub never heard of it.
            if (!on && set.rule(kind).on != true) return mutable.update { it.copy(titleWanted = false, titleDraft = null) }
        }
        val saved = save { it.withRule(kind) { rule -> rule.copy(on = on) } }
        if (saved && kind == MeetingRuleKind.Title && !on) mutable.update { it.copy(titleDraft = null) }
    }

    fun editTitleWords(text: String) = mutable.update { it.copy(titleDraft = text) }

    fun editExcludeWords(text: String) = mutable.update { it.copy(excludeDraft = text) }

    /** Saving the title rule's words turns it on; saving none turns it off. */
    suspend fun saveTitleWords() {
        val typed = state.value.titleWords
        if (!typed.canSave) return
        if (save { it.withRule(MeetingRuleKind.Title) { rule -> rule.copy(on = typed.words.isNotEmpty(), keywords = typed.words) } })
            mutable.update { it.copy(titleWanted = false, titleDraft = it.titleDraft.takeIf { now -> now != typed.text }) }
    }

    suspend fun saveExcludeWords() {
        val typed = state.value.excludeWords
        if (!typed.canSave) return
        if (save { it.copy(excludeKeywords = typed.words) })
            mutable.update { it.copy(excludeDraft = it.excludeDraft.takeIf { now -> now != typed.text }) }
    }

    suspend fun setSkipPrivate(on: Boolean) { save { it.copy(includePrivate = !on) } }

    suspend fun setSkipUnanswered(on: Boolean) { save { it.copy(includeUnanswered = !on) } }

    /** Shows the changed set at once and sends it whole; a refusal puts back what the hub keeps. */
    private suspend fun save(change: (MeetingRuleSet) -> MeetingRuleSet): Boolean {
        val before = state.value.ready?.takeUnless { state.value.saving } ?: return false
        val next = change(before.set)
        loads++ // a read that began before this change no longer says what is kept
        mutable.update { it.copy(read = before.copy(set = next), saving = true, error = null) }
        val kept = try { api.setRules(next) } catch (error: Exception) {
            ready { it.copy(set = before.set) }
            mutable.update { it.copy(saving = false) }
            if (error is CancellationException) throw error
            mutable.update { it.copy(error = ResText.of(R.string.settings_meeting_rules_save_failed, failureReasonText(error))) }
            // A refusal may mean the rules changed elsewhere, and a lost answer may have been a save.
            load(quiet = true)
            return false
        }
        ready { it.copy(set = kept) }
        mutable.update { it.copy(saving = false) }
        later?.cancel()
        later = scope.launch {
            if (kept.joins && state.value.ready?.calendar == null) launch { calendar()?.let { now -> ready { it.copy(calendar = now) } } }
            readMatches()
            delay(MeetingMatchesRereadMillis)
            readMatches()
        }
        return true
    }

    suspend fun skip(id: MeetingBookingID) {
        if (state.value.saving || id in state.value.skipping) return
        mutable.update { it.copy(skipping = it.skipping + id, error = null) }
        try {
            api.skip(id)
            // Reads that began before the skip may still list it.
            loads++
            matchReads++
            ready { it.copy(matches = it.matches.filter { booking -> booking.id != id }) }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) {
            mutable.update { it.copy(error = ResText.of(R.string.settings_meeting_rules_skip_failed, failureReasonText(error))) }
            scope.launch { readMatches() }
        } finally { mutable.update { it.copy(skipping = it.skipping - id) } }
    }

    fun errorShown() = mutable.update { it.copy(error = null) }
}
