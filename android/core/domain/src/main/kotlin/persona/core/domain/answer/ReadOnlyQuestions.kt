package persona.core.domain.answer

import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.domain.engines.Engines

/** App ids whose name is safe to substitute into "answer in <app>" copy; unknown ids fall back to generic computer copy. */
private val KnownAnswerInApps = setOf("orca")

private const val OptionBulletPrefix = "• "
private const val OptionDescriptionSeparator = " — "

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
 * Returns the question blocks for [interaction]: structured multi-question arrays pass through unchanged,
 * and only a card answered elsewhere (`terminal_only` with `answer_in`) whose single question matches
 * orcahost's flattened multi-question form (`"1. Q\n• Choice — desc\n\n2. Q2\n• Choice"`) is split into
 * individual question blocks (#41220, #41762). Every other question keeps all of its text intact.
 */
fun parseReadOnlyQuestions(interaction: Interaction): List<ReadOnlyQuestion> {
    val list = interaction.questions.orEmpty()
    if (list.isEmpty()) return emptyList()
    if (list.size > 1) return list.map(::toReadOnlyQuestion)
    val only = list.single()
    if (interaction.answerInApp != null) {
        parseFlattenedOrcaQuestions(only)?.let { return it }
    }
    return listOf(toReadOnlyQuestion(only))
}

/**
 * First question prompt for [interaction]: returns the first question's prompt when [interaction] is a
 * card answered elsewhere with orcahost's flattened multi-question text, and keeps the full question text
 * intact for every other question (#41220, #41762).
 */
fun Interaction.firstQuestionPrompt(): String? =
    parseReadOnlyQuestions(this).firstOrNull()?.question?.trim()?.takeIf(String::isNotEmpty)

/**
 * Parses the exact format produced by `orcahost`'s `orcaToRead` (`answers.go`) when flattening >= 2 questions:
 * sequential `1. ...`, `2. ...`, ..., `n. ...` blocks joined by `"\n\n"`, each block containing prompt lines
 * followed by zero or more `"• <label>"` or `"• <label> — <description>"` choice lines.
 */
private fun parseFlattenedOrcaQuestions(only: Question): List<ReadOnlyQuestion>? {
    if (only.options.isNotEmpty() || !only.header.isNullOrBlank() || !only.body.isNullOrBlank() || only.multiSelect) {
        return null
    }
    val raw = only.question
    if ("\n\n" !in raw) return null
    val blocks = raw.split("\n\n")
    if (blocks.size < 2) return null
    val parsed = ArrayList<ReadOnlyQuestion>(blocks.size)
    for (index in blocks.indices) {
        val prefix = "${index + 1}. "
        val lines = blocks[index].split('\n')
        val first = lines.firstOrNull() ?: return null
        if (!first.startsWith(prefix)) return null
        val promptLines = mutableListOf(first)
        val options = mutableListOf<QuestionOption>()
        var seenOption = false
        for (i in 1 until lines.size) {
            val line = lines[i]
            if (line.startsWith(OptionBulletPrefix)) {
                seenOption = true
                val rest = line.removePrefix(OptionBulletPrefix)
                val sep = rest.indexOf(OptionDescriptionSeparator)
                val option = if (sep >= 0) {
                    val label = rest.substring(0, sep)
                    val description = rest.substring(sep + OptionDescriptionSeparator.length)
                    if (label.isBlank() || description.isBlank()) return null
                    QuestionOption(label = label, description = description)
                } else {
                    if (rest.isBlank()) return null
                    QuestionOption(label = rest)
                }
                options += option
            } else {
                if (seenOption) return null
                promptLines += line
            }
        }
        val prompt = promptLines.joinToString("\n")
        if (prompt.removePrefix(prefix).isBlank()) return null
        parsed += ReadOnlyQuestion(question = prompt, options = options)
    }
    return parsed
}

private fun toReadOnlyQuestion(q: Question) = ReadOnlyQuestion(
    header = q.header,
    question = q.question,
    body = q.body,
    bodyFormat = q.bodyFormat,
    multiSelect = q.multiSelect,
    options = q.options,
)
