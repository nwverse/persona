package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

private object NativeTaskReviewReplay {
    init {
        System.load(checkNotNull(System.getProperty("persona.core.library")))
    }

    @JvmStatic external fun projectTaskRepositories(input: String?): String
    @JvmStatic external fun projectQuestionReview(input: String?): String
    @JvmStatic external fun projectRuntimePolicyRotation(input: String?): String
}

class TaskReviewBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())
    private val manifest = read("native/app-core/tests/task_review_manifest.json").jsonObject

    private fun JsonObject.fields(vararg keys: String) = JsonObject(keys.associateWith { getValue(it) })

    private fun cases(kind: String, rows: JsonElement, count: Int): List<JsonObject> {
        assertEquals(setOf("task_repositories", "question_review", "runtime_policy_rotation"), manifest.keys)
        val cases = rows.jsonArray.map { it.jsonObject }
        val names = cases.map { it.getValue("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(manifest.getValue(kind).jsonArray, names)
        return cases
    }

    private fun repository(op: String, input: JsonElement): JsonElement {
        val request = buildJsonObject {
            put("operation", JsonPrimitive(op))
            put("input", input)
        }
        return Json.parseToJsonElement(NativeTaskReviewReplay.projectTaskRepositories(request.toString()))
    }

    @Test fun repositoryLinks() {
        val rows = read("spec/fixtures/task-repositories/link-validation.json")
        for (row in cases("task_repositories", rows, 15)) {
            val input = row.fields("provider", "repository_url", "links")
            val expected = buildJsonObject {
                put("valid", row.getValue("valid"))
                if (row["valid"] == JsonPrimitive(true)) put("links", row.getValue("expected"))
                else put("error", row.getValue("error"))
            }
            assertEquals(row["name"].toString(), expected, repository("links", input))
            assertEquals(row["name"].toString(), expected, repository("draft", input))
        }
    }

    @Test fun preparationContract() {
        val doc = read("spec/fixtures/task-repositories/contract.json").jsonObject
        assertEquals(JsonPrimitive(1), doc["schema_version"])
        val aliases = doc.getValue("aliases").jsonObject
        for ((key, count) in mapOf("valid" to 4, "invalid" to 9)) {
            val values = aliases.getValue(key).jsonArray
            assertEquals(count, values.size)
            for (alias in values) {
                assertEquals(JsonPrimitive(key == "valid"), repository("alias", buildJsonObject { put("alias", alias) }))
            }
        }
        val refs = doc.getValue("refs").jsonArray
        assertEquals(5, refs.size)
        for (ref in refs) assertEquals(ref, repository("ref", ref))
        val entries = doc.getValue("catalog").jsonObject.getValue("repositories").jsonArray
        assertEquals(2, entries.size)
        for (entry in entries.map { it.jsonObject }) {
            val address = buildJsonObject {
                put("provider", entry.getValue("provider"))
                put("repository_url", entry.getValue("canonical_url"))
            }
            val identity = entry.fields("provider", "instance_url", "path", "canonical_url")
            for (op in listOf("identity", "draft_identity")) assertEquals(identity, repository(op, address))
        }
        fun path(layout: String, alias: String, count: Int, op: String = "layout") = repository(op, buildJsonObject {
            put("layout", JsonPrimitive(layout))
            put("alias", JsonPrimitive(alias))
            put("count", JsonPrimitive(count))
        })
        assertEquals(JsonPrimitive("."), path("root", "", 1))
        assertEquals(JsonNull, path("root", "", 2))
        assertEquals(JsonPrimitive("web"), path("container", "web", 1))
        assertEquals(JsonNull, path("container", "", 1))
        assertEquals(JsonNull, path("container", "web", 0))
        assertEquals(JsonPrimitive("web"), path("container", "web", 0, "draft_layout"))
        val selection = buildJsonObject {
            put("manager", JsonPrimitive("assistant"))
            put("todo_id", JsonPrimitive("todo_example"))
            for (key in listOf("catalog", "input", "selected", "snapshot_revision")) put(key, doc.getValue(key))
        }
        assertEquals(doc.fields("snapshot_digest", "canonical_snapshot_payload", "snapshot_revision"), repository("snapshot", selection))
    }

    @Test fun questionReview() {
        val doc = read("spec/fixtures/question-review/review.json").jsonObject
        assertEquals(JsonPrimitive(1), doc["schema_version"])
        for (row in cases("question_review", doc.getValue("cases"), 8)) {
            val raw = NativeTaskReviewReplay.projectQuestionReview(row.getValue("input").toString())
            assertEquals(row["name"].toString(), row.getValue("expected"), Json.parseToJsonElement(raw))
        }
    }

    @Test fun runtimePolicyRotation() {
        val doc = read("spec/fixtures/runtime-policy-rotation/cases.json").jsonObject
        for (row in cases("runtime_policy_rotation", doc.getValue("cases"), 9)) {
            val input = buildJsonObject {
                put("running", row.getValue("running"))
                put("sending", row.getValue("sending"))
                put("caps", buildJsonObject { put("supervision_policy_rotates", JsonPrimitive(true)) })
                put("assistant", JsonPrimitive(true))
                put("carries_policy", JsonPrimitive(true))
            }
            val raw = NativeTaskReviewReplay.projectRuntimePolicyRotation(input.toString())
            assertEquals(row["name"].toString(), row.fields("running_text", "sending_text", "rotates"), Json.parseToJsonElement(raw))
        }
    }

    @Test fun checkedCallsRefuseMalformedStringsAndRecover() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        fun check(call: (String?) -> String, raw: String) {
            val expected = call(raw)
            assertTrue(expected.isNotEmpty())
            val atLimit = raw + " ".repeat(512 * 1024 - raw.toByteArray().size)
            assertEquals(expected, call(atLimit))
            for (bad in listOf(null, "", "{", "null", "{}", "[]", "\uD800", "$raw{}", "$atLimit ")) assertEquals("", call(bad))
            assertEquals(expected, call(raw))
        }
        check(NativeTaskReviewReplay::projectTaskRepositories, """{"operation":"alias","input":{"alias":"🌿"}}""")
        check(NativeTaskReviewReplay::projectQuestionReview, """{"profile":"ios_current","interaction":{"id":"q","kind":"question","questions":[{"question":"🌿"}]},"operation":{"action":"submit"}}""")
        check(NativeTaskReviewReplay::projectRuntimePolicyRotation, """{"running":{"policy":"🌿","style":""},"sending":{"policy":"","style":""},"caps":{},"assistant":true,"carries_policy":true}""")
    }
}
