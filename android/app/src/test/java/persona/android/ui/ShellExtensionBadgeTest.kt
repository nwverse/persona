package persona.android.ui

import android.app.Application
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.serialization.builtins.ListSerializer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ExtensionUiEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.PersonaTheme
import persona.feature.assistant.AssistantSidebarContent
import persona.feature.settings.ExtensionSlots
import persona.feature.settings.SlotBadge
import java.lang.reflect.Proxy

/**
 * "Show badge in navigation" (#53043) from the hub's list and events to the drawer, wired as [PersonaShell] does: the
 * number and dot of an extension that is turned off leave its own row, More and the Settings gear, and with them what
 * TalkBack reads there.
 */
@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35])
class ShellExtensionBadgeTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    private val events = MutableSharedFlow<ExtensionUiEvent>(extraBufferCapacity = 8)

    /** Two pages of one extension, one with its own row and one under More, beside a word with a row and a number under More. */
    private val places = JsonCodec.decodeFromString(ListSerializer(ExtensionUiPlace.serializer()), """[
        {"extension":"calendar","id":"agenda","title":"Agenda","placement":"nav_page","badge":{"text":"12"}},
        {"extension":"calendar","id":"invites","title":"Invites","placement":"nav_page","badge":{"text":"2"}},
        {"extension":"notes","id":"home","title":"Notes","placement":"nav_page","badge":{"text":"New"}},
        {"extension":"tracker","id":"open","title":"Open items","placement":"nav_page","badge":{"text":"1"}}]""")

    /** The hub's list and events; the drawer asks an extension hub for nothing else. */
    private fun hub() = Proxy.newProxyInstance(
        ExtensionManagement::class.java.classLoader, arrayOf(ExtensionManagement::class.java),
    ) { _, method, args ->
        when (method.name) {
            "getSlotsAvailable" -> flowOf(true)
            "getUiEvents" -> events
            "getPlacesChanged" -> emptyFlow<Unit>()
            "uiPlaces" -> if (args[0] == "") places else emptyList<ExtensionUiPlace>()
            else -> throw AssertionError("Not used in this test: ${method.name}")
        }
    } as ExtensionManagement

    private fun show(slots: ExtensionSlots) {
        val snapshot = AssistantSnapshot()
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        rule.setContent {
            LaunchedEffect(slots) { slots.run(flowOf(true)) }
            val state by slots.state.collectAsState()
            PersonaTheme(reduceMotion = true) {
                val pages = ShellTopNavigationPages(starredState = null, showLarkMessages = false, merged = false,
                    hasMetrics = true, extensionPages = state.navPages)
                Box(Modifier.width(400.dp).height(1200.dp)) {
                    AssistantSidebarContent(snapshot, repository, null, rememberCoroutineScope(), demo = false,
                        onOpen = {}, onAction = {}, onSettings = {}, onInbox = {}, onKnowledge = {},
                        onTodos = null, todoCount = 0, showTodos = false, inboxCount = 0,
                        settingsCount = state.tabBadge.count, settingsDot = state.tabBadge.dot, settingsBadge = null,
                        pages = pages.map { it.item }, onPage = {}, onRetired = {},
                        sidebarPrefs = SidebarPrefs(shown = listOf("p:calendar/agenda", "p:notes/home")),
                        sidebarEnabled = listOf("p:calendar/agenda", "p:calendar/invites", "p:notes/home", "p:tracker/open"))
                }
            }
        }
        rule.waitUntil { slots.state.value.available }
        rule.waitForIdle()
    }

    /** What TalkBack can read in the drawer that holds a number: each merged node's words, in order. */
    private fun spokenNumbers(): List<String> = rule.onAllNodes(SemanticsMatcher("any node") { true }).fetchSemanticsNodes()
        .map { node ->
            (node.config.getOrNull(SemanticsProperties.ContentDescription).orEmpty() +
                node.config.getOrNull(SemanticsProperties.Text).orEmpty().map { it.text } +
                listOfNotNull(node.config.getOrNull(SemanticsProperties.StateDescription))).joinToString(" ")
        }.filter { words -> words.any(Char::isDigit) }

    private fun push(event: String) {
        assertTrue(events.tryEmit(ServerEvent.decode(event) as ExtensionUiEvent))
        rule.waitForIdle()
    }

    private fun assertDots(tag: String, count: Int) = rule.onAllNodesWithTag(tag, useUnmergedTree = true).assertCountEquals(count)

    @Test fun aTurnedOffExtensionLeavesItsRowMoreAndTheGear() {
        val slots = ExtensionSlots(hub())
        show(slots)
        // Nothing turned off: the row's own number, More's (2 + 1) and the gear's total.
        assertEquals(SlotBadge(15), slots.state.value.tabBadge)
        assertEquals(setOf("12", "3", "15"), spokenNumbers().map { it.filter(Char::isDigit) }.toSet())
        assertDots("sidebar-page-dot-p:notes/home", 1)

        // Said with one page's badge, it is the whole extension's: its row, and its page under More.
        push("""{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":true}""")
        assertEquals(SlotBadge(1), slots.state.value.tabBadge)
        assertEquals(setOf("1"), spokenNumbers().map { it.filter(Char::isDigit) }.toSet())
        assertEquals("the page is still listed", 1, slots.state.value.navPages.count { it.id == "agenda" })

        // The last number off leaves the word's dot; that off too leaves nothing to see or hear.
        push("""{"type":"extension_ui","extension":"tracker","id":"open","badge":{"text":"1"},"badge_off":true}""")
        assertEquals(SlotBadge(dot = true), slots.state.value.tabBadge)
        assertEquals(emptyList<String>(), spokenNumbers())
        assertDots("sidebar-page-dot-p:notes/home", 1)
        push("""{"type":"extension_ui","extension":"notes","id":"home","badge":{"text":"New"},"badge_off":true}""")
        assertEquals(SlotBadge(), slots.state.value.tabBadge)
        assertDots("sidebar-page-dot-p:notes/home", 0)

        // Back on with the number it has by now.
        push("""{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"20"},"badge_off":false}""")
        assertEquals(SlotBadge(22), slots.state.value.tabBadge)
        assertEquals(setOf("20", "2", "22"), spokenNumbers().map { it.filter(Char::isDigit) }.toSet())
    }
}
