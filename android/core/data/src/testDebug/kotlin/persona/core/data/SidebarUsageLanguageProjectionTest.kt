package persona.core.data

import java.io.File
import java.time.Instant
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.api.NavigationWire
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.UsageAccount
import persona.core.contracts.api.UsageWindow
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.contracts.api.isBuiltInSidebarPage
import persona.core.domain.navigation.isSidebarPageVisible
import persona.core.domain.navigation.sidebarDisplay
import persona.core.domain.translate.ReplyLanguage
import persona.core.domain.usage.liveAccounts
import persona.core.rustcore.RustCoreProjections

class SidebarUsageLanguageProjectionTest {
    @get:Rule val temporary = TemporaryFolder()
    private val now = Instant.parse("2026-12-01T12:00:00Z")
    private val account = UsageAccount("id-private", name = "name-private", accountLabel = "label-private",
        windows = listOf(UsageWindow("period-private"), UsageWindow(resetsAt = now.toString())))
    private val text = "This is the sample reply for a private test."

    private fun fixture(path: String) = Json.parseToJsonElement(
        File(System.getProperty("persona.repo.root"), path).readText()).jsonObject
    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content

    @Test fun repositoryRestoresOriginalAliasesAndKeepsLocalEditsAuthoritative() = runBlocking {
        val snapshots = ListSnapshotStore(temporary.newFolder())
        snapshots.write("sidebar-navigation", """{"sidebarEnabled":["knowledge","kb","schedules"],"sidebarOmitted":["devices"]}""")
        val wasEnabled = ProjectionAdapters.enabled
        val worker = ProjectionAdapters.worker
        try {
            ProjectionAdapters.enabled = true
            worker.awaitIdle()
            val count = worker.last?.compared ?: 0
            val repo = SidebarNavigationRepository(null, null, this, snapshots)
            repo.refresh()
            worker.awaitIdle()
            assertEquals(listOf("kb", "routines"), repo.state.value.sidebarEnabled)
            assertEquals(listOf("devices"), repo.state.value.sidebarOmitted)
            assertEquals(ProjectionRule.SidebarAlias, worker.last?.rule)
            assertEquals(count + 2, worker.last?.compared)
            assertTrue(repo.setEnabled("extension:example/notes", true))
            assertFalse(repo.setOmitted("token_usage", true))
            worker.awaitIdle()
            assertEquals(listOf("kb", "routines", "p:example/notes"), repo.state.value.sidebarEnabled)
            assertEquals(count + 4, worker.last?.compared)
            assertEquals(ProjectionRule.Match, worker.last?.rule)
        } finally { ProjectionAdapters.enabled = wasEnabled }
    }

    @Test fun actualVisibilityReaderAcrossSharedCatalogsAndLegacyMasks() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports += it }.use { worker ->
            val adapter = ShadowNavigationAdapter(worker)
            fun check(keys: List<String>, state: SidebarNavigationState) {
                val display = state.sidebarDisplay()
                val enabled = display.enabled.mapTo(mutableSetOf(), ::canonicalSidebarPageKey)
                if (display.legacySidebar) enabled.addAll(keys.map(::canonicalSidebarPageKey).filterNot(::isBuiltInSidebarPage))
                val omitted = display.omitted.mapTo(mutableSetOf(), ::canonicalSidebarPageKey)
                val hidden = keys.filterNot { isSidebarPageVisible(it, enabled, omitted) }
                adapter.visibility(keys.size, enabled, omitted) { ObservedSidebar(keys, hidden) }
                worker.awaitIdle()
                assertEquals(ProjectionRule.Match, reports.last().rule)
            }
            val catalog = fixture("spec/fixtures/navigation/sidebar-default-hidden.json").getValue("cases").jsonArray
            assertEquals(5, catalog.size)
            for (case in catalog) {
                val input = case.jsonObject.getValue("input").jsonObject
                val record = NavigationWire.decode(input.getValue("record").toString())
                check(input.getValue("catalog").jsonArray.map { it.jsonObject.text("k") },
                    SidebarNavigationState(sidebarEnabled = record.sidebarEnabled.orEmpty(), sidebarOmitted = record.sidebarOmitted.orEmpty()))
            }
            val keys = listOf("health", "p:health/home", "home", "knowledge", "extension:example/a", "kb")
            for (mask in 0..63) for (legacy in listOf(false, true)) {
                val selected = keys.filterIndexed { i, _ -> mask and (1 shl i) != 0 }
                check(keys, SidebarNavigationState(sidebarEnabled = selected, sidebarOmitted = selected.takeLast(1),
                    locallyHidden = selected.take(2), legacySidebar = legacy))
            }
            val aliases = fixture("spec/fixtures/navigation/sidebar-page-aliases.json")
            for (spelling in aliases.values) adapter.restored(spelling.jsonObject.getValue("order").jsonArray.map { it.jsonPrimitive.content })
            adapter.alias("token_usage", "machines")
            adapter.alias("extension:Example/Case", "p:Example/Case")
            worker.awaitIdle()
            assertEquals(137, reports.last().compared)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
        }
    }

    @Test fun expiryAndStaleBoundariesUseOriginalWindowPositionsAndNoAccountDetails() {
        val fixture = fixture("spec/fixtures/usage-windows/visibility.json")
        val accounts = Json.decodeFromJsonElement<List<UsageAccount>>(fixture.getValue("accounts"))
        assertEquals(4, accounts.size)
        assertEquals(Instant.parse(fixture.text("now")), now)
        val sent = mutableListOf<String>()
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowUsageWindowsAdapter(worker) { raw -> sent += raw; RustCoreProjections.usageWindows(raw) }
            fun check(rows: List<UsageAccount>, at: Instant, rule: ProjectionRule = ProjectionRule.Match) {
                adapter.observe(rows, at, liveAccounts(rows, at))
                worker.awaitIdle()
                assertEquals(rule, worker.last?.rule)
            }
            for (delta in listOf(-1L, 0L, 1L, 29 * 60_000L, 86_400_000L)) check(accounts, now.plusMillis(delta))
            val open = UsageWindow("period-private")
            val resets = listOf(null, "", now.minusNanos(1).toString(), now.toString(), now.plusNanos(1).toString(),
                "2026-12-01T20:00:00+08:00")
            for (age in listOf(0L, 259_199L, 259_200L, 259_201L)) for (stale in listOf(false, true)) {
                for (hide in listOf(false, true)) for (reset in resets) for (delta in -1L..1L) {
                    val row = account.copy(sampledAt = now.minusSeconds(age).toString(), staleAt = now.plusNanos(delta).toString(),
                        stale = stale, hideStaleWindows = hide, windows = listOf(open.copy(resetsAt = reset), open, open.copy()))
                    check(listOf(row), now)
                }
            }
            assertEquals(293, worker.last?.compared)
            // Kotlin treats invalid resets as absent and compares sample age in whole epoch seconds.
            check(listOf(account.copy(windows = listOf(open, open.copy(resetsAt = "invalid")))), now, ProjectionRule.UsageResets)
            check(listOf(account.copy(sampledAt = now.minusSeconds(259_200).toString())), now.plusNanos(1), ProjectionRule.UsageAccounts)
            check(listOf(account.copy(staleAt = "0001-01-01T00:00:00Z")), now, ProjectionRule.UsageStale)
            check(listOf(account, account), now, ProjectionRule.Unsupported)
            assertEquals(296, sent.size)
            assertTrue(sent.none { "private" in it || "provider" in it || "used_percent" in it || "name" in it })
            assertEquals(3, worker.last?.mismatches)
        }
    }

    @Test fun actualJniReadsTheSameReplyIncludingClippingAndAllThreeOffers() {
        val cases = fixture("spec/fixtures/reply-language/cases.json").getValue("cases").jsonArray
        assertEquals(22, cases.size)
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports += it }.use { worker ->
            val adapter = ShadowReplyLanguageAdapter(worker)
            for (case in cases) {
                val input = case.jsonObject.getValue("input").jsonObject
                val hint = case.jsonObject.getValue("expected").jsonObject.getValue("lang").jsonPrimitive.contentOrNull
                for (locale in listOf("zh_Hant", "en-US", "ja-JP")) {
                    adapter.observe(input.text("text"), input["full_size"]?.jsonPrimitive?.int ?: 0, hint, locale,
                        ReplyLanguage.offersTranslation(hint, locale))
                }
                worker.awaitIdle()
            }
            assertEquals(66, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            adapter.observe(text, 0, null, "en", true)
            adapter.observe(text, 0, "ja", "en", true)
            adapter.observe(text, 0, "en", "en", true)
            adapter.observe(text, 0, "en", "fr", true)
            adapter.observe(text, -1, "en", "en", false)
            adapter.observe("\ud800", 0, null, "en", true)
            adapter.observe("x".repeat(65537), 0, null, "en", true)
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.ReplyHintAbsent, ProjectionRule.ReplyFamily, ProjectionRule.TranslationOffer) +
                List(4) { ProjectionRule.Unsupported }, reports.drop(66).map { it.rule })
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun invalidShapesExceptionsAndEmptyBuffersAreNotDifferences() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports += it }.use { worker ->
            val enabled = setOf("private")
            for (bad in listOf(null, "", "{", "null", "[]", "{}", "false", """{"order":[1],"shown":[],"hidden":[]}""",
                """{"lang":null,"offer":{"en":true,"zh-Hans":true,"ja":"true"}}""",
                """{"lang":"other","offer":{"en":true,"zh-Hans":true,"ja":true}}""",
                """{"lang":null,"lang":"ja","offer":{"en":true,"zh-Hans":true,"ja":true}}""",
                """{"visible":["0"],"rows":[{"id":"0","stale":false,"windows":[0,0]}]}""",
                """{"visible":[],"rows":[{"id":"0","stale":false,"windows":[0]}]}""",
                """{"visible":["0"],"rows":[{"id":"0","stale":false,"windows":[2]}]}""",
                """{"visible":["0"],"rows":[{"id":"0","stale":false,"windows":["0"]}]}""",
                """{"shown":[],"more":["private"],"visible_keys":[],"sections":[{"id":"","pages":[]}]}""")) {
                val project = { _: String -> bad ?: error("exception-private") }
                ShadowNavigationAdapter(worker, project).apply {
                    alias("private", "private")
                    visibility(1, enabled, emptySet()) { ObservedSidebar(enabled.toList(), emptyList()) }
                }
                ShadowUsageWindowsAdapter(worker, project).observe(listOf(account), now, liveAccounts(listOf(account), now))
                ShadowReplyLanguageAdapter(worker, project).observe(text, 0, "en", "ja", true)
                worker.awaitIdle()
                assertEquals(List(4) { if (bad == "") ProjectionRule.Rejected else ProjectionRule.Failure }, reports.takeLast(4).map { it.rule })
            }
            assertEquals(64, reports.last().failures)
            assertEquals(0, reports.last().compared + reports.last().skipped + reports.last().dropped)
            assertFalse(reports.toString().contains("private"))
            ShadowNavigationAdapter(worker).visibility(1, enabled, emptySet()) { ObservedSidebar(enabled.toList(), enabled.toList()) }
            worker.awaitIdle()
            assertEquals(ProjectionRule.SidebarMask, reports.last().rule)
        }
    }

    @Test fun oneBlockedQueueDropsAllFourOperationsBeforeMappingOrJni() {
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        val threads = mutableSetOf<Thread>()
        val reports = mutableListOf<ProjectionDiagnostic>()
        val caller = Thread.currentThread()
        ShadowProjectionWorker(4) { threads += Thread.currentThread(); reports += it }.use { worker ->
            var mappings = 0
            var nativeCalls = 0
            fun track(project: (String) -> String): (String) -> String = { input ->
                threads += Thread.currentThread()
                nativeCalls++
                project(input)
            }
            val nav = ShadowNavigationAdapter(worker, track(RustCoreProjections::navigation))
            val usage = ShadowUsageWindowsAdapter(worker, track(RustCoreProjections::usageWindows))
            val language = ShadowReplyLanguageAdapter(worker, track(RustCoreProjections::replyLanguage))
            val original = listOf(account)
            val live = liveAccounts(original, now)
            fun batch() {
                nav.visibility(1, setOf("home"), emptySet()) {
                    threads += Thread.currentThread()
                    mappings++
                    entered.countDown()
                    check(release.await(10, TimeUnit.SECONDS))
                    ObservedSidebar(listOf("home"), emptyList())
                }
                nav.alias("knowledge", "kb")
                usage.observe(original, now, live)
                language.observe(text, 0, "en", "en", false)
            }
            try {
                batch()
                assertTrue(entered.await(5, TimeUnit.SECONDS))
                repeat(100) { batch() }
                assertEquals(1, mappings)
                assertEquals(0, nativeCalls)
            } finally { release.countDown() }
            worker.awaitIdle()
            assertEquals(4, nativeCalls)
            assertEquals(listOf(ProjectionKind.SidebarVisibility, ProjectionKind.SidebarAliases,
                ProjectionKind.UsageWindows, ProjectionKind.ReplyLanguage), reports.map { it.domain })
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            assertEquals(400, reports.last().dropped)
            assertNotEquals(caller, threads.single())
            assertEquals("PersonaProjectionShadow", threads.single().name)
            assertTrue(ProjectionDiagnostic::class.java.declaredFields.all { it.type.isEnum || it.type == Int::class.java })
            assertFalse(reports.toString().contains("private"))
        }
    }
}
