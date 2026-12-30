package persona.core.domain.sort

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.BotChat

/** One bot's chats in its picker, and the main chat it moved on to. */
class BotChatsTest {
    @Test fun theMainChatIsFirstAndRunsAndClosedChatsAreFolded() {
        val home = BotChat("c1", "home1", home = true, lastActiveMs = 5)
        val paint = BotChat("c2", "side1", "Paint", lastActiveMs = 90)
        val sketch = BotChat("c3", "side2", "Sketch", lastActiveMs = 90)
        val run = BotChat("c4", "run1", automatic = true, lastActiveMs = 100)
        val closed = BotChat("c5", title = "Old", closed = true, canOpen = true)
        val closedRun = BotChat("c6", automatic = true, closed = true, lastActiveMs = 1)
        val asSent = listOf(home, run, paint, sketch, closedRun, closed)
        assertEquals(BotChatGroups(listOf(home, paint, sketch), listOf(run), listOf(closedRun, closed)), groupBotChats(asSent))
        assertEquals("a main chat is never folded", listOf(home.copy(automatic = true)), groupBotChats(listOf(home.copy(automatic = true))).open)
        assertEquals(BotChatGroups(emptyList(), emptyList(), emptyList()), groupBotChats(emptyList()))
    }

    private val left = Session("studio", "old", bot = SessionBot("b-1", "Helper", home = false))
    private fun row(chat: String?, machine: String = "studio", bot: String = "b-1") = AgentBot("bot_a:endpoint", "Helper", machine, sessionId = chat, botId = bot)
    private fun home(id: String, machine: String = "studio", bot: String = "b-1") = Session(machine, id, bot = SessionBot(bot, "Helper", home = true))

    @Test fun theNewMainChatIsTheSameBotsOnTheSameComputer() {
        assertEquals(SessionKey("studio", "new"), replacedHome(left, listOf(row("new")), emptyList()))
        assertEquals("a session list may know it first", SessionKey("studio", "new"), replacedHome(left, listOf(row("old")), listOf(left, home("new"))))
        assertNull(replacedHome(left, listOf(row("new", machine = "laptop"), row("other", bot = "b-2")), listOf(home("new", machine = "laptop"), home("other", bot = "b-2"))))
        assertNull("none is known", replacedHome(left, listOf(row(null)), emptyList()))
    }

    @Test fun aChatThatStillIsTheMainOneOrWhoseRowSaysNothingIsLeftAlone() {
        assertNull(replacedHome(home("old"), listOf(row("new")), emptyList()))
        assertNull(replacedHome(left.copy(bot = null), listOf(row("new")), emptyList()))
    }
}
