package persona.core.data

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.domain.translate.ReplyLanguage
import persona.core.rustcore.RustCoreProjections

/** Compare the hub's language hint and the actual local offer, not the footer's active-translation override. */
internal class ShadowReplyLanguageAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::replyLanguage,
) {
    private val locales = setOf("zh-Hans", "en", "ja")

    fun observe(text: String, fullSize: Int, hint: String?, locale: String, offered: Boolean) =
        worker.submit(ProjectionKind.ReplyLanguage, 1) {
            if (fullSize < 0 || text.length > 65_536 || (hint?.length ?: 0) > 128 || locale.length > 128) {
                return@submit ProjectionRule.Unsupported
            }
            val source = ReplyLanguage.family(hint)
            val target = when (val family = ReplyLanguage.family(locale)) {
                "zh" -> "zh-Hans"
                "en", "ja" -> family
                else -> return@submit ProjectionRule.Unsupported
            }
            if (source !in setOf("", "en", "ja", "zh")) return@submit ProjectionRule.Unsupported
            val request = buildJsonObject { put("text", text); put("full_size", fullSize) }
            projectSnapshot(request, project, strict = true) { reply ->
                val result = reply.jsonObject
                check(result.keys == setOf("lang", "offer"))
                val lang = result.getValue("lang")
                val actual = if (lang === JsonNull) "" else lang.strictText().also { check(it in setOf("en", "ja", "zh")) }
                val offers = result.getValue("offer").jsonObject
                check(offers.keys == locales && offers.values.all { it == JsonPrimitive(true) || it == JsonPrimitive(false) })
                when {
                    // Absence can mean an older peer. Never infer a language for the product from a replay.
                    source.isEmpty() && actual.isNotEmpty() -> ProjectionRule.ReplyHintAbsent
                    source != actual -> ProjectionRule.ReplyFamily
                    offers[target] != JsonPrimitive(offered) || locales.any {
                        offers[it] != JsonPrimitive(ReplyLanguage.offersTranslation(hint, it))
                    } -> ProjectionRule.TranslationOffer
                    else -> ProjectionRule.Match
                }
            }
        }
}
