package persona.feature.agents

import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import java.time.Duration
import java.time.Instant
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.designsystem.ListTapMotion
import persona.core.designsystem.ListTapMotionKind
import persona.core.domain.sort.AgentGrouping
import persona.core.domain.sort.AgentListSettings
import persona.core.domain.sort.AgentQuickFilter
import persona.core.navigation.ChatRoute

/** The Bots section on the Agents page (#41195): which bots it has, its fold, and that the list pays nothing for it. */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentsBotsTest {
    private val research = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 2, ask = "Which one?")
    private val mine = bot("mybot", AgentBotStatus.Working)
    private val garden = bot("Garden", machine = "box", preview = "Watered")
    private val service = FakeBots(listOf(garden, research, mine))
    private val dependencies = agentsDependencies(
        listOf(Session("laptop", "login", title = "Fix the login form", state = "working"), Session("box", "importer", title = "Profile the importer", state = "working")),
        listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true, manager = "work"),
            Machine("laptop~g0a1b2c3d", "Laptop", online = true)))
    private val models = mutableListOf<AgentsViewModel>()

    @Before fun setMain() { Dispatchers.setMain(StandardTestDispatcher()) }
    @After fun tearDown() {
        models.forEach { it.viewModelScope.cancel() }
        Dispatchers.resetMain()
    }

    private fun TestScope.start(bots: AgentBots? = service, botsShown: Boolean = true): AgentsViewModel {
        val model = dependencies.let { AgentsViewModel(it.sessions(), it.interactions(), it.connection(), it.sender(), it.preferences(), botService = bots, initialBotsShown = botsShown) }
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()
        return model
    }
    private val AgentsViewModel.names: List<String>? get() = page.value.bots?.rows?.map { it.name }

    @Test fun theSectionFollowsTheListsOwnSearchAndFilters() = runTest {
        val model = start()
        fun after(change: () -> Unit): List<String>? { change(); runCurrent(); return model.names }
        assertEquals("the hub's order", listOf("Garden", "Research bot", "mybot"), model.names)
        assertEquals(listOf("Research bot"), after { model.filter(AgentQuickFilter.NeedsYou) })
        assertNull("another quick filter leaves the section out", after { model.filter(AgentQuickFilter.Working) })
        assertEquals(listOf("Garden"), after { model.filter(AgentQuickFilter.All); model.machine("box") })
        assertEquals(listOf("mybot"), after { model.machine(""); model.query("MY") })
        assertTrue("a search it answers is not a search without results", model.page.value.botsAnswer)
        assertNull(after { model.query("nothing like it") })
        assertFalse(model.page.value.botsAnswer)
        assertNull("History lists what has ended", after { model.query(""); model.range(AgentRange.History) })
        assertEquals(3, after { model.range(AgentRange.Running) }?.size)
        assertNull("the console's running agents have no bots among them", after { model.setConsoleMode(AgentConsoleAgentsMode.Running) })
        assertEquals(3, after { model.setConsoleMode(AgentConsoleAgentsMode.External) }?.size)
    }

    @Test fun aSearchByTimeReadsTheClockOfToday() {
        val now = Instant.parse("2026-11-05T09:30:00Z")
        // The page keeps the settings of the day it was opened.
        val page = AgentsPageState(settings = AgentListSettings(query = "since:24h", now = now.minus(Duration.ofDays(9))))
        val bots = listOf(mine.copy(activeAtMs = now.minus(Duration.ofHours(2)).toEpochMilli()), garden.copy(activeAtMs = now.minus(Duration.ofDays(3)).toEpochMilli()))
        assertEquals(listOf("mybot"), page.withBots(bots, now = now).bots?.rows?.map { it.name })
    }

    @Test fun anotherAssistantsAndAnotherHubsBotsAreLeftOut() = runTest {
        val elsewhere = research.copy(machineId = "laptop~g0a1b2c3d")
        service.bots.value = listOf(garden, research, elsewhere)
        val model = start()
        val roster = ManagerRoster(listOf(HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
            HubManager("work", "Work", online = true)), "assistant")
        model.show(CurrentAssistant(roster))
        runCurrent()
        // The build server is the other assistant's; another hub's computers are no assistant's of this one.
        assertEquals(listOf("laptop", "laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
        model.show(CurrentAssistant(roster, AssistantManagerChoice.Choice(manager = "work", defaultId = "assistant")))
        runCurrent()
        assertEquals(listOf("box", "laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
        model.group(GroupFilter("g0a1b2c3d"))
        runCurrent()
        assertEquals(listOf("laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
    }

    @Test fun aBotsChangeBuildsNoListAndAHubWithoutBotsChangesNothing() = runTest {
        val model = start()
        val before = model.page.value
        service.bots.value = listOf(mine.copy(status = AgentBotStatus.Paused))
        runCurrent()
        assertEquals(AgentBotStatus.Paused, model.page.value.bots?.rows?.single()?.status)
        assertSame(before.list, model.page.value.list)
        assertSame(before.sessions, model.page.value.sessions)
        service.bots.value = emptyList()
        runCurrent()
        assertNull(model.page.value.bots)
        assertEquals(start(bots = null).page.value.list.groups, model.page.value.list.groups)
    }

    @Test fun theListNeverWaitsForTheBots() = runTest {
        val model = start(object : AgentBots {
            override val bots: Flow<List<AgentBot>> = flow { awaitCancellation() }
            override suspend fun follow() = awaitCancellation()
        })
        assertTrue(model.page.value.loaded)
        assertEquals(2, model.page.value.allCount)
        assertNull(model.page.value.bots)
    }

    @Test fun theFoldIsKeptOnThisPhoneInEveryGroupingAndAfterARelaunch() = runTest {
        val model = start()
        assertFalse(model.page.value.bots!!.folded)
        model.foldBots()
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.grouping(AgentGrouping.State)
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        val next = start()
        assertTrue(next.page.value.bots!!.folded)
        next.foldBots()
        runCurrent()
        assertFalse(next.page.value.bots!!.folded)
        assertFalse(dependencies.preferences().botsFolded.first())
    }

    @Test fun aSearchOpensTheSectionAndForgetsWhatIsFoldedInIt() = runTest {
        val model = start()
        model.foldBots()
        model.query("bot")
        runCurrent()
        assertFalse(model.page.value.bots!!.folded)
        model.foldBots()
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.query("mybot")
        runCurrent()
        assertFalse("another search shows what it finds", model.page.value.bots!!.folded)
        model.query("")
        runCurrent()
        assertTrue("the kept fold is back", model.page.value.bots!!.folded)
        assertTrue(dependencies.preferences().botsFolded.first())
    }

    @Test fun collapseAllAndExpandAllTakeTheSectionAlong() = runTest {
        val model = start()
        model.foldAll(true)
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.foldAll(false)
        runCurrent()
        assertFalse(model.page.value.bots!!.folded)
    }

    @Test fun aFoldMovesTheListAsItsOwnFoldsDo() = runTest {
        val model = start()
        val motion = ListTapMotion()
        model.attachListTap(motion)
        val before = model.page.value.tapEpoch
        model.foldBots()
        assertEquals(ListTapMotionKind.State, motion.kind)
        runCurrent()
        assertEquals("the page of the tap says so, so the motion waits for it alone", before + 1, model.page.value.tapEpoch)
    }

    @Test fun theBotsAreFollowedWhileAskedAndReadAgainOnRefresh() = runTest {
        val model = start()
        assertEquals("the page alone asks the hub for nothing", 0, service.reads.get())
        val watching = launch { model.watchBots() }
        runCurrent()
        assertEquals(1 to 1, service.following.get() to service.reads.get())
        model.refresh()
        runCurrent()
        assertEquals(1 to 2, service.following.get() to service.reads.get())
        watching.cancelAndJoin()
        assertEquals(0, service.following.get())
    }

    @Test fun aTapOpensTheBotsChatOrSaysThatItHasNone() = runTest {
        val model = start()
        assertEquals(SessionKey("laptop", "chat-mybot"), model.openBot(mine, "Laptop"))
        assertNull(model.notice.value)
        val away = garden.copy(sessionId = null, machineName = "Build server")
        assertNull(model.openBot(away, null))
        assertEquals(AgentText(R.string.agents_bot_no_chat, "Garden", "Build server"), model.notice.value)
    }

    @Test fun theRowAChatWasOpenedFromIsTheOneLit() = runTest {
        val model = start()
        val chat = ChatRoute("laptop", "chat-mybot")
        assertFalse("opened elsewhere, its own row in the list is", model.page.value.bots!!.lights(chat))
        model.openBot(mine, "Laptop")
        runCurrent()
        assertTrue(model.page.value.bots!!.lights(chat))
        assertFalse(model.page.value.bots!!.lights(ChatRoute("laptop", "login")))
        assertFalse("a folded section has no row to light", model.page.value.bots!!.copy(folded = true).lights(chat))
        model.opened(model.page.value.list.groups.flatMap { it.rows }.first())
        runCurrent()
        assertFalse(model.page.value.bots!!.lights(chat))
    }

    /** While the list holds still under a scroll (AgentsFeed.kt), what needs the user lands and the rest waits in its place. */
    @Test fun whatNeedsTheUserLandsInAHeldSection() {
        val held = feedPage(feedSession("a")).withBots(listOf(garden, mine, research))
        val latest = feedPage(feedSession("a")).withBots(listOf(
            mine.copy(status = AgentBotStatus.NeedsYou, needsYou = 1), research.copy(status = AgentBotStatus.Idle, needsYou = 0), garden.copy(preview = "Watered again")))
        val landed = landCritical(held, latest).bots!!
        assertEquals(listOf("Garden", "mybot", "Research bot"), landed.rows.map { it.name })
        assertEquals(listOf(AgentBotStatus.Idle, AgentBotStatus.NeedsYou, AgentBotStatus.Idle), landed.rows.map { it.status })
        assertEquals("Watered", landed.rows.first().preview)
        val words = feedPage(feedSession("a")).withBots(listOf(garden.copy(preview = "Watered again"), mine, research))
        assertSame("nothing of the kind changed: the page itself", held, landCritical(held, words))
    }

    @Test fun coveredBotHomeChatsAreLeftOutEverywhereWhenShownAndReturnWhenHidden() = runTest {
        val botHome = Session("laptop", "chat-mybot", title = "mybot", state = "working", cwd = "/home/example/bots/mybot",
            repoRoot = "/home/example/bots/mybot", worktree = "/home/example/bots/mybot", paneId = "herdr:1:1",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val botAsk = Session("box", "chat-Garden", title = "Garden", state = "needs_you", cwd = "/home/example/bots/garden",
            repoRoot = "/home/example/bots/garden", worktree = "/home/example/bots/garden", bot = SessionBot("b-garden", "Garden", home = true))
        val botNonHome = Session("laptop", "chat-side", title = "Bot side chat", state = "unread", cwd = "/home/example/site",
            repoRoot = "/home/example/site", worktree = "/home/example/site", bot = SessionBot("b-mybot", "mybot", home = false))
        val ordinary = Session("laptop", "login", title = "Fix login", state = "working", cwd = "/home/example/site",
            repoRoot = "/home/example/site", worktree = "/home/example/site")
        val botsService = FakeBots(listOf(mine, garden.copy(status = AgentBotStatus.NeedsYou, needsYou = 1, ask = "Water now?")))
        val deps = agentsDependencies(
            listOf(botHome, botAsk, botNonHome, ordinary),
            listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true)),
            pins = listOf(botHome.key.path),
        )
        val model = AgentsViewModel(deps.sessions(), deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()

        val shownPage = model.page.value
        val shownIds = shownPage.list.groups.flatMap { it.rows }.map { it.id }.toSet()
        assertEquals(listOf("mybot", "Garden"), shownPage.bots?.rows?.map { it.name })
        assertFalse(botHome.key.path in shownIds)
        assertFalse(botAsk.key.path in shownIds)
        assertTrue(botNonHome.key.path in shownIds)
        assertTrue(ordinary.key.path in shownIds)
        assertEquals(2, shownPage.allCount)
        assertEquals(2, shownPage.machineTotal)
        assertEquals(mapOf("laptop" to 2, "box" to 0), shownPage.machineCounts.associate { it.machine.id to it.count })
        assertFalse("empty computer box omitted", shownPage.list.machines.any { it.machine.id == "box" })
        assertEquals(1, shownPage.list.counts[AgentQuickFilter.Working])
        assertEquals(0, shownPage.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(1, shownPage.list.counts[AgentQuickFilter.Unread])
        assertTrue("cardless waiting row for covered bot omitted",
            agentNeedsYouRows(emptyList(), shownPage.sessions, shownPage.settings) { false }.isEmpty())

        // Tapping Working keeps the bot's Home Chat out.
        model.filter(AgentQuickFilter.Working)
        runCurrent()
        assertEquals(setOf(ordinary.key.path), model.page.value.list.groups.flatMap { it.rows }.map { it.id }.toSet())

        // Recently Used omits covered bot Home Chats too.
        model.filter(AgentQuickFilter.All)
        model.grouping(AgentGrouping.Recent)
        runCurrent()
        assertEquals(setOf(botNonHome.key.path, ordinary.key.path), model.page.value.list.groups.flatMap { it.rows }.map { it.id }.toSet())

        // History range and Console Running have no Bots section, so bot Home Chats are not left out there.
        model.setConsoleMode(AgentConsoleAgentsMode.Running)
        runCurrent()
        assertNull(model.page.value.bots)
        assertTrue(botHome.key.path in model.page.value.list.groups.flatMap { it.rows }.map { it.id })
        model.setConsoleMode(null)
        runCurrent()
        // History lists ended sessions with no Bots section.
        model.range(AgentRange.History)
        runCurrent()
        assertNull(model.page.value.bots)
        model.range(AgentRange.Running)
        runCurrent()

        // Hiding the Bots section returns every bot Home Chat and its counts.
        model.setBotsShown(false)
        runCurrent()
        val hiddenPage = model.page.value
        assertNull(hiddenPage.bots)
        val hiddenIds = hiddenPage.list.groups.flatMap { it.rows }.map { it.id }.toSet()
        assertTrue(botHome.key.path in hiddenIds)
        assertTrue(botAsk.key.path in hiddenIds)
        assertEquals(4, hiddenPage.allCount)
        assertEquals(mapOf("laptop" to 3, "box" to 1), hiddenPage.machineCounts.associate { it.machine.id to it.count })
        assertEquals(2, hiddenPage.list.counts[AgentQuickFilter.Working])
        assertEquals(1, hiddenPage.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(1, agentNeedsYouRows(emptyList(), hiddenPage.sessions, hiddenPage.settings) { false }.size)
    }

    @Test fun botHomeChatStaysReachableUntilBotsLoadAndMovesAtomicallyWithoutDuplicates() = runTest {
        val botHome = Session("laptop", "chat-mybot", title = "mybot", state = "working", lastText = "unique-needle",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val ordinary = Session("laptop", "login", title = "Fix login", state = "working")
        val botsService = FakeBots(emptyList())
        val deps = agentsDependencies(listOf(botHome, ordinary), listOf(Machine("laptop", "Laptop", online = true)))
        val model = AgentsViewModel(deps.sessions(), deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        val emitted = mutableListOf<AgentsPageState>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect { if (it.loaded) emitted += it } }
        runCurrent()

        // Before bots load: no Bots section, Home Chat stays reachable in sessions list.
        assertNull(model.page.value.bots)
        assertTrue(botHome.key.path in model.page.value.list.groups.flatMap { it.rows }.map { it.id })

        // Once bots arrive: moves atomically from sessions list to Bots section.
        botsService.bots.value = listOf(mine)
        runCurrent()
        assertEquals(listOf("mybot"), model.page.value.bots?.rows?.map { it.name })
        assertFalse(botHome.key.path in model.page.value.list.groups.flatMap { it.rows }.map { it.id })

        // A display-only update on the bot still builds no new list.
        val beforeUpdate = model.page.value
        botsService.bots.value = listOf(mine.copy(preview = "Updated preview", status = AgentBotStatus.Idle))
        runCurrent()
        assertSame(beforeUpdate.list, model.page.value.list)

        // Toggle hidden and back: no emission ever duplicates or drops the bot's chat.
        model.setBotsShown(false)
        runCurrent()
        model.setBotsShown(true)
        runCurrent()

        assertTrue(emitted.isNotEmpty())
        for (snapshot in emitted) {
            val inBots = snapshot.bots?.rows.orEmpty().any { it.chat == botHome.key }
            val inList = snapshot.list.groups.flatMap { it.rows }.any { it.session.key == botHome.key }
            assertTrue("every emission places botHome in exactly one place (inBots=$inBots, inList=$inList)", inBots xor inList)
        }

        // A search that matches the chat's text (not the bot's name) hides the bot row and keeps the chat in search results.
        model.query("unique-needle")
        runCurrent()
        assertNull(model.page.value.bots)
        assertEquals(listOf(botHome.key.path), model.page.value.list.groups.flatMap { it.rows }.map { it.id })
    }

    @Test fun coldStartWaitsForDiskRestoreBeforePaintingSoBotHomeDoesNotFlicker() = runTest {
        val botHome = Session("laptop", "chat-mybot", title = "mybot", state = "working",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val ordinary = Session("laptop", "login", title = "Fix login", state = "working")
        val botsService = FakeBots(emptyList(), initialRestored = false)
        val sessionsRepo = object : persona.core.contracts.api.SessionsRepository {
            override val machines = kotlinx.coroutines.flow.MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true)))
            override val sessions = kotlinx.coroutines.flow.MutableStateFlow(listOf(botHome, ordinary))
            override val listStatus = kotlinx.coroutines.flow.MutableStateFlow(persona.core.contracts.api.SessionListStatus(loaded = false))
            override suspend fun refresh() = Unit
        }
        val deps = agentsDependencies(listOf(botHome, ordinary), listOf(Machine("laptop", "Laptop", online = true)))
        val model = AgentsViewModel(sessionsRepo, deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        val emitted = mutableListOf<AgentsPageState>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect { emitted += it } }
        runCurrent()

        // While bots disk snapshot is restoring and network has not loaded yet, do not flash botHome in sessions list.
        assertTrue(emitted.none { it.list.groups.flatMap { g -> g.rows }.any { row -> row.session.key == botHome.key } })

        // Once disk restore finishes with cached bots and network marks loaded, botHome appears only in Bots.
        botsService.bots.value = listOf(mine)
        botsService.restored.value = true
        sessionsRepo.listStatus.value = persona.core.contracts.api.SessionListStatus(loaded = true)
        runCurrent()

        assertTrue(model.page.value.loaded)
        assertEquals(listOf("mybot"), model.page.value.bots?.rows?.map { it.name })
        assertTrue(emitted.none { it.list.groups.flatMap { g -> g.rows }.any { row -> row.session.key == botHome.key } })
    }
}
