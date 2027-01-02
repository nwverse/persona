package persona.core.data

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.MessageSource
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.StoredItem
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonAsks
import persona.core.contracts.generated.ReasonSeen
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.ReasonTurn
import persona.core.contracts.generated.ReasonUnseen
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.AnswerResult
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.chatLines
import persona.core.domain.sort.AgentGrouping
import persona.core.domain.sort.AgentListSettings
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentQuickFilter
import persona.core.domain.sort.AgentSession
import persona.core.domain.sort.AgentSort
import persona.core.domain.tasks.ActivePendingSignals
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.tasks.TimelineReadPolicy
import persona.core.rustcore.RustCoreProjections

class AnswerFoldSortProjectionTest {
    private val question = Question("private-question", options = listOf(QuestionOption("A (Recommended)"), QuestionOption("B")))
    private val card = Interaction("question-id", kind = "question", questions = listOf(question))
    private val stamp = "2026-12-20T12:34:56.123456789Z"
    private val opening = Item("u", 1, stamp, "user", "text", "private-opening", source = MessageSource("patrol"))
    private val call = Item("c", 2, role = "assistant", kind = "tool_use", toolName = "Read", toolUseId = "i")
    private val receipt = Item("r", 3, role = "user", kind = "tool_result", text = "private-receipt", toolUseId = "i")
    private val items = listOf(opening, call, receipt)
    private val folding = BackgroundFolding(unified = true)
    private val settings = AgentListSettings(grouping = AgentGrouping.State)
    private fun row(id: String, rank: Int, machine: String = "m") = AgentSession(Session(machine, id, title = "private-title",
        updatedAt = stamp, view = AgentView(AgentPhase.Working, ReasonTurn(), rank = rank)))
    private val idle = AgentSession(Session("m", "idle", view = AgentView(AgentPhase.Idle, ReasonSeen(), rank = 40)))
    private val list = AgentListAdapter.Input(listOf(row("a", 31), row("b", 30), idle), listOf(Machine("m")), settings = settings)

    private fun ShadowProjectionWorker.expect(rule: ProjectionRule) {
        awaitIdle()
        assertEquals(rule, last?.rule)
        assertFalse(last.toString().contains("private-"))
    }

    @Test fun realQuestionTransitionsKeepPicksOtherPageAndOriginalResolution() {
        val fixture = File(System.getProperty("persona.repo.root"), "spec/fixtures/answer/questions.json")
        val cases = Json.parseToJsonElement(fixture.readText()).jsonObject.getValue("cases").jsonArray
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowAnswerStepAdapter(worker)
            for (case in cases) {
                val input = case.jsonObject.getValue("input").jsonObject
                val interaction = JsonCodec.decodeFromJsonElement<Interaction>(input.getValue("interaction"))
                val op = input.getValue("operation").jsonObject
                val action = AnswerAction.entries.single { it.wire == op.getValue("action").strictText() }
                val draft = AnswerDraft(page = op["page"]?.jsonPrimitive?.content?.toInt() ?: 0,
                    optionIndex = op["option_index"]?.jsonPrimitive?.content?.toInt() ?: 0,
                    picks = op["picks"]?.let { Json.decodeFromJsonElement<Map<String, Set<String>>>(it) }.orEmpty(),
                    other = op["other"]?.let { Json.decodeFromJsonElement<Map<String, String>>(it) }.orEmpty())
                val context = AnswerContext(sending = op["sending"] == JsonPrimitive(true))
                adapter.observe(interaction, action, draft, context, AnswerBuilder.build(interaction, action, draft, context))
                worker.expect(ProjectionRule.Match)
            }
            assertEquals(15, worker.last?.compared)
            assertEquals(0, worker.last?.mismatches)
        }
    }

    @Test fun onlyRepresentableAnswerStepsReachJniAndDifferencesAreRedacted() {
        ShadowProjectionWorker {}.use { worker ->
            var calls = 0
            val adapter = ShadowAnswerStepAdapter(worker) { calls++; RustCoreProjections.answer(it) }
            val submit = AnswerAction.Submit
            val draft = AnswerDraft(other = mapOf(question.question to "\u00A0private-answer\u00A0"))
            fun sample(c: Interaction = card, d: AnswerDraft = draft, ctx: AnswerContext = AnswerContext(),
                action: AnswerAction = submit, local: AnswerResult = AnswerBuilder.build(c, action, d, ctx),
                rule: ProjectionRule = ProjectionRule.Unsupported) {
                adapter.observe(c, action, d, ctx, local)
                worker.expect(rule)
            }
            for (bad in listOf(card.copy(terminalOnly = true), card.copy(answerDelivery = "queued"), card.copy(canQueueAnswer = true),
                card.copy(terminalOnly = false, answerIn = "external"), card.copy(secret = true), card.copy(delegating = true),
                card.copy(degradedOutboundPreview = true), card.copy(toolName = "persona_triage"), card.copy(canCancel = true),
                card.copy(contextView = JsonObject(emptyMap())), card.copy(questions = listOf(question, question)),
                card.copy(questions = listOf(question.copy(options = listOf(QuestionOption("A", action = "defer"))))),
                card.copy(questions = listOf(question.copy(options = listOf(QuestionOption("B", preview = "private-preview"))))))) sample(bad)
            for (text in listOf("\u200B", "\u0085", "\u001C", "\uD800")) sample(d = AnswerDraft(other = mapOf(question.question to text)))
            sample(card.copy(questions = listOf(question.copy(options = List(40) { QuestionOption("x".repeat(4000) + it) }))))
            sample(d = draft.copy(page = 1)); sample(d = draft.copy(optionIndex = -1), action = AnswerAction.PickOption)
            sample(d = draft.copy(password = "private-password")); sample(d = draft.copy(picks = mapOf("gone" to setOf("B"))))
            sample(d = draft.copy(picks = mapOf(question.question to setOf("stale"))))
            sample(ctx = AnswerContext(entry = AnswerEntry.Notification)); sample(ctx = AnswerContext(locked = true))
            sample(ctx = AnswerContext(state = "unknown")); sample(ctx = AnswerContext(fullPlanRead = true)); sample(action = AnswerAction.Dismiss)
            val actual = AnswerBuilder.build(card, submit, draft)
            sample(local = actual.copy(resolution = Resolution(allow = true)))
            assertEquals(0, calls)
            assertEquals(0, worker.last?.mismatches)
            sample(rule = ProjectionRule.Match)
            sample(local = actual.copy(allowed = false), rule = ProjectionRule.AnswerGate)
            sample(local = actual.copy(nextPage = 1), rule = ProjectionRule.AnswerPage)
            sample(local = actual.copy(draft = draft.copy(picks = mapOf(question.question to setOf("B")))), rule = ProjectionRule.AnswerPicks)
            sample(local = actual.copy(draft = draft.copy(other = emptyMap())), rule = ProjectionRule.AnswerOther)
            sample(local = actual.copy(resolution = Resolution(answers = mapOf(question.question to "wrong"))), rule = ProjectionRule.AnswerResolution)
            assertEquals(6, calls)
            assertEquals(5, worker.last?.mismatches)
        }
    }

    @Test fun actualGroupedAndExpandedRoundsAndVisibleOwnerAlertsUseTheirOriginalOpening() {
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowBackgroundFoldAdapter(worker)
            fun sample(rows: List<Item>, policy: BackgroundFolding = folding, wrong: Boolean = false) {
                val shadow = if (!wrong) adapter else ShadowBackgroundFoldAdapter(worker) { """{"folds":false,"lock":"unknown"}""" }
                val projection = chatLines(rows.map(::LineItem))
                val local = AssistantConversation.project(projection.lines, rows, policy, inline = true)
                shadow.observe(ChatSnapshot(rows, loading = false), projection, policy, false, local)
                worker.expect(if (wrong) ProjectionRule.RoundFold else ProjectionRule.Match)
            }
            sample(items); sample(items, wrong = true)
            sample(items, folding.copy(open = setOf("bg-u")))
            sample(items + opening.copy(id = "next", seq = 4, source = null))
            val previous = listOf(opening.copy(id = "p", source = MessageSource("conversation")),
                call.copy(id = "use", toolUseId = "old"), receipt.copy(id = "result", toolUseId = "old"))
            val grouped = previous + items.map { it.copy(seq = it.seq + 3) }
            sample(grouped); sample(grouped, folding.copy(open = setOf("bg-group-p", "bg-u")))
            for (name in listOf("urgent_call", "notify_user")) sample(listOf(opening, call.copy(toolName = name), receipt))
            sample(listOf(opening, call.copy(toolName = "notify_user", toolInput = buildJsonObject { put("push_level", "P1") }), receipt))
            val reply = Item("a", 4, role = "assistant", kind = "text", text = "response")
            sample(items + reply.copy(narration = true)); sample(items + reply.copy(supervisionUser = true))
            sample(items + reply.copy(isError = true))
            assertEquals(1, worker.last?.mismatches)
        }
    }

    @Test fun pendingPartialAmbiguousOrLocallyClassifiedRoundsAreUnsupportedNotDrift() {
        ShadowProjectionWorker {}.use { worker ->
            val shadow = ShadowBackgroundFoldAdapter(worker) { error("private-unexpected-call") }
            fun skip(rows: List<Item> = items, policy: BackgroundFolding = folding, live: Boolean = false,
                snapshot: ChatSnapshot = ChatSnapshot(rows, loading = false)) {
                val projection = chatLines(rows.map(::LineItem), LineOptions(live = live))
                val local = AssistantConversation.project(projection.lines, rows, policy, inline = true)
                shadow.observe(snapshot, projection, policy, false, local)
                worker.expect(ProjectionRule.Unsupported)
            }
            skip(policy = folding.copy(active = ActivePendingSignals(activeToolUseIds = setOf("i"))))
            skip(policy = folding.copy(unified = false)); skip(live = true)
            skip(policy = folding.copy(timelinePolicy = TimelineReadPolicy(UIPlacementScope("global"), emptySet())))
            skip(listOf(receipt.copy(id = "late", seq = 4, toolUseId = "other")) + items)
            skip(listOf(opening.copy(text = "\u0085<persona-limit-continue />\nbody"), call, receipt))
            skip(snapshot = ChatSnapshot(items, loading = false, partial = true))
            skip(snapshot = ChatSnapshot(items, loading = false, streamingItemIds = setOf("r")))
            for (bad in listOf(opening.copy(ts = null), opening.copy(ts = "0001-01-01T00:00:00Z"),
                opening.copy(source = MessageSource("future")), opening.copy(source = MessageSource("conversation", ownerQuoted = true)),
                opening.copy(source = MessageSource("followup", title = "\u0085")), opening.copy(text = "<persona-limit-continue />"),
                opening.copy(from = "peer"), opening.copy(queued = true), opening.copy(clientMsgId = "app"),
                opening.copy(stored = StoredItem(false)))) skip(listOf(bad, call, receipt))
            for (bad in listOf(call.copy(toolName = "task_plan"), call.copy(toolName = "persona_tool_call"),
                call.copy(toolName = "mcp__persona__urgent_call"), call.copy(toolInput = buildJsonObject { put("owner_quote", "x") }),
                call.copy(fullSize = 10), call.copy(kind = "fold"))) skip(listOf(opening, bad, receipt))
            skip(items + receipt.copy(id = "dup")); skip(items.dropLast(1))
            skip(items + Item("reply", 4, role = "assistant", kind = "text", text = "unmarked final answer"))
            assertEquals(0, worker.last?.mismatches); assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun orderedGroupsUseManagerRankThenTimeAndIdNotSetEquality() {
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowSortOrderAdapter(worker) { raw ->
                check(!raw.contains("private-title"))
                check(Json.parseToJsonElement(raw).jsonObject.getValue("settings").jsonObject["agent_view"] == JsonPrimitive(true))
                RustCoreProjections.sort(raw)
            }
            fun sample(input: AgentListAdapter.Input) {
                adapter.observe(input, KotlinAgentListAdapter().project(input))
                worker.expect(ProjectionRule.Match)
            }
            sample(list); sample(list.copy(settings = settings.copy(folded = setOf("state/working", "!state/idle"))))
            sample(list.copy(pins = AgentPreferences(sessions = listOf("m/idle", "m/a"))))
            val scoped = list.sessions + AgentSession(Session("m", "waiting", view = AgentView(AgentPhase.Done,
                ReasonAsks(question = "private-title"), rank = 21)))
            sample(list.copy(sessions = scoped.map { it.copy(session = it.session.copy(manager = "owner")) },
                machines = listOf(Machine("m", manager = "owner"))))
            val machine = settings.copy(grouping = AgentGrouping.Machine)
            sample(list.copy(settings = machine)); sample(list.copy(settings = machine.copy(expandedIdle = setOf("machine-m"))))
            val recent = row("c", 30, "n").copy(stateSince = "2026-12-20T12:34:56.123456790Z")
            sample(list.copy(settings = machine.copy(sort = AgentSort.Updated), machines = listOf(Machine("m"), Machine("n")),
                sessions = list.sessions + recent))
            sample(list.copy(sessions = list.sessions + AgentSession(Session("m", "done",
                view = AgentView(AgentPhase.Done, ReasonUnseen(), rank = 20)))))
            val local = KotlinAgentListAdapter().project(list)
            val group = local.groups.first()
            assertEquals(listOf("m/b", "m/a"), group.rows.map { it.id })
            adapter.observe(list, local.copy(groups = local.groups.reversed())); worker.expect(ProjectionRule.SortGroups)
            adapter.observe(list, local.copy(groups = listOf(group.copy(rows = group.rows.reversed()), local.groups.last())))
            worker.expect(ProjectionRule.SortRows)
            adapter.observe(list, local.copy(groups = listOf(group.copy(visibleRows = emptyList()), local.groups.last())))
            worker.expect(ProjectionRule.SortVisible)
            assertEquals(3, worker.last?.mismatches)
        }
    }

    @Test fun unsupportedSortInputsNeverReachJniOrContributeToMismatchCounts() {
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowSortOrderAdapter(worker) { error("private-unexpected-call") }
            val local = KotlinAgentListAdapter().project(list)
            fun skip(input: AgentListAdapter.Input) {
                adapter.observe(input, local); worker.expect(ProjectionRule.Unsupported)
            }
            for (bad in listOf(settings.copy(grouping = AgentGrouping.Repo), settings.copy(grouping = AgentGrouping.MachineSpace),
                settings.copy(quick = AgentQuickFilter.Terminal), settings.copy(quick = AgentQuickFilter.NeedsYou),
                settings.copy(sort = AgentSort.Structural), settings.copy(hideBotmux = true), settings.copy(query = "private-query"),
                settings.copy(queryAncestors = setOf("x")), settings.copy(machineFilter = "m"), settings.copy(hierarchy = true),
                settings.copy(expandedAll = setOf("extra")), settings.copy(pendingGrouping = AgentGrouping.State),
                settings.copy(hideAgentIntroducedUnread = true), settings.copy(revealAgentIntroducedUnread = true),
                settings.copy(allCoveredBotHomes = setOf(idle.session.key)), settings.copy(kept = setOf("m/a")),
                settings.copy(spaceOrder = emptyList()), settings.copy(folded = setOf("state/idle", "!state/idle")))) {
                skip(list.copy(settings = bad))
            }
            skip(list.copy(held = "m/a")); skip(list.copy(sessions = list.sessions + idle))
            skip(list.copy(mutes = AgentPreferences(allowed = setOf("m/b"))))
            skip(list.copy(settings = settings.copy(grouping = AgentGrouping.Machine, sort = AgentSort.Updated),
                machines = listOf(Machine("n"), Machine("m")), sessions = list.sessions + row("z", 30, "n")))
            for (bad in listOf(idle.session.copy(view = null), idle.session.copy(manager = "other"),
                idle.session.copy(view = AgentView(AgentPhase.Unknown("future"), rank = 0)), idle.session.copy(machineId = "m~g12345678"),
                idle.session.copy(sessionId = "\u212A"), idle.session.copy(sessionId = "a/b"), idle.session.copy(foldedUnder = "a"),
                idle.session.copy(updatedAt = "1999-01-01T00:00:00Z"), idle.session.copy(updatedAt = "2026-12-20T12:34:56.1234567891Z"))) {
                skip(list.copy(sessions = listOf(AgentSession(bad))))
            }
            assertEquals(0, worker.last?.mismatches); assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun theRealListAdapterReturnsKotlinAndObservesOnlyWhenEnabled() {
        val saved = ProjectionAdapters.enabled
        val worker = ProjectionAdapters.worker
        try {
            ProjectionAdapters.enabled = false
            val kotlin = KotlinAgentListAdapter().project(list)
            ProjectionAdapters.enabled = true
            assertEquals(kotlin, KotlinAgentListAdapter().project(list))
            worker.expect(ProjectionRule.Match)
            val last = worker.last
            assertEquals(ProjectionKind.Sort, last?.domain)
            ProjectionAdapters.enabled = false
            KotlinAgentListAdapter().project(list)
            worker.awaitIdle(); assertSame(last, worker.last)
        } finally { ProjectionAdapters.enabled = saved }
    }

    @Test fun malformedRepliesAndExceptionsNeverReachTheDiagnosticSink() {
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(sink = events::add).use { worker ->
            val draft = AnswerDraft()
            val action = AnswerAction.PickOption
            val result = AnswerBuilder.build(card, action, draft)
            val bad = ShadowAnswerStepAdapter(worker) { error("private-exception") }
            bad.observe(card, action, draft, AnswerContext(), result); worker.expect(ProjectionRule.Failure)
            ShadowSortOrderAdapter(worker) { "{" }.observe(list, KotlinAgentListAdapter().project(list))
            worker.expect(ProjectionRule.Failure)
            val projection = chatLines(items.map(::LineItem))
            ShadowBackgroundFoldAdapter(worker) { "" }.observe(ChatSnapshot(items, loading = false), projection, folding, false,
                AssistantConversation.project(projection.lines, items, folding, inline = true))
            worker.expect(ProjectionRule.Rejected)
            assertEquals(3, events.last().failures); assertEquals(0, events.last().mismatches)
            assertTrue(events.none { it.toString().contains("private-") })
        }
    }
}
