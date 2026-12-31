package persona.core.rustcore

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Test
import persona.core.domain.FixtureReader

/** Real host JNI, using the canonical Agents expectations, never the frozen Android replacements. */
class NeedsYouBindingFixtureTest {
    private val cases = FixtureReader.read("needs-you").map { it.value }

    @Test fun everyCanonicalRowAndCountThroughJni() {
        val names = listOf(
            "cards_of_one_session_are_one_row",
            "a_session_waiting_in_its_terminal_is_a_row",
            "rows_go_oldest_first",
            "a_card_with_no_session_is_its_own_row",
            "a_card_makes_its_session_wait_whatever_its_state",
            "persona_conversations_are_not_agents",
            "muted_and_quiet_agents_are_rows_but_not_on_the_badge",
            "other_states_do_not_need_the_user",
            "a_childs_card_counts_under_its_parent",
            "a_side_counts_under_its_parent",
            "a_quiet_tasks_card_is_a_row_but_not_on_the_badge",
            "a_directory_hidden_card_counts_nowhere",
            "a_held_card_is_listed_but_counts_nowhere",
            "a_handed_card_beside_a_held_one_counts",
            "a_routed_terminal_question_is_held",
            "a_supervisor_held_card_beside_an_open_one_leaves_the_row",
            "an_elicitation_makes_its_session_wait",
            "waiting_bot_home_chat_counts_beside_ordinary_agents",
        )
        assertEquals("exact ordered manifest", names, cases.map { it.getValue("name").jsonPrimitive.content })
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val expected = case.getValue("expected").jsonObject
            // The additional nonzero subset is pinned by spec/fixtures/counts/view_samples.json.
            val complete = if (name == "waiting_bot_home_chat_counts_beside_ordinary_agents") {
                JsonObject(expected + ("bot_homes" to JsonPrimitive(1)))
            } else expected
            val actual = NativeBridge.projectNeedsYou(case.getValue("input").toString())
            assertEquals(name, complete, Json.parseToJsonElement(actual))
        }
        println("JNI Needs You host replay: ${cases.size} complete results")
    }

    @Test fun mixedOffsetsOrderRowsByInstantThroughJni() {
        val case = cases.single { it.getValue("name").jsonPrimitive.content == "rows_go_oldest_first" }
        // The last card is one nanosecond after the dialog despite its earlier local date.
        var input = case.getValue("input").toString()
        for ((original, replacement) in mapOf(
            "2026-11-10T08:00:00Z" to "2024-03-01T00:00:00.123Z",
            "2026-11-10T08:05:00Z" to "2024-03-01T08:00:00.123456+08:00",
            "2026-11-10T08:10:00Z" to "2024-02-29T18:30:00.123456001-05:30",
        )) {
            check(original in input) { "Missing fixture timestamp: $original" }
            input = input.replace(original, replacement)
        }
        assertEquals(case.getValue("expected"), Json.parseToJsonElement(NativeBridge.projectNeedsYou(input)))
        assertEquals("", NativeBridge.projectNeedsYou(input.replace("+08:00", "+24:00")))
        assertEquals("", NativeBridge.projectNeedsYou(input.replace("-05:30", "-05:60")))
    }

    @Test fun malformedSnapshotAndWrongHeaderAreRejected() {
        val case = cases.single { it.getValue("name").jsonPrimitive.content == "a_held_card_is_listed_but_counts_nowhere" }
        val actual = Json.parseToJsonElement(NativeBridge.projectNeedsYou(case.getValue("input").toString()))
        val expected = case.getValue("expected").jsonObject
        assertEquals(expected, actual)
        assertNotEquals(JsonObject(expected + ("header" to JsonPrimitive(1))), actual)
        for (bad in listOf(
            "not JSON", "{}", "[]",
            """{"sessions":[],"interactions":[],"quiet":[]}""",
            """{"sessions":[],"interactions":[{}],"mutes":{"sessions":[],"spaces":[],"allowed":[]},"quiet":[]}""",
            case.getValue("input").toString().replace("ix-delegating", ""),
        )) {
            assertEquals("malformed input: $bad", "", NativeBridge.projectNeedsYou(bad))
        }
    }
}
