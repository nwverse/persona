package persona.feature.agents

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onRoot
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Clock
import java.time.Duration
import java.time.Instant
import java.time.ZoneOffset
import java.time.temporal.ChronoUnit
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.api.AgentBot
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentGrouping
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction

/**
 * The Bots section at the top of Agents (#41195): every state, long names and names in other scripts, one bot, twelve,
 * folded, and the list without it (as it ships); each style, light and dark. PNGs in `build/bots-shots/`.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
class AgentsBotsShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val now = Instant.now().truncatedTo(ChronoUnit.MINUTES)
    private fun ago(minutes: Long) = now.minus(Duration.ofMinutes(minutes)).toString()
    private val repo = "/home/example/site"
    private val sessions = listOf(
        """"machine_id":"laptop","session_id":"login","title":"Fix the login form","state":"working","agent":"claude","cwd":"$repo","repo_root":"$repo","worktree":"$repo","branch":"main","last_text":"Updating the retry logic","updated_at":"${ago(2)}"""",
        """"machine_id":"laptop","session_id":"notes","title":"Plan the release notes","state":"unread","agent":"codex","cwd":"$repo","repo_root":"$repo","worktree":"$repo","branch":"main","last_text":"Drafted the notes.","updated_at":"${ago(12)}"""",
        """"machine_id":"box","session_id":"importer","title":"Profile the importer","state":"working","agent":"claude","cwd":"/srv/api","repo_root":"/srv/api","worktree":"/srv/api","branch":"main","last_text":"Half the time goes to parsing","updated_at":"${ago(30)}"""",
    ).map { JsonCodec.decodeFromString(Session.serializer(), "{$it}") }
    private val machines = listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true, icon = "server"))

    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)
    private var shown by mutableStateOf(true)
    private val placement = MutableStateFlow(agentPlacement(SecondaryAction.DirectoryBots))

    private fun mount(bots: List<AgentBot>, pins: List<String> = emptyList()): Pair<AgentsViewModel, FakeBots> {
        val service = FakeBots(bots)
        val model = agentsModel(sessions, machines, pins, bots = service)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome,
                    LocalUIPlacementState provides if (shown) placement else MutableStateFlow(UIPlacementEditorState())) {
                    key(style) { AgentsScreen(model, NoNavigation, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC)) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        return model to service
    }

    private fun save(name: String) {
        rule.waitForIdle()
        val out = File(System.getProperty("persona.shots") ?: "build/bots-shots").also { it.mkdirs() }
        val bitmap = rule.onRoot().captureToImage().asAndroidBitmap()
        File(out, "$name-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    private fun everyLook(name: String) {
        for (next in AppStyle.entries) for (night in listOf(false, true)) {
            rule.runOnIdle { style = next; dark = night }
            save(name)
        }
    }

    @Test fun everyStateInEveryStyle() {
        mount(botsInEveryState(now), pins = listOf("laptop/notes"))
        everyLook("bots")
        rule.runOnIdle { shown = false }
        everyLook("bots-hidden")
    }

    @Test fun byComputerFoldedAndOneBot() {
        val (model, service) = mount(botsInEveryState(now))
        rule.runOnIdle { model.grouping(AgentGrouping.MachineSpace) }
        everyLook("bots-by-machine")
        rule.runOnIdle { model.foldBots() }
        everyLook("bots-folded")
        rule.runOnIdle { model.foldBots(); service.bots.value = service.bots.value.take(1) }
        everyLook("bots-one")
    }

    @Test @Config(qualifiers = "en-w400dp-h1300dp-xhdpi") fun twelveBots() {
        val names = listOf("Atlas", "Birch", "Cedar", "Dune", "Ember", "Fjord", "Grove", "Harbor", "Iris", "Juniper", "Kestrel", "Lumen")
        mount(names.mapIndexed { index, name -> bot(name, agent = listOf("claude", "codex", "grok", "gemini")[index % 4],
            preview = "Finished run ${index + 1}", activeAt = now.minus(Duration.ofMinutes(7L * index + 1))) })
        everyLook("bots-twelve")
    }

    @Test @Config(qualifiers = "zh-rCN-w400dp-h1000dp-xhdpi") fun chinese() { mount(botsInEveryState(now)); save("bots-zh") }
    @Test @Config(qualifiers = "ja-w400dp-h1000dp-xhdpi") fun japanese() { mount(botsInEveryState(now)); save("bots-ja") }
    @Test @Config(qualifiers = "en-w360dp-h1100dp-xhdpi", fontScale = 1.8f) fun largeText() { mount(botsInEveryState(now)); save("bots-large-text") }
}
