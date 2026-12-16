package persona.core.domain.tasks

import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.PendingCardActionKey

/**
 * The destination conversation id of the hub-declared `ask_in_direction` action on a decision card, or null when the
 * card does not offer it with a concrete leader conversation. The hub resolves current direction ownership
 * server-first; clients only follow the declared target.
 */
fun TodoAsk.directionAskTarget(): String? =
    card?.actions?.firstOrNull { it.key == PendingCardActionKey.AskInDirection }
        ?.target?.trim()?.takeIf { it.isNotEmpty() }

/**
 * The decision context quoted into a discussion composer, matching the web `decisionDiscussionText`: the question,
 * each option with its consequence, the recommendation and the standing instruction to keep the decision open.
 * `discussionContext` and `recommendedLabel` are supplied by the caller so the text stays localized and the domain
 * layer needs no Android resources.
 */
fun TodoAsk.discussionQuoteText(
    recommendedLabel: String,
    discussionContext: String,
): String {
    val options = decisionOptions
    val lines = mutableListOf(asked, "")
    options.forEach { option ->
        val leads = option.leadsTo?.takeIf { it.isNotBlank() }
        lines += if (leads != null) "- ${option.label}: $leads" else "- ${option.label}"
    }
    val recommended = recommend?.takeIf { it.isNotBlank() } ?: options.firstOrNull()?.label.orEmpty()
    lines += ""
    lines += recommendedLabel.format(recommended)
    lines += ""
    lines += discussionContext
    return lines.joinToString("\n")
}

/** The task-reference first line the apps recognize (web `taskQuoteLine`, i18n-ignore: message data). */
fun taskQuoteFirstLine(title: String, todoId: String): String =
    "任务「${title.replace(Regex("[\r\n]+"), " ")}」（todo id: $todoId）" // i18n-ignore: the task quote protocol line
