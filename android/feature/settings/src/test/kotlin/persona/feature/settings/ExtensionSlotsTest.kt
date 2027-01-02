package persona.feature.settings

import persona.core.contracts.ExtensionUiEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.*
import persona.core.designsystem.icons.PhIcons
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.io.IOException

// Extensions' UI slots on Android (docs/extensions/extensions.md "UI slots"): what Settings › Extensions, the settings tab's badge and
// machines' pages get from the hub's list, and the badge events.
/** Robolectric for the words: the app's strings in Simplified Chinese (robolectric.properties). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ExtensionSlotsTest {
    private val res get() = ApplicationProvider.getApplicationContext<android.content.Context>().resources

    private fun nav(id: String, badge: String? = null, icon: String? = "chart") =
        ExtensionUiPlace("example-gateway", id, "用量 $id", "nav_page", icon = icon, badge = badge?.let { ExtensionViewBadge(it, "danger") })

    private val card = ExtensionUiPlace("example-gateway", "today", "今天的用量", "overview_card", size = "compact", opens = "usage")
    private val section = ExtensionUiPlace("example-gateway", "gpu", "网关调用", "machine_section")

    private class FakeSlots(var places: List<ExtensionUiPlace>) : ExtensionApiStub() {
        val asked = mutableListOf<String>()
        var fail: Exception? = null
        /** Holds answers back; each is still the list as it was when it was asked for. */
        var hold: CompletableDeferred<Unit>? = null
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?): List<ExtensionUiPlace> {
            asked += placement
            fail?.let { throw it }
            val answer = places
            hold?.await()
            return answer
        }
    }

    @Test fun theSettingsTabAddsTheNavPagesBadgesUp() {
        assertEquals(SlotBadge(5), ExtensionSlotText.tabBadge(listOf(nav("a", "3"), nav("b", "2"), nav("c", "新"), nav("d"))))
        // Only words: a dot, no number.
        assertEquals(SlotBadge(0, dot = true), ExtensionSlotText.tabBadge(listOf(nav("a", "新"), nav("b", " "))))
        assertEquals(SlotBadge(), ExtensionSlotText.tabBadge(listOf(nav("a"))))
        // Only nav pages have badges.
        assertEquals(SlotBadge(), ExtensionSlotText.tabBadge(listOf(card.copy(badge = ExtensionViewBadge("9")))))
    }

    @Test fun iconsFromTheFixedListAndTheExtensionsOtherwise() {
        assertSame(PhIcons.ChartBar, ExtensionSlotText.icon("chart"))
        assertSame(PhIcons.Coins, ExtensionSlotText.icon("money"))
        assertSame(PhIcons.CalendarBlank, ExtensionSlotText.icon("calendar"))
        assertSame(PhIcons.List, ExtensionSlotText.icon("list"))
        assertSame(PhIcons.PuzzlePiece, ExtensionSlotText.icon("plugin"))
        assertSame(PhIcons.PuzzlePiece, ExtensionSlotText.icon("rocket"))
        assertSame(PhIcons.PuzzlePiece, ExtensionSlotText.icon(null))
    }

    @Test fun aCardOpensThePageItNames() {
        val places = listOf(nav("usage"), card)
        assertEquals("用量 usage", ExtensionSlotText.opened(places, card)?.title)
        // A page that is not listed (an extension_page) still opens, under the card's title.
        assertEquals("今天的用量", ExtensionSlotText.opened(listOf(card.copy(opens = "home")), card.copy(opens = "home"))?.title)
        assertNull(ExtensionSlotText.opened(places, card.copy(opens = null)))
    }

    // Read only on a hub with extension_ui_slots while it is online, all slots at once (no placement); a placement this app
    // does not know is ignored; extension_ui events change one nav page's badge, none clears it.
    @Test fun readsTheSlotsAndAppliesBadgeEvents() = runTest {
        val api = FakeSlots(listOf(nav("usage", "3"), card, section, ExtensionUiPlace("example-gateway", "bar", "工具栏", "session_action"),
            ExtensionUiPlace("example-gateway", "home", "概况", "plugin_page")))
        val slotsOn = MutableStateFlow(false)
        val online = MutableStateFlow(true)
        val events = MutableSharedFlow<ExtensionUiEvent>()
        val slots = ExtensionSlots(api, slotsOn, events)
        backgroundScope.launch { slots.run(online) }
        runCurrent()
        assertTrue(api.asked.isEmpty())
        slots.load()
        assertTrue("an older hub is never asked", api.asked.isEmpty())
        slotsOn.value = true
        runCurrent()
        // All slots at once, then the inbox items' pages, which are listed by their placement only.
        assertEquals(listOf("", "inbox_item"), api.asked)
        val state = slots.state.value
        assertTrue(state.available)
        assertEquals(listOf("usage"), state.navPages.map { it.id })
        assertEquals(listOf("today"), state.cards.map { it.id })
        assertEquals(listOf("gpu"), state.machineSections.map { it.id })
        assertEquals(3, state.places.size)
        assertEquals(SlotBadge(3), state.tabBadge)

        events.emit(ExtensionUiEvent("example-gateway", "usage", ExtensionViewBadge("7", "caution")))
        runCurrent()
        assertEquals("7", slots.state.value.navPages.single().badge?.text)
        assertEquals(SlotBadge(7), slots.state.value.tabBadge)
        events.emit(ExtensionUiEvent("example-gateway", "today", ExtensionViewBadge("1")))
        events.emit(ExtensionUiEvent("other", "usage", ExtensionViewBadge("1")))
        runCurrent()
        assertNull(slots.state.value.cards.single().badge)
        assertEquals(SlotBadge(7), slots.state.value.tabBadge)
        events.emit(ExtensionUiEvent("example-gateway", "usage", null))
        runCurrent()
        assertNull(slots.state.value.navPages.single().badge)

        // Back online: read again. A failure keeps what was there.
        online.value = false
        runCurrent()
        api.fail = HubFailure(HubError.Server, "坏了", status = 500)
        online.value = true
        runCurrent()
        assertEquals(4, api.asked.size)
        assertEquals("扩展的入口读不到：坏了", slots.state.value.error?.text(res))
        assertEquals(1, slots.state.value.navPages.size)

        // The hub lost extension_ui_slots (another hub selected, an older one): nothing is drawn.
        slotsOn.value = false
        runCurrent()
        assertEquals(ExtensionSlotsState(), slots.state.value)
    }

    @Test fun fullPagesKeepTheSealedDescriptorWithoutAddingSettingsRows() = runTest {
        val page = nav("report").copy(placement = "extension_page", manager = "work", fallbackUi = "plain",
            webBundle = persona.core.contracts.generated.ExtensionWebBundle(persona.core.contracts.generated.ExtensionWebBundleTier.Static, "index.html"))
        val api = FakeSlots(listOf(page, nav("usage")))
        val slots = ExtensionSlots(api, MutableStateFlow(true), MutableSharedFlow())
        backgroundScope.launch { slots.run(MutableStateFlow(true)) }
        runCurrent()
        val state = slots.state.value
        assertEquals(listOf("usage"), state.navPages.map { it.id })
        assertEquals(page, state.webPage(page.extension, "report", "work"))
        assertNull(state.webPage(page.extension, "report", "other"))
    }

    // ---- "Show badge in navigation" (#53043)

    private fun page(extension: String, id: String, badge: String?, off: Boolean = false) =
        ExtensionUiPlace(extension, id, id, "nav_page", badge = badge?.let { ExtensionViewBadge(it) }, badgeOff = off)

    /** A badge event; [off] is the extension's preference the hub says with it, null from a hub without one. */
    private fun event(extension: String, id: String, badge: String?, off: Boolean? = null, manager: String? = null) =
        ExtensionUiEvent(extension, id, badge?.let { ExtensionViewBadge(it) }, manager = manager, badgeOff = off)

    /** The slots of a hub that is online, its list read. */
    private fun TestScope.slots(api: FakeSlots, available: Flow<Boolean> = MutableStateFlow(true)): ExtensionSlots {
        val slots = ExtensionSlots(api, available, emptyFlow())
        backgroundScope.launch { slots.run(MutableStateFlow(true)) }
        runCurrent()
        return slots
    }

    /** The switch turned [on] or off; the test gives the hub's answer: true is saved. */
    private fun TestScope.choose(slots: ExtensionSlots, on: Boolean, manager: String = "assistant"): CompletableDeferred<Boolean> {
        val answer = CompletableDeferred<Boolean>()
        backgroundScope.launch { slots.chooseNavBadge(manager, "calendar", on) { answer.await() } }
        runCurrent()
        return answer
    }

    private val ExtensionSlots.total get() = state.value.tabBadge
    private fun ExtensionSlots.rawBadge(id: String) = state.value.navPages.single { it.id == id }.badge?.text

    /** The cases every client replays: the hub's list, then its events, give the total and what each entry shows. */
    @Test fun navigationCountsTheSharedCases() = runTest {
        val file = File(System.getProperty("persona.repo.root"), "spec/fixtures/navigation/extension-badges.json")
        val cases = JsonCodec.parseToJsonElement(file.readText()).jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
        assertTrue(cases.isNotEmpty())
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val input = case.getValue("input").jsonObject
            val slots = slots(FakeSlots(JsonCodec.decodeFromJsonElement(ListSerializer(ExtensionUiPlace.serializer()), input.getValue("places"))))
            input["events"]?.jsonArray.orEmpty().forEach { slots.badge(ServerEvent.decode(it) as ExtensionUiEvent) }
            val expected = case.getValue("expected").jsonObject
            val total = expected.getValue("total").jsonObject
            assertEquals(name, SlotBadge(total.getValue("count").jsonPrimitive.int, total.getValue("dot").jsonPrimitive.boolean), slots.total)
            assertEquals(name, expected.getValue("entries").jsonObject.mapValues { it.value.jsonPrimitive.content },
                slots.state.value.navPages.associate { "${it.extension}/${it.id}" to it.navBadge?.text.orEmpty() })
        }
    }

    // A list read's answer may be from before what the hub pushed meanwhile: that goes on top of it, and nothing is read again.
    @Test fun aListReadKeepsWhatWasPushedWhileItWasUnderWay() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12"), page("calendar", "invites", "2"), page("tracker", "open", "1")))
        val slots = slots(api)
        val asked = api.asked.size
        val answer = CompletableDeferred<Unit>().also { api.hold = it }
        backgroundScope.launch { slots.load() }
        runCurrent()
        slots.badge(event("calendar", "agenda", "15", off = true))
        slots.badge(event("tracker", "open", "3"))
        answer.complete(Unit)
        runCurrent()
        assertEquals(SlotBadge(3), slots.total)
        assertEquals("15", slots.rawBadge("agenda"))
        assertEquals("the list and the inbox items, once each", asked + 2, api.asked.size)
        // Only on that answer: the next one is the hub's own word again.
        slots.load()
        assertEquals(SlotBadge(15), slots.total)
    }

    @Test fun aSwitchBeingSavedHoldsAgainstOlderPushesAndReads() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12"), page("calendar", "invites", "2"), page("tracker", "open", "1")))
        val slots = slots(api)
        val answer = choose(slots, on = false)
        assertEquals("before any answer", SlotBadge(1), slots.total)
        // Every badge says the preference again: the old one, until the hub has taken the new.
        for (badge in listOf("13", "14", "14")) {
            slots.badge(event("calendar", "agenda", badge, off = false))
            assertEquals(SlotBadge(1), slots.total)
            assertEquals(badge, slots.rawBadge("agenda"))
        }
        slots.load()
        assertEquals("a list read meanwhile", SlotBadge(1), slots.total)
        val old = CompletableDeferred<Unit>().also { api.hold = it }
        backgroundScope.launch { slots.load() }
        runCurrent()
        api.hold = null
        api.places = listOf(page("calendar", "agenda", "14", off = true), page("calendar", "invites", "2", off = true), page("tracker", "open", "1"))
        answer.complete(true)
        runCurrent()
        assertEquals("the list read after the answer has it", emptyMap<Any, Any>(), slots.state.value.navBadgeChoices)
        assertEquals(SlotBadge(1), slots.total)
        // The read from before the answer ends only now, and its older list is not taken.
        old.complete(Unit)
        runCurrent()
        assertEquals(SlotBadge(1), slots.total)
        // The badges stayed what they are, so turning it on again counts the latest ones.
        assertEquals("14", slots.rawBadge("agenda"))
        choose(slots, on = true)
        assertEquals(SlotBadge(17), slots.total)
    }

    // The reply and the events travel apart. Another device turned it back on right after this one, and that came first.
    @Test fun aLateReplyDoesNotUndoWhatTheHubSaidAfterIt() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12")))
        val slots = slots(api)
        val answer = choose(slots, on = false)
        slots.badge(event("calendar", "agenda", "12", off = false))
        val read = CompletableDeferred<Unit>().also { api.hold = it }
        answer.complete(true)
        runCurrent()
        assertEquals("until the list read after the reply is in", SlotBadge(0), slots.total)
        read.complete(Unit)
        runCurrent()
        assertEquals(SlotBadge(12), slots.total)
        assertEquals(true, slots.state.value.navBadge(null, "calendar"))
    }

    @Test fun aSwitchNotSavedShowsWhatTheHubSaidMeanwhile() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12"), page("tracker", "open", "1")))
        val slots = slots(api)
        val asked = api.asked.size
        choose(slots, on = false).complete(false)
        runCurrent()
        assertEquals(SlotBadge(13), slots.total)
        // Another device turned it off before this one's was refused: that stays, not what was here before the tap.
        val answer = choose(slots, on = false)
        slots.badge(event("calendar", "agenda", "14", off = true))
        answer.complete(false)
        runCurrent()
        assertEquals(SlotBadge(1), slots.total)
        assertEquals("14", slots.rawBadge("agenda"))
        assertEquals("nothing was saved, so nothing is read again", asked, api.asked.size)
    }

    @Test fun aSavedSwitchHoldsWhenTheListReadAfterItFails() = runTest {
        for (next in listOf("event", "list")) {
            val api = FakeSlots(listOf(page("calendar", "agenda", "12"), page("tracker", "open", "1")))
            val slots = slots(api)
            val answer = choose(slots, on = false)
            val read = CompletableDeferred<Unit>().also { api.hold = it }
            answer.complete(true)
            runCurrent()
            // While that read is under way, a badge may still be from before the change.
            slots.badge(event("calendar", "agenda", "13", off = false))
            read.completeExceptionally(IOException("offline"))
            runCurrent()
            api.hold = null
            assertEquals(next, SlotBadge(1), slots.total)
            // Neither a badge without the preference nor another extension's settles it.
            slots.badge(event("calendar", "agenda", "14"))
            slots.badge(event("tracker", "open", "2", off = false))
            assertEquals(next, SlotBadge(2), slots.total)
            if (next == "event") slots.badge(event("calendar", "agenda", "15", off = false))
            else {
                api.places = listOf(page("calendar", "agenda", "15"), page("tracker", "open", "2"))
                slots.load()
            }
            assertEquals(next, SlotBadge(17), slots.total)
        }
    }

    /** Turned off on the hub, but the list read that would show it failed: 13 with the calendar's badges, 1 without. */
    private suspend fun TestScope.turnedOffUnread(api: FakeSlots): ExtensionSlots {
        val slots = slots(api)
        val off = choose(slots, on = false)
        val read = CompletableDeferred<Unit>().also { api.hold = it }
        off.complete(true)
        runCurrent()
        read.completeExceptionally(IOException("offline"))
        runCurrent()
        api.hold = null
        assertEquals(SlotBadge(1), slots.total)
        return slots
    }

    @Test fun aFailedSwitchShowsTheSavedOneBeforeItUntilTheHubSettlesThat() = runTest {
        for (next in listOf("event", "list")) {
            val api = FakeSlots(listOf(page("calendar", "agenda", "12"), page("tracker", "open", "1")))
            val slots = turnedOffUnread(api)
            val on = choose(slots, on = true)
            assertEquals(next, SlotBadge(13), slots.total)
            on.complete(false)
            runCurrent()
            assertEquals("$next: the hub still has it off", SlotBadge(1), slots.total)
            assertEquals(next, false, slots.state.value.navBadge(null, "calendar"))
            if (next == "event") slots.badge(event("calendar", "agenda", "15", off = false))
            else {
                api.places = listOf(page("calendar", "agenda", "15"), page("tracker", "open", "1"))
                slots.load()
            }
            assertEquals(next, SlotBadge(16), slots.total)
        }
    }

    @Test fun aSavedSwitchSettledDuringTheNextOneDoesNotComeBack() = runTest {
        for (next in listOf("event", "list")) {
            val api = FakeSlots(listOf(page("calendar", "agenda", "12"), page("tracker", "open", "1")))
            val slots = turnedOffUnread(api)
            val on = choose(slots, on = true)
            // Another device turned it on meanwhile.
            if (next == "event") slots.badge(event("calendar", "agenda", "15", off = false))
            else {
                api.places = listOf(page("calendar", "agenda", "15"), page("tracker", "open", "1"))
                slots.load()
            }
            on.complete(false)
            runCurrent()
            assertEquals(next, SlotBadge(16), slots.total)
        }
    }

    @Test fun theEndOfAnEarlierSwitchLeavesALaterOneAlone() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12")))
        val slots = slots(api)
        val first = choose(slots, on = false)
        assertFalse("one save at a time", slots.chooseNavBadge("assistant", "calendar", on = true) { throw AssertionError("sent beside the first") })
        api.places = listOf(page("calendar", "agenda", "12", off = true))
        val read = CompletableDeferred<Unit>().also { api.hold = it }
        first.complete(true)
        runCurrent()
        choose(slots, on = true)
        read.complete(Unit)
        runCurrent()
        assertEquals("the first one's list says off", SlotBadge(12), slots.total)
    }

    @Test fun aReconnectDuringTheSaveKeepsTheSwitch() = runTest {
        val available = MutableStateFlow(true)
        val slots = slots(FakeSlots(listOf(page("calendar", "agenda", "12"), page("tracker", "open", "1"))), available)
        val answer = choose(slots, on = false)
        available.value = false
        runCurrent()
        available.value = true
        runCurrent()
        assertEquals(SlotBadge(1), slots.total)
        answer.complete(false)
        runCurrent()
        assertEquals(SlotBadge(13), slots.total)
    }

    // The entries are the default manager's: another manager's copy has a preference of its own (#1834).
    @Test fun aSwitchOfAnotherManagerLeavesTheseEntriesAlone() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12")))
        val slots = slots(api)
        val asked = api.asked.size
        val answer = choose(slots, on = false, manager = "m2")
        slots.badge(event("calendar", "agenda", "9", off = true, manager = "m2"))
        assertEquals(SlotBadge(12), slots.total)
        assertEquals("its own page's switch", false, slots.state.value.navBadge("m2", "calendar"))
        answer.complete(true)
        runCurrent()
        assertEquals(SlotBadge(12), slots.total)
        assertNull("these places say nothing of it", slots.state.value.navBadge("m2", "calendar"))
        assertEquals(asked, api.asked.size)
    }

    // Another assistant was chosen before the answer: the entries are its own by then. (Another hub has slots of its own.)
    @Test fun anAnswerAfterTheAssistantChangedLeavesTheNewEntriesAlone() = runTest {
        val api = FakeSlots(listOf(page("calendar", "agenda", "12")))
        val slots = slots(api)
        val answer = choose(slots, on = false)
        try {
            AssistantManagerChoice.choose(null, null, "m2")
            api.places = listOf(page("calendar", "agenda", "5"))
            slots.load()
            val asked = api.asked.size
            answer.complete(true)
            runCurrent()
            assertEquals(SlotBadge(5), slots.total)
            assertEquals(emptyMap<Any, Any>(), slots.state.value.navBadgeChoices)
            assertEquals(asked, api.asked.size)
        } finally { AssistantManagerChoice.reset() }
    }
}
