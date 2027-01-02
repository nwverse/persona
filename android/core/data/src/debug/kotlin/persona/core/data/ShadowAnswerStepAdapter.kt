package persona.core.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.Resolution
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerResult
import persona.core.domain.answer.ApprovalAction
import persona.core.domain.answer.ApprovalPolicy
import persona.core.rustcore.RustCoreProjections

/** Only the form transition, never an approval, a transport attempt or a delivery receipt. */
internal class ShadowAnswerStepAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::answer,
) {
    fun observe(card: Interaction, action: AnswerAction, draft: AnswerDraft, context: AnswerContext, local: AnswerResult) =
        worker.submit(ProjectionKind.Answer, { card.questions.orEmpty().size }) {
            val questions = card.questions.orEmpty()
            val current = questions.getOrNull(draft.page) ?: return@submit ProjectionRule.Unsupported
            if (action !in listOf(AnswerAction.PickOption, AnswerAction.Advance, AnswerAction.Submit) ||
                !ordinary(card) || context != AnswerContext(sending = context.sending) ||
                !draft.formOnly() || !local.draft.formOnly() ||
                local.resolution?.let { it.answers == null || it != Resolution(answers = it.answers) } == true ||
                !valid(questions, draft)) return@submit ProjectionRule.Unsupported
            val pick = action == AnswerAction.PickOption
            if (pick && draft.optionIndex !in current.options.indices) return@submit ProjectionRule.Unsupported
            // A different AvailableAction (e.g. a notification's capped choices) is not this contract.
            val offer = ApprovalPolicy.actions(context.entry, card.kind, context.locked).singleOrNull { it.id == ApprovalAction.Answer }
            if (offer?.availableNow != true || offer.requirements.isNotEmpty() || offer.maxOptions != null) {
                return@submit ProjectionRule.Unsupported
            }
            val input = buildJsonObject {
                put("interaction", buildJsonObject {
                    put("kind", card.kind)
                    put("questions", JsonArray(questions.map { q -> buildJsonObject {
                        put("question", q.question)
                        put("multi_select", q.multiSelect)
                        put("options", JsonArray(q.options.map { buildJsonObject { put("label", it.label) } }))
                    } }))
                })
                put("operation", buildJsonObject {
                    put("action", action.wire)
                    put("page", draft.page)
                    put("picks", Json.encodeToJsonElement(draft.picks))
                    put("other", Json.encodeToJsonElement(draft.other))
                    put("sending", context.sending)
                    if (pick) put("option_index", draft.optionIndex)
                })
            }
            projectSnapshot(input, project, strict = true) { reply ->
                val transition = reply.jsonObject
                check(transition.keys == setOf("allowed", "page", "picks", "other", "resolution"))
                val clears = pick && !current.multiSelect && !context.sending
                // iOS retains an empty entry only for the single pick it just cleared. Android
                // removes that key to close the editor. Other empty entries are still significant.
                val other = if (clears) local.draft.other + (current.question to "") else local.draft.other
                val resolution = local.resolution?.let { Json.encodeToJsonElement(it) } ?: JsonNull
                when {
                    transition["allowed"] != JsonPrimitive(local.allowed) -> ProjectionRule.AnswerGate
                    transition["page"] != JsonPrimitive(local.draft.page) ||
                        (local.nextPage != null && local.nextPage != local.draft.page) -> ProjectionRule.AnswerPage
                    !samePicks(transition.getValue("picks").jsonObject, local.draft) -> ProjectionRule.AnswerPicks
                    (clears && current.question in local.draft.other) ||
                        transition["other"] != Json.encodeToJsonElement(other) -> ProjectionRule.AnswerOther
                    transition["resolution"] != resolution -> ProjectionRule.AnswerResolution
                    else -> ProjectionRule.Match
                }
            }
        }

    // Keep routing and display metadata out of JNI. A new action, delivery or permission field
    // defaults to unsupported, including transient outward state that a JSON round trip would lose.
    private fun ordinary(c: Interaction) = c.kind == "question" &&
        c.toolName in listOf(null, "AskUserQuestion", "ask_user", "request_user_input", "request_user_input_async") &&
        c == Interaction(c.id, c.machineId, c.sessionId, c.sessionTitle, taskTitle = c.taskTitle, cwd = c.cwd,
            kind = c.kind, expiresAt = c.expiresAt, toolUseId = c.toolUseId, createdAt = c.createdAt,
            toolName = c.toolName, questions = c.questions, agent = c.agent, agentLabelHint = c.agentLabelHint,
            manager = c.manager, toolTitle = c.toolTitle, toolNameTitle = c.toolNameTitle)

    private fun AnswerDraft.formOnly() = this == AnswerDraft(page = page, picks = picks, other = other, optionIndex = optionIndex)

    private fun valid(questions: List<Question>, draft: AnswerDraft): Boolean {
        if (questions.size > 64 || draft.picks.size > questions.size || draft.other.size > questions.size) return false
        val names = HashSet<String>()
        var budget = 131072
        for (q in questions) {
            budget -= q.question.length
            if (budget < 0 || q.question.length !in 1..8192 || !names.add(q.question) || q.options.size > 64 ||
                q.body != null || q.bodyFormat != null) return false
            val labels = HashSet<String>()
            for (option in q.options) {
                budget -= option.label.length
                if (budget < 0 || option.action != null || option.preview != null || option.label.length !in 1..4096 ||
                    !labels.add(option.label)) return false
            }
            val picks = draft.picks[q.question].orEmpty()
            if (picks.size > labels.size || (!q.multiSelect && picks.size > 1) || !labels.containsAll(picks)) return false
        }
        // Apple trims U+0085 and U+200B; Kotlin alone trims the four file/group separators.
        return names.containsAll(draft.picks.keys) && names.containsAll(draft.other.keys) && draft.other.values.none { text ->
            text.length > 16384 || text.any { it == '\u0085' || it == '\u200B' || it in '\u001C'..'\u001F' }
        }
    }

    private fun samePicks(actual: JsonObject, draft: AnswerDraft): Boolean = actual.keys == draft.picks.keys &&
        draft.picks.all { (name, picks) ->
            val labels = actual.getValue(name).jsonArray
            labels.size == picks.size && labels.map { it.strictText() }.toSet() == picks
        }
}
