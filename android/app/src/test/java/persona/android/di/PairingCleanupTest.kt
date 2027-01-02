package persona.android.di

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File
import java.util.concurrent.CancellationException

/** Disconnecting clears the local data the dialog promises (#4990). */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = Application::class)
class PairingCleanupTest {
    private val app: Application = ApplicationProvider.getApplicationContext()
    private val opened = listOf("files-audio", "files-share", "shared", "files-pdf", "files-pdf-whole", "files-image", "files-video", "files-office", "files-sheet")

    @Test fun disconnectingRemovesFilesOpenedFromTheHub() {
        opened.forEach { File(app.cacheDir, "$it/opened.bin").apply { parentFile!!.mkdirs() }.writeText("hub file") }
        clearUnversionedPairingData(app, disconnect = true)
        opened.forEach { assertFalse("cache/$it should be gone", File(app.cacheDir, it).exists()) }
    }

    /** The GitHub star prompts are this phone's, not the pairing's (#5761): a re-pairing asks nothing again. */
    @Test fun disconnectingKeepsTheStarPrompts() {
        persona.core.designsystem.StarPromptStore(app).run { launched(); starred() }
        clearUnversionedPairingData(app, disconnect = true)
        val kept = persona.core.designsystem.StarPromptStore(app).state.value
        assertTrue(kept.done)
        assertEquals(1, kept.launches)
    }

    @Test fun startingUpKeepsThem() {
        clearUnversionedPairingData(app)
        opened.forEach { File(app.cacheDir, "$it/opened.bin").apply { parentFile!!.mkdirs() }.writeText("hub file") }
        clearUnversionedPairingData(app)
        opened.forEach { assertTrue(File(app.cacheDir, "$it/opened.bin").exists()) }
    }

    @Test fun disconnectingClearsMessageAndDraftPreferences() {
        seedSensitivePairingPrefs()

        clearUnversionedPairingData(app, disconnect = true)

        sensitivePairingPrefs.forEach { name ->
            assertTrue(
                "SharedPreferences '$name' should be empty after disconnect",
                app.getSharedPreferences(name, Application.MODE_PRIVATE).all.isEmpty(),
            )
        }
        assertTrue(
            app.getSharedPreferences("notify_recovery", Application.MODE_PRIVATE).contains("last_exit"),
        )
    }

    @Test fun startingUpKeepsMessageAndDraftPreferences() {
        seedSensitivePairingPrefs()

        clearUnversionedPairingData(app)
        sensitivePairingPrefs.forEach { name ->
            assertFalse(
                "Initial startup without disconnect must keep '$name'",
                app.getSharedPreferences(name, Application.MODE_PRIVATE).all.isEmpty(),
            )
        }

        clearUnversionedPairingData(app, disconnect = false)
        sensitivePairingPrefs.forEach { name ->
            assertFalse(
                "Repeated startup without disconnect must keep '$name'",
                app.getSharedPreferences(name, Application.MODE_PRIVATE).all.isEmpty(),
            )
        }
    }

    /** A start can be cancelled at any time (#53157): no more than one thing is done after that, nothing is marked, and the next start does it all. */
    @Test fun aStartCutShortAnywhereIsNotMarkedAndIsDoneAgain() {
        seedSensitivePairingPrefs()
        val scoped = listOf(app.filesDir, app.cacheDir, app.noBackupFilesDir).map { File(it, "hub-data/hub/generation/inbox-replies/kept") }
        seedUnversionedData()
        var asks = 0
        clearUnversionedPairingData(app, ensureActive = { asks++ })
        assertCleanedUp()

        var before = 0
        for (last in 1..asks) {
            seedUnversionedData()
            var asked = 0
            assertThrows(CancellationException::class.java) {
                clearUnversionedPairingData(app, ensureActive = { if (++asked == last) throw CancellationException("stopped") })
            }
            assertFalse("cut short at $last", cleanupMark.exists())
            val done = unversionedFiles.count { !it.exists() } + clearedStores().size
            if (last == 1) assertEquals("a start that is cancelled already does nothing", 0, done)
            assertTrue("it is asked between any two things, also at $last: $before, $done", done - before in 0..1)
            before = done

            scoped.forEach(::write)
            clearUnversionedPairingData(app)
            assertCleanedUp()
            scoped.forEach { assertTrue("what belongs to a pairing stays: $it", it.exists()) }
            sensitivePairingPrefs.forEach { assertFalse(it, app.getSharedPreferences(it, Application.MODE_PRIVATE).all.isEmpty()) }
        }
        assertEquals("only the mark was missing at the last one", unversionedFiles.size + startupStores.size, before)
    }

    @Test fun aStartAfterAWholeCleanupWritesNothing() {
        seedUnversionedData()
        clearUnversionedPairingData(app)
        assertCleanedUp()
        startupStores.forEach(::fill)
        clearUnversionedPairingData(app, ensureActive = { error("nothing is left to write") })
        assertEquals("what was written since stays", emptyList<String>(), clearedStores())
    }

    @Test fun aCleanupThatFailsIsNotMarkedEither() {
        seedUnversionedData()
        assertTrue(File(app.filesDir, "notify-exits.log").delete())
        val undeletable = File(app.filesDir, "notify-exits.log/child").also(::write)
        assertThrows(IllegalStateException::class.java) { clearUnversionedPairingData(app) }
        assertFalse(cleanupMark.exists())
        assertTrue(undeletable.parentFile!!.deleteRecursively())
        clearUnversionedPairingData(app)
        assertCleanedUp()
    }

    private val cleanupMark = File(app.noBackupFilesDir, "pairing-legacy-cleanup-v2")

    /** In the order in which a start clears them, with one write each. */
    private val startupStores = listOf("chat-cache-scope", "settings-readiness", "notify_recovery", "notification_actions")
    private val unversionedFiles = listOf(app.filesDir, app.cacheDir, app.noBackupFilesDir).flatMap { root ->
        listOf("chat-data", "inbox-downloads", "inbox-replies", "list-snapshots", "chat-images").map { File(root, "$it/old") }
    } + File(app.filesDir, "datastore/agents_list.preferences_pb") + File(app.filesDir, "notify-exits.log")

    private fun seedUnversionedData() {
        check(!cleanupMark.exists() || cleanupMark.delete())
        unversionedFiles.forEach(::write)
        startupStores.forEach(::fill)
    }
    private fun write(file: File) { check(file.parentFile!!.isDirectory || file.parentFile!!.mkdirs()); file.writeText("data") }
    private fun fill(store: String) = check(app.getSharedPreferences(store, Application.MODE_PRIVATE).edit().putString("key", "value").commit())
    private fun clearedStores() = startupStores.filter { app.getSharedPreferences(it, Application.MODE_PRIVATE).all.isEmpty() }
    private fun assertCleanedUp() {
        assertTrue("a whole cleanup is marked", cleanupMark.exists())
        assertEquals(startupStores, clearedStores())
        assertTrue(unversionedFiles.none(File::exists))
    }

    private val sensitivePairingPrefs = listOf(
        "persona_own_sends",
        "conversation_widget_bindings",
        "assistant-failed-start",
        "closed_recaps",
        "auto_degraded_dismissed",
        "decision_cards_shown",
        "finished_cleared",
        "request-drafts-v1",
    )

    private fun seedSensitivePairingPrefs() {
        check(
            app.getSharedPreferences("persona_own_sends", Application.MODE_PRIVATE).edit()
                .putString("state_v1", """{"entries":[{"chat":"host-1/session-1","id":"msg-1","text":"sent body","image_count":0,"at":1000}],"restored":[]}""")
                .commit(),
        )
        check(
            app.getSharedPreferences("conversation_widget_bindings", Application.MODE_PRIVATE).edit()
                .putString(
                    "widget_101",
                    """{"pairing":"space-a","machine_id":"peer-one","session_id":"conv-1","title_snapshot":"Planning Notes","kind":"assistant"}""",
                )
                .commit(),
        )
        check(
            app.getSharedPreferences("assistant-failed-start", Application.MODE_PRIVATE).edit()
                .putString("main.text", "failed first message")
                .putString("main.reason", "offline")
                .commit(),
        )
        check(
            app.getSharedPreferences("closed_recaps", Application.MODE_PRIVATE).edit()
                .putString("host-1/session-1", "1000 recap-1")
                .commit(),
        )
        check(
            app.getSharedPreferences("auto_degraded_dismissed", Application.MODE_PRIVATE).edit()
                .putLong("host-1/session-1", 1000L)
                .commit(),
        )
        check(
            app.getSharedPreferences("decision_cards_shown", Application.MODE_PRIVATE).edit()
                .putString("sessions", """["host-1/session-1"]""")
                .putString("cards:host-1/session-1", """["card-1"]""")
                .commit(),
        )
        check(
            app.getSharedPreferences("finished_cleared", Application.MODE_PRIVATE).edit()
                .putLong("task-1", 1000L)
                .commit(),
        )
        check(
            app.getSharedPreferences("request-drafts-v1", Application.MODE_PRIVATE).edit()
                .putString("scope-1:req-1", """{"note":"draft reply"}""")
                .commit(),
        )
    }
}
