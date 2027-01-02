package persona.feature.settings

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.MeetingRulesSettings
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingOccurrence
import persona.core.contracts.generated.MeetingBookingSource
import persona.core.contracts.generated.MeetingBookings
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingProviderID
import persona.core.contracts.generated.MeetingProviderStatus
import persona.core.contracts.generated.MeetingRule
import persona.core.contracts.generated.MeetingRuleKind
import persona.core.contracts.generated.MeetingRuleSet
import persona.core.contracts.generated.MeetingRuleSets
import persona.core.contracts.generated.MeetingsUpcoming
import persona.core.hub.HubError
import persona.core.hub.HubFailure

internal fun ruleBooking(
    id: String, title: String? = "Planning", rule: MeetingRuleKind? = MeetingRuleKind.Organizer,
    source: MeetingBookingSource = MeetingBookingSource.Rule, provider: String = "feishu", start: String = "2026-12-16T09:00:00Z",
) = MeetingBooking(MeetingBookingID(id), MeetingProviderID(provider), source = source, rule = rule, title = title,
    next = MeetingBookingOccurrence(start = start))

internal fun ruleSet(vararg rules: MeetingRule, exclude: List<String>? = null) =
    MeetingRuleSet(MeetingRulesProvider, rules.toList(), exclude)

/** A hub's rules in memory: it keeps what it is sent, says what was asked of it, and can refuse or hold an answer. */
internal class FakeMeetingRules(
    var set: MeetingRuleSet? = ruleSet(),
    var booked: List<MeetingBooking> = emptyList(),
    var calendar: MeetingCalendarAccess = MeetingCalendarAccess.Ready,
) : MeetingRulesSettings {
    val asked = mutableListOf<String>()
    val sent = mutableListOf<MeetingRuleSet>()
    var failRead: Exception? = null
    var failBookings: Exception? = null
    var failSave: Exception? = null
    var failSkip: Exception? = null
    var hold: CompletableDeferred<Unit>? = null

    override suspend fun rules(): MeetingRuleSets? {
        asked += "rules"
        val answer = set?.let { MeetingRuleSets(listOf(MeetingRuleSet(MeetingProviderID("other")), it)) }
        failRead?.let { throw it }
        return answer
    }
    override suspend fun setRules(set: MeetingRuleSet): MeetingRuleSet {
        asked += "save"; sent += set
        hold?.await()
        failSave?.let { throw it }
        return set.also { this.set = it }
    }
    override suspend fun bookings(): MeetingBookings {
        asked += "bookings"
        failBookings?.let { throw it }
        return MeetingBookings(booked)
    }
    override suspend fun skip(id: MeetingBookingID) {
        asked += "skip ${id.raw}"
        hold?.await()
        failSkip?.let { throw it }
        booked = booked.filter { it.id != id }
    }
    override suspend fun calendars(): MeetingsUpcoming {
        asked += "calendars"
        return MeetingsUpcoming(listOf(MeetingProviderStatus(MeetingRulesProvider, calendar)))
    }
}

/** Settings › Channels › Lark bot's auto-join rules as their model keeps them (docs/protocol/protocol.md "Auto-join rules"). */
@OptIn(ExperimentalCoroutinesApi::class)
class MeetingRulesModelTest {
    private val refused = HubFailure(HubError.Server, "The hub's words", status = 400, code = "invalid_request")
    private val organizerOn = MeetingRule(MeetingRuleKind.Organizer, on = true)

    private fun TestScope.model(api: FakeMeetingRules) = MeetingRulesModel(api, backgroundScope)
    private val MeetingRulesModel.now get() = state.value

    @Test fun wordsAreSplitInAnyScriptTrimmedAndKeptOnceInAnyCase() {
        assertEquals(listOf("review", "weekly sync", "1:1", "评审", "周会"), // i18n-ignore: a user's own words
            parseMeetingKeywords(" review\uFF0Cweekly   sync; Review ,,1:1\u3001评审\uFF1B\u3000周会\n")) // i18n-ignore: a user's own words
        assertEquals(emptyList<String>(), parseMeetingKeywords(" , \uFF0C"))
    }

    @Test fun aListIsCheckedAgainstTheHubsLimitsBeforeItIsSent() {
        val twenty = List(20) { "w$it" }
        assertNull(meetingKeywordsProblem(twenty))
        assertEquals(MeetingKeywordsProblem.TooMany, meetingKeywordsProblem(twenty + "one more"))
        // Characters as the hub counts them, not UTF-16 units.
        assertNull(meetingKeywordsProblem(listOf("\uD83D\uDE00".repeat(40))))
        assertEquals(MeetingKeywordsProblem.TooLong, meetingKeywordsProblem(listOf("x".repeat(41))))
    }

    @Test fun readsTheProvidersRulesTheirMeetingsAndTheCalendar() = runTest {
        val api = FakeMeetingRules(ruleSet(organizerOn), listOf(ruleBooking("b-1"), ruleBooking("mine", source = MeetingBookingSource.Owner),
            ruleBooking("elsewhere", provider = "other"), ruleBooking("over").copy(next = null)), MeetingCalendarAccess.NeedsGrant)
        val model = model(api)
        assertEquals(MeetingRulesRead.Loading, model.now.read)
        model.load()
        assertTrue(model.now.isOn(MeetingRuleKind.Organizer))
        assertFalse(model.now.isOn(MeetingRuleKind.Accepted))
        assertEquals(listOf("b-1"), model.now.matches.map { it.id.raw })
        assertEquals(MeetingCalendarAccess.NeedsGrant, model.now.ready!!.calendar)
    }

    @Test fun theCalendarIsNotAskedForWhileNoRuleJoins() = runTest {
        val api = FakeMeetingRules(ruleSet(MeetingRule(MeetingRuleKind.Title, on = true)))
        model(api).load()
        assertFalse("calendars" in api.asked)
    }

    @Test fun aHubWithoutRulesHidesThemAndAnyOtherFailureSaysSo() = runTest {
        val old = model(FakeMeetingRules(set = null)).also { it.load() }
        assertEquals(MeetingRulesRead.Hidden, old.now.read)

        val api = FakeMeetingRules().apply { failRead = refused }
        val model = model(api).also { it.load() }
        assertEquals(MeetingRulesRead.Failed, model.now.read)
        // Meetings that cannot be listed are a failure too, never an empty list.
        api.failRead = null; api.failBookings = refused
        model.load()
        assertEquals(MeetingRulesRead.Failed, model.now.read)
        api.failBookings = null
        model.load()
        assertNotNull(model.now.ready)
    }

    @Test fun aQuietReadKeepsTheRulesWhenItFailsAndHidesThemWhenTheHubHasNone() = runTest {
        val api = FakeMeetingRules(ruleSet(organizerOn))
        val model = model(api).also { it.load() }
        api.failRead = refused
        model.load(quiet = true)
        assertTrue(model.now.isOn(MeetingRuleKind.Organizer))
        api.failRead = null; api.set = null
        model.load(quiet = true)
        assertEquals(MeetingRulesRead.Hidden, model.now.read)
    }

    @Test fun aChangeShowsAtOnceAndSendsTheWholeSet() = runTest {
        val future = MeetingRule(MeetingRuleKind.Unknown("room_v2"), on = true)
        val api = FakeMeetingRules(ruleSet(future, MeetingRule(MeetingRuleKind.Title, keywords = listOf("review")), exclude = listOf("1:1")))
        val model = model(api).also { it.load() }
        api.hold = CompletableDeferred()
        backgroundScope.launch { model.setRule(MeetingRuleKind.Accepted, true) }
        runCurrent()
        assertTrue(model.now.isOn(MeetingRuleKind.Accepted) && model.now.saving)
        // Every known kind once, and the one only the hub knows still there: left out, it would be turned off.
        assertEquals(ruleSet(MeetingRule(MeetingRuleKind.Organizer), MeetingRule(MeetingRuleKind.Title, keywords = listOf("review")),
            MeetingRule(MeetingRuleKind.Accepted, on = true), future, exclude = listOf("1:1")), api.sent.single())
        // One change at a time; a skip waits too.
        model.setRule(MeetingRuleKind.Organizer, true)
        model.skip(MeetingBookingID("b-1"))
        assertEquals(1, api.sent.size)
        assertFalse(api.asked.any { it.startsWith("skip") })
        api.hold!!.complete(Unit)
        runCurrent()
        assertFalse(model.now.saving)
        assertTrue(model.now.isOn(MeetingRuleKind.Accepted))
    }

    @Test fun aRefusedChangePutsBackWhatTheHubKeepsAndSaysWhy() = runTest {
        val api = FakeMeetingRules(ruleSet(organizerOn))
        val model = model(api).also { it.load() }
        api.failSave = refused
        model.setRule(MeetingRuleKind.Organizer, false)
        assertTrue(model.now.isOn(MeetingRuleKind.Organizer))
        assertFalse(model.now.saving)
        assertEquals(R.string.settings_meeting_rules_save_failed, model.now.error!!.id)
        model.errorShown()
        assertNull(model.now.error)
    }

    @Test fun aRefusedChangeIsPutBackAlsoWhenTheRulesCannotBeReadAgain() = runTest {
        val api = FakeMeetingRules(ruleSet(organizerOn))
        val model = model(api).also { it.load() }
        api.failSave = refused; api.failRead = HubFailure(HubError.NoNetwork)
        model.setRule(MeetingRuleKind.Accepted, true)
        assertEquals(ruleSet(organizerOn), model.now.ready!!.set)
    }

    @Test fun aChangeWhoseAnswerWasLostShowsWhatTheHubReallyKept() = runTest {
        val api = FakeMeetingRules()
        val model = model(api).also { it.load() }
        api.failSave = HubFailure(HubError.Timeout)
        api.set = ruleSet(organizerOn) // the save arrived, its answer did not
        model.setRule(MeetingRuleKind.Organizer, true)
        assertTrue(model.now.isOn(MeetingRuleKind.Organizer))
    }

    @Test fun theMatchesAreReadRightAfterAChangeAndOnceMoreALittleLater() = runTest {
        val api = FakeMeetingRules()
        val model = model(api).also { it.load() }
        api.asked.clear()
        model.setRule(MeetingRuleKind.Organizer, true)
        runCurrent()
        // The first rule on: whether the calendar can be read is asked now.
        assertEquals(setOf("save", "calendars", "bookings"), api.asked.toSet())
        assertEquals(MeetingCalendarAccess.Ready, model.now.ready!!.calendar)
        api.booked = listOf(ruleBooking("b-1"))
        advanceTimeBy(MeetingMatchesRereadMillis + 1)
        assertEquals(listOf("b-1"), model.now.matches.map { it.id.raw })
        assertEquals(2, api.asked.count { it == "bookings" })
    }

    @Test fun theTitleRuleTurnedOnWithoutAWordSendsNothingUntilOneIsSaved() = runTest {
        val api = FakeMeetingRules()
        val model = model(api).also { it.load() }
        model.setRule(MeetingRuleKind.Title, true)
        assertTrue(model.now.isOn(MeetingRuleKind.Title) && model.now.titleWanted)
        // Turned off again before a word: the hub never heard of it.
        model.editTitleWords("rev")
        model.setRule(MeetingRuleKind.Title, false)
        assertFalse(model.now.isOn(MeetingRuleKind.Title))
        assertEquals("", model.now.titleWords.text)
        assertEquals(0, api.sent.size)

        model.setRule(MeetingRuleKind.Title, true)
        assertFalse(model.now.titleWords.canSave)
        model.editTitleWords("review, Review\uFF0C weekly sync")
        model.saveTitleWords()
        assertEquals(MeetingRule(MeetingRuleKind.Title, on = true, keywords = listOf("review", "weekly sync")), api.sent.single().rule(MeetingRuleKind.Title))
        assertFalse(model.now.titleWanted)
        assertEquals("review, weekly sync", model.now.titleWords.text)
        assertFalse(model.now.titleWords.canSave)
    }

    @Test fun savingTheTitleRulesLastWordAwayTurnsItOff() = runTest {
        val api = FakeMeetingRules(ruleSet(MeetingRule(MeetingRuleKind.Title, on = true, keywords = listOf("review"))))
        val model = model(api).also { it.load() }
        model.editTitleWords(" ")
        model.saveTitleWords()
        assertEquals(MeetingRule(MeetingRuleKind.Title, on = false, keywords = emptyList()), api.sent.single().rule(MeetingRuleKind.Title))
        assertFalse(model.now.isOn(MeetingRuleKind.Title))
    }

    @Test fun wordsTheHubWouldRefuseAreNotSentAndRefusedOnesStayInTheField() = runTest {
        val api = FakeMeetingRules()
        val model = model(api).also { it.load() }
        model.editExcludeWords("x".repeat(41))
        model.saveExcludeWords()
        assertEquals(0, api.sent.size)
        api.failSave = refused
        model.editExcludeWords("interview")
        model.saveExcludeWords()
        assertEquals("interview", model.now.excludeWords.text)
        assertTrue(model.now.excludeWords.canSave)
        api.failSave = null
        model.saveExcludeWords()
        assertEquals(listOf("interview"), api.set!!.excludeKeywords)
        assertNull(model.now.excludeDraft)
    }

    @Test fun theSkipSwitchesSendTheOppositeTheHubKeeps() = runTest {
        val api = FakeMeetingRules()
        val model = model(api).also { it.load() }
        model.setSkipPrivate(false)
        model.setSkipUnanswered(false)
        assertEquals(true to true, api.set!!.includePrivate to api.set!!.includeUnanswered)
        model.setSkipPrivate(true)
        assertEquals(false to true, api.set!!.includePrivate to api.set!!.includeUnanswered)
    }

    @Test fun aSkippedMeetingLeavesAtOnceAndComesBackInItsPlaceOnARefusal() = runTest {
        val api = FakeMeetingRules(ruleSet(organizerOn), listOf(ruleBooking("b-1"), ruleBooking("b-2"), ruleBooking("b-3")))
        val model = model(api).also { it.load() }
        api.hold = CompletableDeferred()
        backgroundScope.launch { model.skip(MeetingBookingID("b-2")) }
        runCurrent()
        assertEquals(listOf("b-1", "b-3"), model.now.matches.map { it.id.raw })
        // A read meanwhile does not bring it back, and a second tap asks nothing more.
        model.load(quiet = true)
        model.skip(MeetingBookingID("b-2"))
        assertEquals(listOf("b-1", "b-3"), model.now.matches.map { it.id.raw })
        assertEquals(1, api.asked.count { it == "skip b-2" })
        api.failSkip = refused
        api.hold!!.complete(Unit)
        runCurrent()
        assertEquals(listOf("b-1", "b-2", "b-3"), model.now.matches.map { it.id.raw })
        assertEquals(R.string.settings_meeting_rules_skip_failed, model.now.error!!.id)

        api.failSkip = null
        model.skip(MeetingBookingID("b-2"))
        advanceUntilIdle()
        assertEquals(listOf("b-1", "b-3"), model.now.matches.map { it.id.raw })
        assertNull(model.now.error)
    }
}
