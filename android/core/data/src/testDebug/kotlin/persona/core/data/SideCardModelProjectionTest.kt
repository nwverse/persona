package persona.core.data

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Question
import persona.core.contracts.Session
import persona.core.contracts.SessionChildren
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.PendingCard
import persona.core.contracts.generated.PendingCardAction
import persona.core.contracts.generated.PendingCardActionKey
import persona.core.contracts.generated.PendingCardClass
import persona.core.domain.FixtureReader
import persona.core.domain.sort.AgentSession
import persona.core.domain.sort.SideRollup
import persona.core.domain.sort.foldRows
import persona.core.domain.sort.sideRollup
import persona.core.domain.sort.sideSessions
import persona.core.rustcore.RustCoreProjections

class SideCardModelProjectionTest {
    private val parent = Session("m", "parent", state = "idle", children = SessionChildren(total = 1, sides = 1, sidesWorking = 1, working = 1))
    private val side = Session("m", "side", state = "working", foldedUnder = "parent", foldedAs = "side")
    private val card = Interaction("request-private", "m", "side", foldedUnder = "parent", foldedAs = "side", kind = "question",
        canCancel = true, questions = listOf(Question("question-private")), summary = "body-private")
    private val root = File(checkNotNull(System.getProperty("persona.repo.root")))
    private fun file(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private fun JsonObject.text(name: String) = getValue(name).jsonPrimitive.content

    private fun ShadowSideFoldAdapter.list(sessions: List<Session>, hierarchy: Boolean = true) {
        val rows = sessions.map(::AgentSession)
        rows(rows, foldRows(rows, hierarchy), hierarchy)
    }

    @Test fun compareHubDecoratedPagesPanelsAndStampedCardsThroughJni() {
        val events = mutableListOf<ProjectionDiagnostic>()
        val cases = FixtureReader.read("side-fold")
        assertEquals(15, cases.size)
        ShadowProjectionWorker { events.add(it) }.use { worker ->
            val adapter = ShadowSideFoldAdapter(worker)
            for (case in cases) {
                val name = case.value.text("name")
                val input = case.value.getValue("input").jsonObject
                // Clients receive manager placements, not the pre-fold inventory used in the Rust replay.
                val fold = case.value.getValue("expected").jsonObject.getValue("fold").jsonObject
                fun decorated(row: JsonObject): JsonObject {
                    val key = "${row.text("machine_id")}/${row.text("session_id")}"
                    return JsonObject(row + fold[key]?.jsonObject.orEmpty())
                }
                val rows = input.getValue("sessions").jsonArray.map { JsonCodec.decodeFromJsonElement<Session>(decorated(it.jsonObject)) }
                    .filterNot { it.isArchivedAgent }
                val cards = input.getValue("interactions").jsonArray.map { JsonCodec.decodeFromJsonElement<Interaction>(decorated(it.jsonObject)) }
                val start = events.size
                adapter.list(rows)
                if (cards.isNotEmpty()) adapter.routes(cards, true)
                for (session in rows) {
                    val children = rows.filter { it.foldedUnderKey == session.key }
                    val sides = sideSessions(children, session.key)
                    if (sides.isNotEmpty()) adapter.panel(session, children, sides, sideRollup(session, sides, children))
                }
                worker.awaitIdle()
                assertTrue(name, events.size > start)
                for (event in events.drop(start)) {
                    val through = name == "a_side_child_belongs_to_the_side" && event.domain == ProjectionKind.SidePanel
                    assertEquals("$name: $event", if (through) ProjectionRule.Unsupported else ProjectionRule.Match, event.rule)
                }
            }
            assertEquals(15, events.count { it.domain == ProjectionKind.SideFold })
            assertEquals(4, events.count { it.domain == ProjectionKind.CardRoutes })
            assertEquals(8, events.count { it.domain == ProjectionKind.SidePanel })
            assertEquals(1, events.last().skipped)
            assertEquals(0, events.last().dropped)
        }
    }

    @Test fun interactionOffersAndDeclaredDecisionCardsUseOnlyTheirOwnFacts() {
        val events = mutableListOf<ProjectionDiagnostic>()
        val cases = listOf(file("spec/fixtures/card-actions/cases.json"), file("spec/fixtures/card-actions/leader-and-review.json"))
            .flatMap { it.getValue("cases").jsonArray }.map { it.jsonObject }
        val unsupported = setOf("assistant-question-without-no-hand-back", "independent-review", "tool-loop-check", "mcp-form",
            "terminal-command-cut", "module-card", "task-decision-expired-question", "task-without-ask")
        val seen = mutableSetOf<String>()
        ShadowProjectionWorker { events.add(it) }.use { worker ->
            val adapter = ShadowCardActionsAdapter(worker) { raw ->
                val input = Json.parseToJsonElement(raw).jsonObject
                val facts = input["facts"]?.jsonObject
                assertFalse(raw, listOf("private", "card", "questions", "summary", "tool_input", "detail", "message_preview", "chosen")
                    .any { raw.contains("\"$it\"") })
                assertFalse(raw.contains("-private"))
                assertFalse(facts?.get("ask")?.jsonObject?.containsKey("card") == true)
                RustCoreProjections.cardActions(raw)
            }
            for (case in cases) {
                val name = case.text("name")
                val input = case.getValue("input").jsonObject
                when (input.text("shape")) {
                    "interaction" -> {
                        val raw = input.getValue("interaction").jsonObject
                        val ix = JsonCodec.decodeFromJsonElement<Interaction>(JsonObject(mapOf("id" to JsonPrimitive("ix")) + raw))
                        adapter.interaction(ix, ix.kind == "question" && ix.canCancel != true)
                    }
                    "decision" -> {
                        val expired = input["expired"] == JsonPrimitive(true)
                        val id = if (expired) "todo_ask_question" else "task"
                        val facts = JsonObject(input.getValue("facts").jsonObject + ("id" to JsonPrimitive(id)))
                        val decoded = JsonCodec.decodeFromJsonElement<Todo>(facts)
                        val card = JsonCodec.decodeFromJsonElement<PendingCard>(case.getValue("expected"))
                        val leaders = input["direction_leaders"]?.jsonArray.orEmpty().map { it.jsonPrimitive.content }.toSet()
                        adapter.decisions(listOf(decoded.copy(ask = decoded.ask?.copy(card = card))), leaders, null)
                    }
                    else -> continue // Drafts and write-backs are separate feed records, not Interaction or TodoAsk.
                }
                worker.awaitIdle()
                if (name in unsupported) seen.add(name)
                assertEquals("$name: ${events.last()}", if (name in unsupported) ProjectionRule.Unsupported else ProjectionRule.Match,
                    events.last().rule)
            }
            assertEquals(unsupported, seen)
            assertEquals(35, events.size)
            assertEquals(27, events.last().compared)
        }
    }

    @Test fun everySharedModelOperationUsesRealKotlinAndJniIncludingFalseAndEmptyLabels() {
        val names = file("spec/fixtures/model-names/names.json")
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { events.add(it) }.use { worker ->
            var clock = 0L
            val adapter = ShadowModelNamesAdapter(worker, { clock })
            for (op in listOf("display", "compact", "same")) for (case in names.getValue(op).jsonArray) {
                val cells = case.jsonArray.map { it.jsonPrimitive.content }
                clock += 1_000_000_000L
                when (op) {
                    "display" -> adapter.display(cells.first())
                    "compact" -> adapter.compact(cells.first())
                    else -> adapter.same(cells[0], cells[1])
                }
                worker.awaitIdle()
                assertEquals("$op: $cells", ProjectionRule.Match, events.last().rule)
            }
            assertEquals(164, events.last().compared)
        }
    }

    @Test fun repeatedModelReadsDoNotDisplaceOtherWorkAndRetryAfterExpiry() {
        val caller = Thread.currentThread()
        val release = CountDownLatch(1)
        val events = mutableListOf<ProjectionDiagnostic>()
        val threads = mutableSetOf<Thread>()
        ShadowProjectionWorker(5) { events.add(it); threads.add(Thread.currentThread()) }.use { worker ->
            var clock = 0L
            val models = ShadowModelNamesAdapter(worker, { clock }) {
                assertTrue(release.await(10, TimeUnit.SECONDS))
                threads.add(Thread.currentThread())
                RustCoreProjections.modelNames(it)
            }
            try {
                repeat(1000) {
                    models.display("model-private")
                    models.compact("model-private")
                    models.same("model-private", "other")
                    models.same("model-private", "model-private")
                }
                ShadowSideFoldAdapter(worker).routes(listOf(card), true)
                assertTrue(events.isEmpty())
            } finally { release.countDown() }
            worker.awaitIdle()
            assertEquals(5, events.size)
            assertEquals(ProjectionKind.CardRoutes, events.last().domain)
            clock = 999_999_999L
            models.display("model-private")
            clock++
            models.display("model-private")
            worker.awaitIdle()
            assertEquals(6, events.size)
            assertEquals(0, events.last().dropped)
            assertEquals(6, events.last().compared)
            assertNotEquals(caller, threads.single())
            assertFalse(events.toString().contains("private"))
        }
    }

    @Test fun clientOnlyScopesOldCardsAndOversizeInputsDoNotReachJni() {
        val never: (String) -> String = { error("must not reach JNI") }
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(24) { events.add(it) }.use { worker ->
            val sides = ShadowSideFoldAdapter(worker, never)
            sides.list(listOf(parent, side.copy(state = "idle"))) // Local Seen disagrees with the stamped counts.
            sides.list(listOf(parent, side.copy(foldedUnderMachineId = "other")))
            sides.list(listOf(parent, side.copy(manager = "other")))
            sides.list(listOf(parent, side.copy(sessionId = parent.sessionId)))
            sides.list(listOf(parent.copy(isSubagent = true, agent = "codex")), hierarchy = false)
            sides.list(listOf(parent.copy(agent = "codex", parentThreadId = "old")))
            sides.routes(listOf(card), false)
            sides.routes(listOf(card.copy(foldedUnderMachineId = "other")), true)
            sides.routes(listOf(card.copy(foldedAs = "extension")), true)
            sides.routes(listOf(card.copy(foldedSide = "through")), true)
            sides.routes(listOf(card, card), true)
            sides.routes(List(4097) { card }, true)
            val actions = ShadowCardActionsAdapter(worker, never)
            actions.interaction(card.copy(kind = "unknown"), false)
            actions.interaction(card.copy(terminalOnly = true), false)
            actions.interaction(card.copy(mirrorOf = "ix"), false)
            actions.interaction(card.copy(questions = null), false)
            for (declared in listOf(null, PendingCard(PendingCardClass.Unknown("new")),
                PendingCard(actions = listOf(PendingCardAction(PendingCardActionKey.Unknown("other")))),
                PendingCard(actions = listOf(PendingCardAction(PendingCardActionKey.AskInDirection))))) {
                actions.decisions(listOf(Todo("id", ask = TodoAsk(card = declared))), emptySet(), null)
            }
            val models = ShadowModelNamesAdapter(worker, project = never)
            models.display("x".repeat(513))
            models.compact("x".repeat(513))
            models.same("pick", "x".repeat(513))
            worker.awaitIdle()
            assertEquals(23, events.size)
            assertEquals(23, events.last().skipped)
            assertEquals(0, events.last().compared + events.last().failures)
        }
    }

    @Test fun alteredResultsAndBridgeFailuresAreNotParity() {
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(24) { events.add(it) }.use { worker ->
            ShadowSideFoldAdapter(worker) { RustCoreProjections.sideFold(it).replace("working", "idle") }.list(listOf(parent, side))
            for (key in listOf("home", "chat")) {
                ShadowSideFoldAdapter(worker) { RustCoreProjections.sideFold(it).replace(key, "different") }.routes(listOf(card), true)
            }
            ShadowSideFoldAdapter(worker).panel(parent, listOf(side), emptyList(), SideRollup())
            ShadowSideFoldAdapter(worker).panel(parent, listOf(side), listOf(side), SideRollup(1, true))
            ShadowCardActionsAdapter(worker).interaction(card, true)
            ShadowCardActionsAdapter(worker) { RustCoreProjections.cardActions(it).replace("answer", "approve") }.interaction(card, false)
            ShadowCardActionsAdapter(worker) { RustCoreProjections.cardActions(it).replace("true", "false") }
                .interaction(card.copy(requiresReview = true), false)
            ShadowModelNamesAdapter(worker) { "\"wrong\"" }.compact("label")
            ShadowModelNamesAdapter(worker) { "false" }.same("same", "same")
            ShadowModelNamesAdapter(worker) { RustCoreProjections.modelNames(it).replace("1M", "2M") }.display("name[1m]")
            for (bad in listOf("", "malformed-private", null)) {
                val fail: (String) -> String = { bad ?: error("private-exception") }
                ShadowSideFoldAdapter(worker, fail).routes(listOf(card), true)
                ShadowCardActionsAdapter(worker, fail).interaction(card, false)
                ShadowModelNamesAdapter(worker, project = fail).display("private-name")
            }
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.Rows, ProjectionRule.CardRoutes, ProjectionRule.CardRoutes,
                ProjectionRule.SideMembers, ProjectionRule.SideRollup, ProjectionRule.CardActions, ProjectionRule.CardClass,
                ProjectionRule.CardReview, ProjectionRule.ModelName, ProjectionRule.ModelIdentity, ProjectionRule.ModelContext) +
                List(3) { ProjectionRule.Rejected } + List(6) { ProjectionRule.Failure }, events.map { it.rule })
            assertEquals(11, events.last().mismatches)
            assertEquals(9, events.last().failures)
            assertFalse(events.toString().contains("private"))
        }
    }
}
