package persona.core.data

import java.io.File
import java.time.Instant
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Delegate
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodosPageResponse
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoID
import persona.core.domain.FixtureReader
import persona.core.domain.sort.AgentBotLine
import persona.core.domain.sort.AgentListSettings
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentQuickFilter
import persona.core.domain.sort.agentBotRows
import persona.core.domain.sort.line
import persona.core.domain.tasks.AssistantEntries
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.PassedUpFrom
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.TodoDueSection
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.otherConversations
import persona.core.domain.tasks.passedUpFrom
import persona.core.domain.tasks.trayNeedsYou
import persona.core.domain.tasks.trayRequests
import persona.core.hub.HttpTasksApi
import persona.core.rustcore.RustCoreProjections

class BotsCardsDueProjectionTest {
    private val choice = AssistantManagerChoice.Choice(defaultId = "assistant")
    private val clock = Instant.parse("2026-12-12T00:00:00Z")
    private val bot = AgentBot("row", "Bot", "machine", botId = "roster", preview = "Update", purpose = "Purpose")
    private val due = TodoBoardDue(listOf(
        TodoBoardDueGroup(TodoBoardDueKey.Overdue),
        TodoBoardDueGroup(TodoBoardDueKey.Later, 5, 5, listOf(TodoID("b"), TodoID("a"))),
    ), clock.toString())

    private fun ShadowProjectionWorker.expect(rule: ProjectionRule) {
        awaitIdle()
        assertEquals(rule, last?.rule)
    }

    @Test fun orderSkipsUnrepresentableWaitingRowsAfterFiltering() {
        val pinned = bot.copy(id = "pinned", pinned = true)
        val away = bot.copy(botId = null, status = AgentBotStatus.Unavailable, needsYou = 1, machineId = "other")
        val rows = listOf(pinned, away)
        val settings = AgentListSettings(now = clock)
        val reports = mutableListOf<ProjectionDiagnostic>()
        var calls = 0
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val adapter = ShadowAgentBotsAdapter(worker) { raw -> calls++; RustCoreProjections.agentBots(raw) }
            val all = agentBotRows(rows, settings)
            val waiting = agentBotRows(rows, settings.copy(quick = AgentQuickFilter.NeedsYou))
            assertEquals(listOf(away, pinned), all)
            assertEquals(listOf(away), waiting)
            adapter.order(rows, all) // Incorrect rank if the pin wins.
            adapter.order(rows, waiting) // Same rank, incorrect waiting count.
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.Unsupported, ProjectionRule.Unsupported), reports.map { it.rule })
            assertEquals(0, calls)
            assertEquals(2, reports.last().skipped)
            assertEquals(0, reports.last().compared)
            assertEquals(0, reports.last().mismatches)
            assertEquals(0, reports.last().failures)

            adapter.order(rows, agentBotRows(rows, settings.copy(machineFilter = pinned.machineId)))
            for (representable in listOf(away.copy(needsYou = 0), away.copy(status = AgentBotStatus.NeedsYou),
                away.copy(botId = "known"))) {
                val input = listOf(pinned, representable)
                adapter.order(input, agentBotRows(input, settings))
            }
            worker.awaitIdle()
            assertEquals(4, calls)
            assertEquals(List(4) { ProjectionRule.Match }, reports.drop(2).map { it.rule })
        }
    }

    @Test fun publishedLinesAndOrderingWithFiltersPinsAndTies() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val adapter = ShadowAgentBotsAdapter(worker)
            for (status in AgentBotStatus.entries) for (bits in 0 until 16) {
                val row = bot.copy(status = status, preview = if (bits and 1 > 0) "Update" else null,
                    purpose = if (bits and 2 > 0) "Purpose" else null, needsYou = if (status == AgentBotStatus.NeedsYou) 1 else 0,
                    ask = if (bits and 4 > 0) "Choice" else null, waiting = if (bits and 8 > 0) listOf(BotQuestion("q")) else emptyList())
                adapter.line(row, row.line)
                worker.expect(ProjectionRule.Match)
            }
            for (bits in 0 until 256) {
                val rows = (0 until 4).map { i -> bot.copy(id = "row${3 - i}", pinned = bits and (1 shl i) != 0,
                    activeAtMs = (i % 2).toLong(), status = if (bits and (16 shl i) == 0) AgentBotStatus.Idle else AgentBotStatus.NeedsYou) }
                for (filter in listOf(AgentQuickFilter.All, AgentQuickFilter.NeedsYou)) {
                    adapter.order(rows, agentBotRows(rows, AgentListSettings(quick = filter, now = clock)))
                }
                worker.expect(ProjectionRule.Match)
            }
            assertEquals(592, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            val twin = bot.copy(machineId = "second")
            adapter.order(listOf(bot, twin), listOf(bot, twin))
            worker.expect(ProjectionRule.Unsupported)
            adapter.line(bot.copy(botId = null), bot.line)
            worker.expect(ProjectionRule.Unsupported)
            val approval = bot.copy(status = AgentBotStatus.NeedsYou, needsYou = 0)
            adapter.line(approval, approval.line)
            worker.expect(ProjectionRule.Match)
            for (unavailable in listOf(approval.copy(ask = "Choice"), bot.copy(name = "☃".repeat(67)),
                bot.copy(botId = "☃".repeat(67)), bot.copy(preview = "NO_REPLY"), bot.copy(preview = "x".repeat(201)))) {
                adapter.line(unavailable, unavailable.line)
                worker.expect(ProjectionRule.Unsupported)
            }
            // The published text is already plain. Report a second normalization that changes it.
            val markup = bot.copy(preview = "**Report**")
            adapter.line(markup, markup.line)
            worker.expect(ProjectionRule.BotWords)
            adapter.line(bot, AgentBotLine.Words("changed"))
            worker.expect(ProjectionRule.BotWords)
            val other = bot.copy(id = "first")
            adapter.order(listOf(bot, other), listOf(bot, other))
            worker.expect(ProjectionRule.BotRank)
        }
    }

    private fun JsonObject?.strings(key: String) = this?.get(key)?.jsonArray.orEmpty().map { it.strictText() }

    private fun tray(observer: ShadowPassedUpCardsAdapter, main: String, conversation: String, owner: String,
        sessions: List<Session>, cards: List<Interaction>, mutes: AgentPreferences): List<String> {
        val isMain = main == conversation
        val key = SessionKey("hub", conversation)
        val from = if (isMain) passedUpFrom(otherConversations(sessions, main, owner, owner), sessions, key, mutes) else PassedUpFrom()
        val requests = trayRequests(key, cards, sessions, emptySet(), owner, owner, isMain, from)
        val entries = assistantEntries(conversation, main, emptyList(), sessions, requests, emptyList(), emptyList(), now = 0L)
        val local = trayNeedsYou(conversation, entries, requests, emptyList(), isMain, isMain, from)
        observer.observe(main, conversation, owner, choice.copy(defaultId = owner), sessions, cards, from, local.own, local.asking)
        return local.own.map { it.id }
    }

    @Test fun bothTraysUseTheOriginalAskerAndTheEffectiveMuteSet() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val adapter = ShadowPassedUpCardsAdapter(worker)
            for (case in FixtureReader.read("passed-up-cards")) {
                val input = case.value.getValue("input").jsonObject
                val sessions = input.getValue("sessions").jsonArray.map { JsonCodec.decodeFromJsonElement<Session>(it) }
                val pending = input.getValue("interactions").jsonArray.map { JsonCodec.decodeFromJsonElement<Interaction>(it) }
                val mutes = input["mutes"]?.jsonObject.let { AgentPreferences(it.strings("spaces"), it.strings("sessions"), it.strings("allowed").toSet()) }
                for (side in listOf("main", "lead")) {
                    val ids = tray(adapter, input.getValue("main").strictText(), input.getValue(side).strictText(),
                        input.getValue("manager").strictText(), sessions, pending, mutes)
                    assertEquals(case.value.getValue("expected").jsonObject.strings(side), ids)
                }
                worker.expect(ProjectionRule.Match)
            }
            for (bits in 0 until 256) {
                fun flag(n: Int) = bits and (1 shl n) != 0
                val sessions = listOf(Session("hub", "other", assistant = true, spaceName = "place",
                    hiddenByDirectory = flag(0), sessionHidden = flag(1)))
                val mutes = AgentPreferences(if (flag(2)) listOf("hub/place") else emptyList(),
                    if (flag(3)) listOf("hub/other") else emptyList(), if (flag(4)) setOf("hub/other") else emptySet())
                for (i in 0 until 6) {
                    val word = if (flag(5)) "private" else " \n"
                    val delegate = when (i) {
                        0 -> Delegate(what = word)
                        1 -> Delegate(whyNow = word)
                        2 -> Delegate(recommend = word)
                        3 -> Delegate(cost = word)
                        4 -> Delegate(reason = word)
                        else -> Delegate(deadline = word)
                    }
                    val card = Interaction("id", "hub", "other", kind = if (flag(6)) "question" else "permission",
                        delegating = flag(7), delegate = delegate)
                    tray(adapter, "main", "main", "assistant", sessions, listOf(card), mutes)
                }
                worker.expect(ProjectionRule.Match)
            }
            assertEquals(1562, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            adapter.observe("main", "main", "other", choice, emptyList(), emptyList(), PassedUpFrom(), emptyList())
            worker.expect(ProjectionRule.Unsupported)
            adapter.observe("main", "main", null, choice, emptyList(), emptyList(), PassedUpFrom(), listOf(Interaction("extra")))
            worker.expect(ProjectionRule.CardOwnership)
        }
    }

    @Test fun rowOwnedCardsAndInvalidKeysAreNotNativeFailuresOrFalseMatches() {
        val lead = Session("hub", "lead", assistant = true)
        val agent = Session("box", "agent")
        val passed = Interaction("passed", "box", "agent", foldedUnder = "lead", kind = "question", delegate = Delegate(reason = "review"))
        val direct = Interaction("direct", "hub", "main", kind = "permission")
        val from = PassedUpFrom(setOf("lead"))
        ShadowProjectionWorker { }.use { worker ->
            val observer = ShadowPassedUpCardsAdapter(worker) { error("outside the native contract") }
            for (row in listOf(NeedsYouEntry.Task(Todo("todo"), TriageStatus.NeedsYou, listOf(passed)),
                NeedsYouEntry.Agent(agent, listOf(passed)))) {
                val entries = AssistantEntries(listOf(row), emptyList(), emptyList())
                val cards = listOf(passed, direct)
                val local = trayNeedsYou("main", entries, cards, emptyList(), false, true, from)
                assertEquals(listOf(direct), local.own)
                assertEquals(listOf(row), local.asking)
                observer.observe("main", "main", null, choice, listOf(lead, agent), cards, from, local.own, local.asking)
                worker.expect(ProjectionRule.Unsupported)
            }
            for (cards in listOf(listOf(direct, direct), listOf(direct.copy(id = "")), listOf(direct.copy(machineId = "")),
                listOf(direct.copy(kind = "")), listOf(direct.copy(machineId = "bad/key")))) {
                observer.observe("main", "main", null, choice, emptyList(), cards, PassedUpFrom(), emptyList())
                worker.expect(ProjectionRule.Unsupported)
            }
            for (rows in listOf(listOf(agent, agent), listOf(Session("box", "")))) {
                observer.observe("main", "main", null, choice, rows, emptyList(), PassedUpFrom(), emptyList())
                worker.expect(ProjectionRule.Unsupported)
            }
        }
    }

    @Test fun realBoardResponseIsReturnedUnchangedAndNoExtraRefreshIsScheduled() = runBlocking {
        val root = File(System.getProperty("persona.repo.root"), "spec/fixtures/todo-board/cases.json")
        val sample = JsonCodec.parseToJsonElement(root.readText()).jsonObject.getValue("cases").jsonArray.first {
            it.jsonObject.getValue("name").jsonPrimitive.content == "merged_managers"
        }.jsonObject.getValue("expected").jsonObject.getValue("list")
        val page = JsonCodec.decodeFromJsonElement<TodosPageResponse>(sample)
        val snapshot = TodoListSnapshot(page.todos, board = page.board)
        var reads = 0
        val delegate = object : TasksApi by HttpTasksApi(request = { _, _, _ -> error("unexpected request") }) {
            override suspend fun todoList(): TodoListSnapshot { reads++; return snapshot }
        }
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val adapter = ShadowDueGroupsAdapter(worker)
            assertSame(snapshot, ShadowDueTasks(delegate, adapter).todoList())
            worker.expect(ProjectionRule.Match)
            assertEquals(1, reads)
            assertEquals(listOf(ProjectionKind.DueWait, ProjectionKind.DueBoard), reports.map { it.domain })
            for (n in 0 until 128) {
                val todos = listOf(Todo("a"), Todo("b", dueDate = "2026-12-24")).filterIndexed { i, _ -> n and (1 shl i) != 0 }
                val shown = todos.map { PersonalTodoItem(TodoID(it.id), "private", createdAt = "", updatedAt = "", dueDate = it.dueDate) }
                val groups = due.copy(groups = due.groups + TodoBoardDueGroup(TodoBoardDueKey.Unknown("future"), 9, 9, listOf(TodoID("a"))))
                adapter.board(groups, todos, clock.plusMillis(n.toLong() - 64))
                val visible = shown.sortedByDescending { it.id.raw }
                val count = if (n and 4 != 0) visible.size else 5
                val local = if (visible.isEmpty()) emptyList() else listOf(TodoDueSection(TodoBoardDueKey.Later, visible, count))
                adapter.personal(due, shown, n and 4 != 0) { local }
                for (tries in 0..2) adapter.waitStep(clock.plusSeconds((n - 1) * 180L).toString(), clock, tries)
                worker.expect(ProjectionRule.Match)
            }
            adapter.waitStep(null, clock, 0)
            adapter.waitStep("invalid", clock, 0)
            worker.expect(ProjectionRule.Match)
            assertEquals(772, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            adapter.board(due.copy(groups = listOf(due.groups.last().copy(totalCount = 0))), listOf(Todo("b")), clock)
            worker.expect(ProjectionRule.Unsupported)
            val a = PersonalTodoItem(TodoID("a"), "one", createdAt = "", updatedAt = "")
            val future = TodoBoardDueKey.Unknown("this_week")
            val unknown = TodoBoardDue(listOf(TodoBoardDueGroup(future, 1, 1, listOf(a.id))))
            adapter.personal(unknown, listOf(a), false) { listOf(TodoDueSection(future, listOf(a), 1)) }
            worker.expect(ProjectionRule.Unsupported)
            val repeated = TodoBoardDue(listOf(TodoBoardDueGroup(TodoBoardDueKey.Later, 1, 1, listOf(a.id, a.id))))
            adapter.personal(repeated, listOf(a), false) { listOf(TodoDueSection(TodoBoardDueKey.Later, listOf(a, a), 2)) }
            worker.expect(ProjectionRule.Unsupported)
            adapter.personal(due, listOf(a), false) { listOf(TodoDueSection(TodoBoardDueKey.Later, listOf(a), 4)) }
            worker.expect(ProjectionRule.DueSections)
            ShadowDueGroupsAdapter(worker) { "0" }.waitStep(due.nextBoundary, clock, 0)
            worker.expect(ProjectionRule.DueDelay)
        }
    }

    @Test fun workerRejectsBadRepliesAndOversizedInputsWithoutExposingTheirContents() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val caller = Thread.currentThread()
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        ShadowProjectionWorker(capacity = 1) { reports.add(it) }.use { worker ->
            try {
                ShadowAgentBotsAdapter(worker) { raw ->
                    check(Thread.currentThread() !== caller)
                    entered.countDown()
                    check(release.await(10, TimeUnit.SECONDS))
                    RustCoreProjections.agentBots(raw)
                }.line(bot, bot.line)
                assertTrue(entered.await(10, TimeUnit.SECONDS))
                ShadowDueGroupsAdapter(worker).personal(due, emptyList(), false) { error("dropped work ran") }
            } finally { release.countDown() }
            worker.expect(ProjectionRule.Match)
            assertEquals(1, reports.single().dropped)
            ShadowDueGroupsAdapter(worker) { error("private") }.personal(due, List(4097) {
                PersonalTodoItem(TodoID("id"), "private", createdAt = "", updatedAt = "")
            }, false) { error("oversize input was mapped") }
            worker.expect(ProjectionRule.Unsupported)
            ShadowAgentBotsAdapter(worker) { "" }.order(listOf(bot), listOf(bot))
            worker.expect(ProjectionRule.Rejected)
            for (reply in listOf("{", "{}", "{\"main\":[],\"lead\":[],\"lead\":[]}", "{\"main\":[],\"lead\":[1]}")) {
                ShadowPassedUpCardsAdapter(worker) { reply }.observe("main", "main", null, choice,
                    emptyList(), emptyList(), PassedUpFrom(), emptyList())
                worker.expect(ProjectionRule.Failure)
            }
            ShadowPassedUpCardsAdapter(worker) { error("oversize card reached JNI") }.observe("main", "main", null, choice,
                emptyList(), List(520) { Interaction("☃".repeat(400) + it) }, PassedUpFrom(), emptyList())
            worker.expect(ProjectionRule.Unsupported)
            ShadowDueGroupsAdapter(worker) { "\"1000\"" }.waitStep(due.nextBoundary, clock, 0)
            worker.expect(ProjectionRule.Failure)
            ShadowAgentBotsAdapter(worker) { error("private") }.line(bot.copy(name = "private"), bot.line)
            worker.expect(ProjectionRule.Failure)
            assertFalse(reports.toString().contains("private"))
        }
    }
}
