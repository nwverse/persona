package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionCapabilities
import persona.core.domain.rewind.BranchView
import persona.core.domain.rewind.Rewind
import persona.core.domain.rewind.RewindEligibilityInput
import persona.core.domain.rewind.SelectedBranch

class RewindEditBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private fun JsonObject.text(key: String) = get(key)?.jsonPrimitive?.contentOrNull
    private fun JsonObject.flag(key: String) = get(key)?.jsonPrimitive?.boolean ?: false

    private fun project(operation: String, input: JsonObject): JsonObject {
        val request = buildJsonObject { put("operation", operation); put("input", input) }
        val result = NativeBridge.projectRewindEdit(request.toString())
        assertTrue(operation, result.isNotEmpty())
        return Json.parseToJsonElement(result).jsonObject
    }

    @Test fun allThreeContractsThroughHostJni() {
        val manifest = read("native/app-core/tests/rewind_edit_manifest.json")
        val suites = mapOf("eligibility" to 36, "rewind_points" to 26, "branch_view" to 8)
        assertEquals(suites.keys, manifest.keys)
        for ((op, count) in suites) {
            val doc = read("spec/fixtures/rewind-edit/$op.json")
            val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
            val names = manifest.getValue(op).jsonArray
            assertEquals(JsonPrimitive(1), doc.getValue("version"))
            assertEquals(count, rows.size)
            assertEquals(count, names.distinct().size)
            assertEquals(names, rows.map { it.getValue("name") })
            assertNotEquals(names, rows.reversed().map { it.getValue("name") })
            for (row in rows) {
                val name = row.text("name")!!
                val input = row.getValue("input").jsonObject
                val actual = project(op, input)
                assertEquals(name, row.getValue("expected"), actual)
                when (op) {
                    "branch_view" -> assertEquals(name, kotlinView(input), actual)
                    "eligibility" -> assertEquals(name, kotlinEdit(input), actual)
                    "rewind_points" -> {
                        // Kotlin has no any-point picker. Check the underlying edit decision on all
                        // candidates and the actual rewind gate on peers without the capability.
                        val edit = kotlinEdit(input)
                        assertEquals(name, edit, project("eligibility", input))
                        val caps = input.getValue("session").jsonObject["capabilities"]
                        if (caps == null || caps == JsonNull || !caps.jsonObject.flag("rewind_any_point")) {
                            assertEquals(name, edit.getValue("can_rewind"), actual.getValue("can_rewind"))
                        }
                    }
                }
            }
            println("JNI rewind_edit/$op: $count/$count complete results")
        }
        System.getProperty("persona.rewind.trace")?.let { path ->
            val requests = Json.parseToJsonElement(File(path).readText()).jsonArray
            val counts = mutableMapOf<String, Int>()
            for (request in requests) {
                val row = request.jsonObject
                assertEquals(setOf("operation", "input"), row.keys)
                val op = row.text("operation")!!
                val input = row.getValue("input").jsonObject
                // Every generated point also has a separate eligibility request. Only compare
                // operations with an independent Kotlin reader, not the picker with itself.
                if (op == "rewind_points") continue
                val expected = if (op == "eligibility") kotlinEdit(input) else kotlinView(input)
                assertEquals("$op/${counts[op] ?: 0}", expected, project(op, input))
                counts[op] = (counts[op] ?: 0) + 1
            }
            assertEquals(mapOf("eligibility" to 36 + 1536 + 1024, "branch_view" to 8 + 42 + 15 + 6), counts)
            println("Kotlin differential: $counts complete results")
        }
    }

    // Outside the shared cases Kotlin offers Edit as new even for guest pictures. Web and
    // Apple hide the text action. Keep this separate from the complete parity assertions.
    @Test fun guestImageLabelsDoNotGrantRewind() {
        val input = Json.parseToJsonElement("""{
            "viewer_role":"full", "session":{"session_id":"s","assistant":true,"guest":true},
            "item":{"id":"u","role":"user","kind":"image","image_only":true}
        }""").jsonObject
        val android = kotlinEdit(input)
        val core = project("eligibility", input)
        assertEquals("edit_as_new", android.text("action_label"))
        assertEquals("none", core.text("action_label"))
        for (result in listOf(android, core)) {
            assertEquals("guest", result.text("block_reason"))
            assertEquals(JsonPrimitive(false), result.getValue("can_rewind"))
        }
    }

    private fun kotlinEdit(input: JsonObject): JsonObject {
        val s = input.getValue("session").jsonObject
        val item = input.getValue("item").jsonObject
        val got = Rewind.evaluate(RewindEligibilityInput(
            viewerRole = input.text("viewer_role")!!,
            sessionId = s.text("session_id")!!,
            assistant = s.flag("assistant"),
            agent = s.text("agent"),
            sourceKind = s.text("source_kind"),
            isSubagent = s.flag("is_subagent"),
            guest = s.flag("guest"),
            archived = s.flag("archived"),
            readOnly = s.flag("read_only"),
            state = s.text("state") ?: "idle",
            starting = s.flag("starting"),
            pendingInteractions = s["pending_interactions"]?.jsonPrimitive?.int ?: 0,
            hasQueuedMessages = s.flag("has_queued_messages"),
            hasPendingInput = s.flag("has_pending_input"),
            switching = s.flag("switching"),
            localSending = s.flag("local_sending"),
            capabilities = s["capabilities"]?.let { JsonCodec.decodeFromJsonElement<SessionCapabilities?>(it) },
            itemRole = item.text("role")!!,
            itemKind = item.text("kind")!!,
            itemHasImages = item.flag("has_images"),
            itemImageOnly = item.flag("image_only"),
            itemQueued = item.flag("queued"),
            itemWake = item.flag("wake"),
            itemFrom = item.text("from").orEmpty(),
            itemInjected = item.flag("injected"),
            itemSourceKind = item.text("source_kind").orEmpty(),
            itemBeforeCompact = item.flag("before_compact"),
            itemRetiredSegment = item.flag("retired_segment"),
            itemWithdrawn = item.flag("withdrawn"),
        ))
        return buildJsonObject {
            put("show_edit_action", got.showEditAction)
            put("action_label", got.actionLabel.wire)
            put("can_edit_in_place", got.canEditInPlace)
            put("can_rewind", got.canRewind)
            put("can_rewind_code", got.canRewindCode)
            put("block_reason", got.blockReason?.wire)
            put("confirm_notice", got.confirmNotice?.wire)
        }
    }

    private fun kotlinView(input: JsonObject): JsonObject {
        val got = BranchView.resolve(
            activeItems = JsonCodec.decodeFromJsonElement(input.getValue("active_items")),
            activeFeed = JsonCodec.decodeFromJsonElement(input.getValue("active_feed")),
            tailBranches = JsonCodec.decodeFromJsonElement(input.getValue("tail_branches")),
            branchPayloads = JsonCodec.decodeFromJsonElement(input.getValue("branch_payloads")),
            selectedBranch = input.getValue("selected_branch").takeUnless { it == JsonNull }?.jsonObject?.let {
                SelectedBranch(it.text("group_id")!!, it.text("branch_id")!!)
            },
        )
        return buildJsonObject {
            put("viewing_history", got.viewingHistory)
            put("composer_read_only", got.composerReadOnly)
            put("visible_item_ids", Json.encodeToJsonElement(got.visibleItems.map { it.id }))
            put("visible_feed_ids", Json.encodeToJsonElement(got.visibleFeed.map { it.id }))
            put("banner", got.banner?.let { banner -> buildJsonObject {
                put("version_index", banner.versionIndex)
                put("total", banner.total)
                put("return_version_index", banner.returnVersionIndex)
            } } ?: JsonNull)
            put("switchers", JsonObject(got.switchers.mapValues { (_, pill) -> buildJsonObject {
                put("group_id", pill.groupId)
                put("current_index", pill.currentIndex)
                put("total", pill.total)
                put("can_prev", pill.canPrev)
                put("can_next", pill.canNext)
            } }))
            put("tail_disclosure", got.tailDisclosure?.let { tail -> buildJsonObject {
                put("count", tail.count)
                put("branch_ids", Json.encodeToJsonElement(tail.branchIds))
            } } ?: JsonNull)
        }
    }

    @Test fun failuresReturnANonNullEmptyStringUnderCheckJni() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val bridge = NativeBridge::class.java.getDeclaredMethod("projectRewindEdit", String::class.java)
        val valid = """{"operation":"branch_view","input":{"active_items":[{"id":"🌱"}],"active_feed":[],"tail_branches":[],"branch_payloads":{},"selected_branch":null}}"""
        for (bad in listOf(
            null, "", "[", "[]", "null", "{}", "$valid{}", valid.replace("🌱", "\uD800"),
            valid.replace("branch_view", "unknown"), valid.replace("branch_view", "rewind_points"),
            valid.replace("\"operation\"", "\"expected\":{},\"operation\""),
        )) assertEquals("", bridge.invoke(null, bad))
        val result = Json.parseToJsonElement(NativeBridge.projectRewindEdit(valid)).jsonObject
        assertEquals(JsonPrimitive("🌱"), result.getValue("visible_item_ids").jsonArray.single())
    }
}
