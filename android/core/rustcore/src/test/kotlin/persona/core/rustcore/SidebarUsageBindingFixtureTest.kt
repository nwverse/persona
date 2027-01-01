package persona.core.rustcore

import java.io.File
import java.time.Instant
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.NavigationWire
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.UsageAccount
import persona.core.domain.navigation.arrangeSidebarSections
import persona.core.domain.usage.liveAccounts

class SidebarUsageBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/sidebar_usage_manifest.json")
    private fun strings(items: List<String>) = JsonArray(items.map(::JsonPrimitive))
    private fun call(project: (String) -> String, input: JsonElement): JsonElement {
        val raw = project(input.toString())
        assertTrue("JNI rejected $input", raw.isNotEmpty())
        return Json.parseToJsonElement(raw)
    }

    @Test fun allSidebarSectionsMatchFixturesAndTheKotlinReader() {
        val doc = read("spec/fixtures/navigation/sidebar-default-hidden.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        assertEquals(JsonPrimitive("navigation_sidebar_visibility_v2"), doc.getValue("capability"))
        val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = manifest.getValue("navigation").jsonArray
        val sections = manifest.getValue("sections").jsonArray
        assertEquals(5, names.size)
        assertEquals(5, names.distinct().size)
        assertEquals(5, sections.size)
        assertEquals(names, cases.map { it.getValue("name") })
        for ((index, row) in cases.withIndex()) {
            val input = row.getValue("input").jsonObject
            val expected = JsonObject(row.getValue("expected").jsonObject + ("sections" to sections[index]))
            val actual = call(NativeBridge::projectNavigation, input).jsonObject
            assertEquals(names[index].toString(), expected, actual)
            val prefs = NavigationWire.decode(input.getValue("record").toString())
            val arranged = arrangeSidebarSections(
                pages = input.getValue("catalog").jsonArray.map { it.jsonObject },
                prefs = prefs.pages ?: SidebarPrefs.Empty,
                keyOf = { it.getValue("k").jsonPrimitive.content },
                groupOf = { page -> page["group"]?.jsonObject?.let {
                    SidebarPageGroup(it.getValue("id").jsonPrimitive.content, it["title"]?.jsonPrimitive?.content)
                } },
                sidebarOmitted = prefs.sidebarOmitted.orEmpty(),
                sidebarEnabled = prefs.sidebarEnabled.orEmpty(),
            )
            val groups = arranged.sections.map { section ->
                buildJsonObject {
                    put("id", section.id)
                    section.title?.let { put("title", it) }
                    put("pages", JsonArray(section.pages.map { it.getValue("k") }))
                }
            }
            assertEquals(JsonArray(groups), actual.getValue("sections"))
            assertEquals(JsonArray(arranged.more.map { it.getValue("k") }), actual.getValue("more"))
        }
    }

    @Test fun bothAliasSpellingsPreserveForeignFieldsAndCanonicalAssignments() {
        val fixture = read("spec/fixtures/navigation/sidebar-page-aliases.json")
        assertEquals(manifest.getValue("aliases"), strings(fixture.keys.toList()))
        val web = fixture.getValue("web").jsonObject
        val old = JsonObject(web + fixture.getValue("harmonyAliases").jsonObject)
        val mixed = JsonObject(web + mapOf(
            "order" to JsonArray(web.getValue("order").jsonArray + strings(listOf("knowledge", "schedules"))),
            "assign" to JsonObject(web.getValue("assign").jsonObject + ("knowledge" to JsonPrimitive(""))),
        ))
        for (pages in listOf(web, old, mixed)) {
            val actual = call(NativeBridge::projectNavigation, buildJsonObject { put("pages", pages) })
            assertEquals(web, actual)
            assertEquals(Json.parseToJsonElement(SidebarPrefs.encode(SidebarPrefs.parse(pages.toString()))), actual)
        }
    }

    @Test fun emptyGroupIdsCannotAutoPlaceAnExtensionAndDuplicateKeysFail() {
        val pages = listOf("p:x/a", "p:x/b", "p:x/c", "p:x/d")
        val groups = listOf(SidebarPageGroup("", "Pages")) + List(3) { SidebarPageGroup("notes", "Notes") }
        val arranged = arrangeSidebarSections(
            pages = pages, prefs = SidebarPrefs.Empty, keyOf = { it }, groupOf = { groups[pages.indexOf(it)] },
            sidebarEnabled = pages,
        )
        val input = buildJsonObject {
            put("catalog", JsonArray(pages.mapIndexed { i, key -> buildJsonObject {
                put("k", key)
                put("group", buildJsonObject { put("id", groups[i].id); put("title", groups[i].title) })
            } }))
            put("record", buildJsonObject { put("sidebar_enabled", strings(pages)) })
        }
        val result = call(NativeBridge::projectNavigation, input).jsonObject
        assertEquals(strings(arranged.sections.flatMap { it.pages }), result.getValue("shown"))
        assertEquals(strings(arranged.more), result.getValue("more"))
        assertEquals("", NativeBridge.projectNavigation("""{"pages":{"assign":{"kb":"a","kb":"b"}}}"""))
        assertEquals("", NativeBridge.projectNavigation("""{"pages":{"future":1,"future":2}}"""))
    }

    @Test fun accountIdentityAndLiveWindowIndicesMatchKotlin() {
        val doc = read("spec/fixtures/usage-windows/visibility.json")
        val rows = manifest.getValue("usage_windows").jsonArray
        val accounts = doc.getValue("accounts").jsonArray
        val raw = JsonCodec.decodeFromJsonElement<List<UsageAccount>>(accounts)
        val now = Instant.parse(doc.getValue("now").jsonPrimitive.content)
        assertEquals(4, rows.size)
        assertEquals(rows.map { it.jsonObject.getValue("id") }, accounts.map { it.jsonObject.getValue("id") })
        for (at in listOf(now.minusMillis(1), now, now.plusSeconds(29 * 60))) {
            val actual = call(NativeBridge::projectUsageWindows, buildJsonObject {
                put("now", at.toString()); put("accounts", accounts)
            }).jsonObject
            val kotlin = liveAccounts(raw, at)
            assertEquals(strings(kotlin.map { it.id }), actual.getValue("visible"))
            val decisions = actual.getValue("rows").jsonArray
            assertEquals(accounts.size, decisions.size)
            val used = decisions.flatMapIndexed { index, row ->
                val decision = row.jsonObject
                val one = call(NativeBridge::projectUsageWindows, buildJsonObject {
                    put("now", at.toString()); put("account", accounts[index])
                })
                assertEquals(one, decision.getValue("stale"))
                decision.getValue("windows").jsonArray.map { raw[index].windows[it.jsonPrimitive.content.toInt()].usedPercent }
            }
            assertEquals(kotlin.flatMap { a -> a.windows.map { it.usedPercent } }, used)
            if (at == now) {
                assertEquals(buildJsonObject { put("visible", doc.getValue("visible")); put("rows", rows) }, actual)
                assertEquals(listOf(100.0, 0.0), used)
            }
        }
    }

    @Test fun everyProductNameIndividuallyAndInOrder() {
        val doc = read("spec/fixtures/agent-names/names.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val names = doc.getValue("names").jsonObject
        assertEquals(10, names.size)
        assertEquals(manifest.getValue("agent_names"), strings(names.keys.toList()))
        for (reader in listOf("session", "apple_usage", "android_usage")) {
            for ((kind, value) in names) {
                assertEquals(value, call(NativeBridge::projectAgentNames, buildJsonObject {
                    put("reader", reader); put("kind", kind)
                }))
            }
            assertEquals(JsonArray(names.values.toList()), call(NativeBridge::projectAgentNames, buildJsonObject {
                put("reader", reader); put("kinds", manifest.getValue("agent_names"))
            }))
        }
        val kinds = strings(listOf("", " Codex ", " PI ", " My-Runtime ", "trae-cli", "🚀", "🚀"))
        val session = strings(listOf("Claude Code", "Codex", "pi", "My-Runtime", "TRAE CLI", "🚀", "🚀"))
        val usage = JsonArray(listOf(JsonNull) + strings(listOf(" Codex ", " PI ", " My-Runtime ", "TRAE CLI", "🚀", "🚀")))
        assertEquals(session, call(NativeBridge::projectAgentNames, buildJsonObject { put("kinds", kinds) }))
        assertEquals(usage, call(NativeBridge::projectAgentNames, buildJsonObject {
            put("kinds", kinds); put("reader", "android_usage")
        }))
    }

    @Test fun failureIsANonNullEmptyStringEvenForNullJniInput() {
        for ((name, project, bad) in listOf(
            Triple("projectNavigation", NativeBridge::projectNavigation, """{"pages":{},"pages":{}}"""),
            Triple("projectUsageWindows", NativeBridge::projectUsageWindows, """{"now":"bad","accounts":[]}"""),
            Triple("projectAgentNames", NativeBridge::projectAgentNames, """{"kind":"x","kinds":[]}"""),
        )) {
            for (input in listOf("", "not JSON", "null", "[]", "{}", bad)) {
                val output = project(input)
                assertNotNull(name, output)
                assertEquals(name, "", output)
            }
            // Reflection bypasses Kotlin's non-null type without substituting a mock JNI bridge.
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            assertEquals(name, "", method.invoke(null, null as Any?))
        }
        assertEquals("false", NativeBridge.projectUsageWindows("""{"now":"2026-12-01T12:00:00Z","account":{}}"""))
        assertEquals("null", NativeBridge.projectAgentNames("""{"kind":"","reader":"android_usage"}"""))
        assertEquals("[]", NativeBridge.projectAgentNames("""{"kinds":[]}"""))
    }
}
