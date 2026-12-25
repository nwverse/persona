package persona.core.domain.answer

import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.domain.engines.Engines

/** App ids whose name is safe to substitute into "answer in <app>" copy; unknown ids fall back to generic computer copy. */
private val KnownAnswerInApps = setOf("orca")

private val BlankParagraphSplit = Regex("\\n{2,}")

/**
 * Display name of the app that alone accepts this card's answer (e.g. `"Orca"` for `answer_in: "orca"`),
 * or null when the card is answered in the agent's own terminal or names an unrecognized app (#41220).
 */
val Interaction.answerInDisplayName: String?
    get() = answerInApp?.takeIf { it in KnownAnswerInApps }?.let(Engines::displayName)

/** One question block ready for read-only rendering (structured or parsed from orcahost's flattened multi-question text). */
data class ReadOnlyQuestion(
    val header: String? = null,
    val question: String,
    val body: String? = null,
    val bodyFormat: String? = null,
    val multiSelect: Boolean = false,
    val options: List<QuestionOption> = emptyList(),
)

/**
 * Splits either structured multi-question payloads or orcahost's flattened multi-question text
 * (`"1. Q\n• Choice — desc\n\n2. Q2\n• Choice"`) into individual question blocks (#41220).
 */
fun parseReadOnlyQuestions(questions: List<Question>?): List<ReadOnlyQuestion> {
    val list = questions.orEmpty()
    if (list.isEmpty()) return emptyList()
    if (list.size > 1) return list.map(::toReadOnlyQuestion)
    val only = list.single()
    if (only.options.isEmpty() && '\n' in only.question) {
        val blocks = only.question.split(BlankParagraphSplit).map(String::trim).filter(String::isNotEmpty)
        val parsed = blocks.map { block ->
            val lines = block.lines().map(String::trim).filter(String::isNotEmpty)
            val options = mutableListOf<QuestionOption>()
            val promptLines = mutableListOf<String>()
            for (line in lines) {
                if (line.startsWith("• ")) {
                    val rest = line.removePrefix("• ")
                    val sep = rest.indexOf(" — ")
                    options += if (sep >= 0) {
                        QuestionOption(
                            label = rest.substring(0, sep),
                            description = rest.substring(sep + 3).takeIf(String::isNotBlank),
                        )
                    } else {
                        QuestionOption(label = rest)
                    }
                } else {
                    promptLines += line
                }
            }
            ReadOnlyQuestion(
                header = if (blocks.size == 1) only.header else null,
                question = promptLines.joinToString("\n"),
                body = if (blocks.size == 1) only.body else null,
                bodyFormat = if (blocks.size == 1) only.bodyFormat else null,
                multiSelect = only.multiSelect,
                options = options,
            )
        }.filter { it.question.isNotBlank() || it.options.isNotEmpty() }
        if (parsed.size > 1 || parsed.any { it.options.isNotEmpty() }) return parsed
    }
    return listOf(toReadOnlyQuestion(only))
}

/** First question prompt on a single block, cleanly avoiding bullet soup on flattened multi-question cards. */
fun firstQuestionPrompt(questions: List<Question>?): String? =
    parseReadOnlyQuestions(questions).firstOrNull()?.question?.trim()?.takeIf(String::isNotEmpty)

private fun toReadOnlyQuestion(q: Question) = ReadOnlyQuestion(
    header = q.header,
    question = q.question,
    body = q.body,
    bodyFormat = q.bodyFormat,
    multiSelect = q.multiSelect,
    options = q.options,
)
