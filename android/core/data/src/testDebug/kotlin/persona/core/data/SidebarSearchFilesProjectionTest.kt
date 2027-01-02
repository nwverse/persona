package persona.core.data

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Direction
import persona.core.contracts.DirectionAgent
import persona.core.contracts.DirectionTree
import persona.core.contracts.ExternalDirection
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskNote
import persona.core.contracts.Visualization
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ConversationGroup
import persona.core.contracts.api.ConversationGroupsSetting
import persona.core.contracts.api.ConversationPin
import persona.core.contracts.api.ConversationTagFilters
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonAsks
import persona.core.contracts.generated.ReasonSeen
import persona.core.domain.ConversationGroupSection
import persona.core.rustcore.RustCoreProjections

class SidebarSearchFilesProjectionTest {
    private fun ShadowProjectionWorker.expect(rule: ProjectionRule) {
        awaitIdle()
        assertEquals(rule, last?.rule)
    }

    private fun chat(id: String) = Session(machineId = "m", sessionId = id, title = "private-title", assistant = true,
        status = "idle", updatedAt = "2026-12-10T12:00:00.001Z")
    private val main = chat("main")
    private val lead = chat("lead")
    private val pin = chat("pin").copy(origin = "task")
    private val group = ConversationGroup("work", "blue")
    private val normal = chat("normal").copy(tags = listOf("work"))
    private val rows = List(7) { chat("row-$it") }
    private val task = chat("scheduled").copy(origin = "task")
    private val snapshot = AssistantSnapshot(main.key, listOf(main, lead, pin, normal, task, chat("aside").copy(origin = "aside"),
        chat("archived").copy(archived = true), chat("removed").copy(deleted = true)) + rows,
        leaders = listOf(lead.sessionId), conversationPins = listOf(ConversationPin("pin", "old")),
        conversationTagFilters = ConversationTagFilters(listOf(group.tag)), conversationOrder = listOf("row-6", "row-6"))
    private val ordered = listOf(rows.last()) + rows.dropLast(1)
    private val others = listOf(rows.last(), normal) + rows.dropLast(1) + task
    private val groups = listOf(ConversationGroupSection(group, listOf(normal)))

    @Test fun allChatsIncludesTasksAndRowsPastTheRecentLimitButNeverMainOrPins() {
        val caller = Thread.currentThread()
        val inputs = mutableListOf<JsonObject>()
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowSidebarChatsAdapter(worker) { raw ->
                check(Thread.currentThread() !== caller && "private-title" !in raw)
                inputs += Json.parseToJsonElement(raw).jsonObject
                RustCoreProjections.sidebarChats(raw)
            }
            fun sample(s: AssistantSnapshot = snapshot, selected: Session? = main, all: List<Session> = others,
                pins: List<Session> = listOf(pin), sections: List<ConversationGroupSection<Session>> = groups) {
                adapter.observe(s, false, false, selected, listOf(lead), pins, all, sections, ordered.take(5), 5)
            }
            sample(); worker.expect(ProjectionRule.Match)
            assertEquals(listOf(5, 0), inputs.map { it["recent_limit"] }.map { it?.jsonPrimitive?.content?.toInt() })
            val custom = ConversationGroup("custom", "gray")
            sample(snapshot.copy(conversationGroups = ConversationGroupsSetting(listOf(group, custom))),
                sections = groups + ConversationGroupSection(custom, emptyList()))
            worker.expect(ProjectionRule.Match)
            val withView = rows[0].copy(state = "working", view = AgentView(AgentPhase.Idle, ReasonSeen(), rank = 1))
            sample(snapshot.copy(conversations = snapshot.conversations.map { if (it == rows[0]) withView else it }))
            worker.expect(ProjectionRule.Match)
            val ortho = snapshot.copy(conversationPinsOrthogonal = true,
                conversationPins = listOf(ConversationPin("lead")) + snapshot.conversationPins)
            adapter.observe(ortho, false, true, main, emptyList(), listOf(lead, pin), others, groups, ordered.take(5), 5)
            worker.expect(ProjectionRule.Match)
            sample(selected = null); worker.expect(ProjectionRule.SidebarMain)
            sample(all = others.dropLast(1)); worker.expect(ProjectionRule.SidebarOthers)
            sample(pins = emptyList()); worker.expect(ProjectionRule.SidebarSections)
            sample(sections = emptyList()); worker.expect(ProjectionRule.SidebarSections)
            assertEquals(4, worker.last?.mismatches)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun filtersExternalDirectionsActiveLeadersAndAmbiguousLegacySnapshotsNeverEnterJni() {
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowSidebarChatsAdapter(worker) { error("unexpected native call") }
            fun skip(s: AssistantSnapshot, filtered: Boolean = false, ortho: Boolean = s.conversationPinsOrthogonal) {
                adapter.observe(s, filtered, ortho, main, listOf(lead), listOf(pin), others, groups, ordered.take(5), 5)
                worker.expect(ProjectionRule.Unsupported)
            }
            skip(snapshot, filtered = true)
            skip(snapshot, ortho = true)
            skip(snapshot.copy(mainSession = null))
            skip(snapshot.copy(mainSession = SessionKey("moved", "main")))
            skip(snapshot.copy(leaders = listOf("lead", "lead")))
            skip(snapshot.copy(externalDirections = mapOf("remote" to ExternalDirection())))
            skip(snapshot.copy(directionTree = DirectionTree(listOf(Direction("lead", sessions = listOf(
                DirectionAgent("m", "row-1", assistant = true)))))))
            skip(snapshot.copy(conversationPinsOrthogonal = true, directionTree = DirectionTree(listOf(Direction("lead", running = true)))))
            skip(snapshot.copy(conversationOrder = listOf(" row-0")))
            skip(snapshot.copy(conversationGroups = ConversationGroupsSetting(listOf(group, group))))
            skip(snapshot.copy(conversationTagFilters = ConversationTagFilters(List(21) { "tag$it" })))
            val next = chat("next")
            for (bad in listOf(pin, next.copy(sessionId = ""), next.copy(machineId = "other"), next.copy(assistant = false),
                next.copy(origin = " aside"), next.copy(unlisted = true), next.copy(space = "x"), next.copy(state = "working"),
                next.copy(updatedAt = "2026-12-10T12:00:00.0011Z"), next.copy(updatedAt = "0001-01-01T00:00:00Z"),
                next.copy(manager = "other"), next.copy(awaitsReply = true), next.copy(pendingInteractions = 1),
                next.copy(view = AgentView(AgentPhase.Done, ReasonAsks(), rank = 1)), next.copy(state = "unread",
                    turnErrorKind = "usage_limit", turnErrorResetsAt = next.updatedAt))) {
                skip(snapshot.copy(conversations = snapshot.conversations + bad))
            }
            assertEquals(0, worker.last?.compared)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun fieldsAreOrderedPairsNotTheOwnerIndexOrASortedToolMap() {
        val caller = Thread.currentThread()
        val samples = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(sink = samples::add).use { worker ->
            val adapter = ShadowChatSearchAdapter(worker) { raw ->
                check(Thread.currentThread() !== caller && "hidden-prompt" !in raw && "private-path" !in raw)
                RustCoreProjections.chatSearch(raw)
            }
            fun match(item: Item, vararg fields: Pair<String, String>) {
                adapter.observe(item, fields.toList()); worker.expect(ProjectionRule.Match)
            }
            val owner = Item("i", role = "user", kind = "text", text = " private-word ")
            match(owner, "text" to "private-word")
            match(owner.copy(text = "<persona-context kind=\"context\" title=\"title\">body</persona-context>\nanswer", clientMsgId = "id"),
                "text" to "answer", "quoted" to "title\nbody")
            match(owner.copy(injected = Injected("system", line = "line", detail = "detail"), text = "hidden-prompt"),
                "event" to "line\ndetail")
            val assistant = owner.copy(role = "assistant", text = "**private-word**")
            match(assistant, "text" to "**private-word**")
            match(assistant.copy(withdrawn = true))
            match(assistant.copy(kind = "thinking"), "thinking" to "**private-word**")
            match(assistant.copy(kind = "visualization", visualization = Visualization(path = "private-path", title = "Page")), "event" to "Page")
            val tool = assistant.copy(kind = "tool_use", toolName = "Read", toolInput = Json.parseToJsonElement(
                """{"z":"first","a":[1,false,null,{"x":"second"}]}"""), task = TaskNote(title = "job", status = "running"))
            val fields = listOf("tool_input" to "**private-word**", "tool_name" to "Read", "tool_input" to "first\nsecond",
                "event" to "job\nrunning")
            match(tool, *fields.toTypedArray())
            adapter.observe(tool, fields.reversed()); worker.expect(ProjectionRule.ChatFields)
            adapter.observe(owner, listOf("event" to "private-word")); worker.expect(ProjectionRule.ChatFields)
            assertEquals(2, worker.last?.mismatches)
            assertFalse(samples.toString().contains("private"))
        }
    }

    @Test fun localPhotoNotesFallbackTitlesPromptSyntaxAndTruncatedInputsAreNotDrift() {
        val user = Item("i", role = "user", kind = "text", text = "a")
        val page = user.copy(kind = "visualization")
        val tool = user.copy(kind = "tool_use")
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowChatSearchAdapter(worker) { error("unexpected native call") }
            adapter.observe(user, listOf("local" to "a")); worker.expect(ProjectionRule.Unsupported)
            for (item in listOf(user.copy(role = ""), user.copy(id = "\u0085"), user.copy(kind = "image"),
                user.copy(fullSize = 30), user.copy(text = "a[Image #1]  b"), user.copy(text = "<persona-answer-again />\nreply"),
                user.copy(text = "a<persona-file path=\"p\"/>b"), user.copy(text = "\ud800"), user.copy(text = "a".repeat(65_537)),
                user.copy(text = "<persona-context kind=\"context\" title=\"title\">body</persona-context>相关图片：a.jpg", clientMsgId = "typed"), // i18n-ignore: legacy photo note
                user.copy(injected = Injected("notice", line = "line", detail = " ")),
                page.copy(visualization = Visualization(path = "page.html")), page.copy(visualization = Visualization(title = "A  B")),
                user.copy(role = "assistant", text = "```persona-card\n{}\n```"),
                tool.copy(toolName = "mcp__persona__secret_run"), tool.copy(toolInput = JsonPrimitive(Double.NaN)),
                tool.copy(toolInput = Json.parseToJsonElement("[".repeat(35) + "]".repeat(35))))) {
                adapter.observe(item, emptyList()); worker.expect(ProjectionRule.Unsupported)
            }
            assertEquals(0, worker.last?.compared)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun filesAndAttachmentsHaveDifferentSuffixesAndNoNativeDirectoryKind() {
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(sink = events::add).use { worker ->
            val adapter = ShadowFileKindsAdapter(worker)
            val match = ProjectionRule.Match
            val skip = ProjectionRule.Unsupported
            fun icon(name: String, chip: Boolean, local: String, expected: ProjectionRule) {
                adapter.observe(name, chip, local); worker.expect(expected)
            }
            for (chip in listOf(false, true)) {
                icon("private-name", chip, "file", match)
                icon(".gitignore", chip, "file", match)
                icon(".zip", chip, "file", match)
                icon("p.q/a.PNG", chip, "image", match)
                icon("a.PDF", chip, "file-text", match)
                icon("a.key", chip, "file", match)
                icon("a.json", chip, "code", match)
                icon("a.tar.gz", chip, if (chip) "file" else "archive", if (chip) skip else match)
                icon("a.csv", chip, if (chip) "file-text" else "file", if (chip) match else skip)
                icon("a.avif", chip, if (chip) "image" else "file", if (chip) match else skip)
                for (name in listOf("a.tiff", "a.docx", "a.mjs", "a.sqlite", "a.jar", "a.mp4", "a.mp3", "a.ttf", "a.pptx",
                    "a.xlsx", "a.htm", "a.bash", "a.ini", ".jpg", ".tar.gz", "x/", "a.zip ", "a.\ud800", "C:\\a.png")) {
                    icon(name, chip, "file", skip)
                }
                icon("a.jpg", chip, "file", ProjectionRule.FileIcon)
            }
            repeat(8) { adapter.sample("private-name.kt", true, "code") }
            worker.expect(match)
            val count = events.size
            adapter.sample("private-name.kt", true, "code"); worker.awaitIdle(); assertEquals(count, events.size)
            adapter.sample("private-name.kt", true, "image"); worker.expect(ProjectionRule.FileIcon)
            assertEquals(3, worker.last?.mismatches)
            assertFalse(events.toString().contains("private"))
        }
    }

    @Test fun onlyAsciiKReachesJniEvenThoughTheKelvinSignAlsoLowercasesToK() {
        var calls = 0
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowFileKindsAdapter(worker) { raw ->
                calls++
                RustCoreProjections.fileKinds(raw)
            }
            for (chip in listOf(false, true)) {
                // U+212A is the Kelvin sign, not ASCII K (U+004B). Check before lowercasing.
                val before = calls
                for (slot in listOf("file", "code")) {
                    adapter.observe("a.\u212At", chip, slot)
                    worker.expect(ProjectionRule.Unsupported)
                }
                assertEquals(before, calls)
                adapter.observe("a.Kt", chip, "code")
                worker.expect(ProjectionRule.Match)
                adapter.observe("a.Kt", chip, "file")
                worker.expect(ProjectionRule.FileIcon)
                assertEquals(before + 2, calls)
            }
            assertEquals(4, worker.last?.skipped)
            assertEquals(2, worker.last?.mismatches)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun allSharedExtensionsHaveAnExplicitDecisionForEachAndroidReader() {
        val table = File(System.getProperty("persona.repo.root"), "spec/fixtures/file-kinds/kinds.json")
        val kinds = Json.parseToJsonElement(table.readText()).jsonObject.getValue("kinds").jsonArray
        assertEquals(14, kinds.size)
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowFileKindsAdapter(worker)
            for (kind in kinds) for (ext in kind.jsonObject.getValue("extensions").jsonArray) {
                val name = "example." + ext.jsonPrimitive.content.uppercase()
                for (chip in listOf(false, true)) {
                    // A deliberately wrong slot must never pass. Only explicit differences are exempt.
                    adapter.observe(name, chip, "wrong")
                    worker.awaitIdle()
                    assertTrue(worker.last?.rule in setOf(ProjectionRule.Unsupported, ProjectionRule.FileIcon))
                }
            }
            assertEquals(416, worker.last!!.skipped + worker.last!!.mismatches)
            assertEquals(96, worker.last!!.mismatches)
            assertEquals(0, worker.last!!.failures)
        }
    }

    @Test fun malformedAnswersAndWorkerFailuresCannotLeakInputsOrChangeLocalResults() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(sink = reports::add).use { worker ->
            val raising: (String) -> String = { error("private-failure") }
            ShadowSidebarChatsAdapter(worker, raising).observe(snapshot, false, false, main, listOf(lead), listOf(pin), others, groups, ordered.take(5), 5)
            worker.expect(ProjectionRule.Failure)
            ShadowChatSearchAdapter(worker, raising).observe(Item("i", kind = "notice", text = "private-text", role = "user"), emptyList())
            worker.expect(ProjectionRule.Failure)
            ShadowFileKindsAdapter(worker, raising).observe("private-path.png", true, "image")
            worker.expect(ProjectionRule.Failure)
            ShadowFileKindsAdapter(worker) { """{"kind":"image","color":null}""" }.observe("a.png", false, "image")
            worker.expect(ProjectionRule.Failure)
            ShadowChatSearchAdapter(worker) { """{"fields":[],"fields":[],"index":null}""" }
                .observe(Item("i", kind = "thinking", role = "assistant"), emptyList())
            worker.expect(ProjectionRule.Failure)
            assertEquals(5, worker.last?.failures)
            assertEquals(0, worker.last?.compared)
            assertFalse(reports.toString().contains("private"))
        }
    }
}
