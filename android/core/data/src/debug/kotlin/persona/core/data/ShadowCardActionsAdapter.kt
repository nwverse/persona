package persona.core.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.put
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.PendingCard
import persona.core.contracts.generated.PendingCardAction
import persona.core.contracts.generated.PendingCardActionKey
import persona.core.contracts.generated.PendingCardClass
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.isInOrcaOnly
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.ApprovalAction
import persona.core.domain.answer.ApprovalPolicy
import persona.core.domain.tasks.directionAskTarget
import persona.core.rustcore.RustCoreProjections

/** Secondary offers only. Never build a resolution, run an answer handler or pass a draft to JNI. */
internal class ShadowCardActionsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::cardActions,
) {
    fun interaction(card: Interaction, localDiscard: Boolean) = worker.submit(ProjectionKind.CardActions, 1) {
        // No shared action set for a local lock, redacted mirror, module card, terminal without an app,
        // or a client-specific form. Old screen headings can describe a command without a structured command.
        val dialog = card.dialog
        if (card.answerLocked || card.isDisplayMirror || card.isInOrcaOnly || card.isSessionReview ||
            card.isTerminalOnly && card.answerInApp == null || card.kind !in setOf("question", "permission", "plan", "screen") ||
            card.kind == "question" && (card.toolName == "persona_tool_loop" || card.toolName == "ask_user" && !card.noHandBack ||
                !card.isTerminalOnly && card.questions.isNullOrEmpty()) ||
            card.kind == "screen" && (dialog == null || dialog.command.isNullOrBlank() &&
                (!dialog.command.isNullOrEmpty() || !dialog.detail.isNullOrEmpty()))) return@submit ProjectionRule.Unsupported

        val type = when {
            card.kind == "question" || card.isCommandInput -> PendingCardClass.Answer
            card.kind == "screen" && dialog?.command.isNullOrBlank() -> PendingCardClass.Answer
            else -> PendingCardClass.Approve
        }
        val actions = buildList {
            if (!card.isSupervisorHeld && !card.isTerminalOnly && !card.isSecretRun && !card.isSecretHandoff) {
                if (card.kind == "question" && !localDiscard) add(PendingCardAction(PendingCardActionKey.Skip))
                if (!card.noHandBack && ApprovalPolicy.actions(AnswerEntry.Conversation, card.kind, false)
                        .any { it.id == ApprovalAction.Dismiss }) add(PendingCardAction(PendingCardActionKey.HandBack))
                if (card.kind == "question") add(PendingCardAction(PendingCardActionKey.WriteOther))
            }
        }
        val expected = PendingCard(type, actions.ifEmpty { null }, card.requiresReview.takeIf { it })
        val facts = Interaction(id = "local", kind = card.kind,
            toolName = card.toolName?.takeIf { it in sharedTools }, canCancel = card.canCancel,
            noHandBack = card.noHandBack, delegating = card.delegating, requiresReview = card.requiresReview,
            terminalOnly = card.terminalOnly, answerIn = card.answerInApp?.let { "app" },
            dialog = dialog?.command?.takeIf { it.isNotEmpty() }?.let { ScreenDialog(command = "present") })
        compare(buildJsonObject { put("shape", "interaction"); put("interaction", JsonCodec.encodeToJsonElement(facts)) }, expected)
    }

    // One queue entry per published task list, not one per recomposed menu. A missing declared card is
    // not evidence of zero actions. TodoAsk does not preserve the original expired question form.
    fun decisions(todos: List<Todo>, leaders: Set<String>, manager: String?) =
        worker.submit(ProjectionKind.DecisionCards, todos.size + leaders.size) {
            val asks = todos.filter { it.ask != null }
            if (asks.isEmpty() || asks.size > 16 || leaders.any { it.length > 512 } ||
                asks.any { it.manager.orEmpty() != manager.orEmpty() || !comparable(it) }) return@submit ProjectionRule.Unsupported
            for (todo in asks) {
                val ask = checkNotNull(todo.ask)
                val expected = checkNotNull(ask.card)
                val input = buildJsonObject {
                    put("shape", "decision")
                    put("expired", false)
                    put("direction_leaders", JsonCodec.encodeToJsonElement(leaders))
                    put("facts", facts(todo, ask))
                }
                val rule = compare(input, expected)
                if (rule != ProjectionRule.Match) return@submit rule
            }
            ProjectionRule.Match
        }

    private fun comparable(todo: Todo): Boolean {
        val ask = todo.ask ?: return false
        val card = ask.card ?: return false
        if (ask.askConversation != null || todo.id.startsWith("todo_ask_") || ask.options.orEmpty().size > 128 ||
            ask.hasExecutionOffer || card.cardClass is PendingCardClass.Unknown || card.actions.orEmpty().size > 16 ||
            card.actions.orEmpty().any { it.key is PendingCardActionKey.Unknown }) return false
        val direction = card.actions.orEmpty().filter { it.key == PendingCardActionKey.AskInDirection }
        return direction.isEmpty() || direction.size == 1 && !direction.single().target.isNullOrBlank() &&
            direction.single().target == ask.directionAskTarget()
    }

    private fun facts(todo: Todo, ask: TodoAsk) = buildJsonObject {
        put("ask", JsonCodec.encodeToJsonElement(TodoAsk(outcome = ask.outcome, delivery = ask.delivery,
            verdict = if (ask.verdict.isEmpty()) "" else "present",
            options = ask.options?.map { TodoDecisionOption(label = if (it.label.isBlank()) "" else "present") })))
        put("done_at", todo.doneAt)
        put("direction_id", todo.directionId)
        put("origin", todo.origin)
        todo.decisionReview?.let { review -> put("decision_review", buildJsonObject {
            put("review_at", review.reviewAt)
            if (!review.dismissalId.isNullOrEmpty()) put("dismissal_id", "present")
        }) }
        todo.supervision?.let { supervision -> put("supervision", buildJsonObject {
            put("supervisor", supervision.supervisor)
            put("state", supervision.state)
            supervision.reviews.lastOrNull()?.let { review ->
                put("reviews", JsonArray(listOf(buildJsonObject { put("at", review.at) })))
            }
        }) }
    }

    private fun compare(input: JsonObject, expected: PendingCard) = projectSnapshot(input, project) { output ->
        // Compare the generated encoding as well as the typed fields: no unknown key or coerced null can match.
        val actual = Json.decodeFromJsonElement<PendingCard>(output)
        when {
            actual.cardClass != expected.cardClass -> ProjectionRule.CardClass
            actual.requiresReview != expected.requiresReview -> ProjectionRule.CardReview
            output != JsonCodec.encodeToJsonElement(expected) -> ProjectionRule.CardActions
            else -> ProjectionRule.Match
        }
    }

    private val sharedTools = setOf("ask_user", "command_input", "secret_run", "secret_handoff")
}
