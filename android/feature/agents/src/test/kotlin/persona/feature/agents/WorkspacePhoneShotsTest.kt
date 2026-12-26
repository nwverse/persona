package persona.feature.agents

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTextReplacement
import androidx.lifecycle.viewModelScope
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentWorkspace
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h760dp-xhdpi")
class WorkspacePhoneShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val computers = listOf(Machine("box", "Studio", online = true, engine = "orca",
        engineHosts = listOf("orca", "paseo"), engineDefault = "orca"))
    private val catalog = listOf("Atlas", "Daylight", "Journal", "Weather").flatMap { project ->
        listOf("main", "weekly-digest", "release", "icons").map { branch ->
            AgentWorkspace(machineId = "box", source = "orca", sourceId = "$project-$branch", title = branch,
                cwd = "/code/$project/$branch", branch = branch, projectId = project, projectName = project,
                isMain = branch == "main", workspaceKind = "git", pinOrder = if (branch == "release" && project == "Journal") 1 else null)
        }
    }
    private val store = object : AgentCreationStore {
        override suspend fun lastMachine(scope: String) = "box"
        override suspend fun defaults(scope: String, machine: String) = AgentDefaults("/code/Atlas", "claude")
        override suspend fun saveDefaults(scope: String, machine: String, defaults: AgentDefaults) = Unit
        override suspend fun pending(scope: String): AgentStartOperation? = null
        override suspend fun pending(scope: String, value: AgentStartOperation?) = Unit
    }
    private val service = object : AgentCreationService {
        override val scope = "test-pairing"
        override suspend fun start(request: AgentStartRequest, operationId: String) = AgentStartResult.Unknown
        override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        override suspend fun launchers(machineId: String) = listOf(AgentLauncher("claude", displayName = "Claude Code"))
        override suspend fun directories(machineId: String, path: String) = AgentDirectories("/code/Atlas")
        override suspend fun workspaces(machineId: String) = catalog
    }

    @Test @Config(qualifiers = "zh-w320dp-h760dp-xhdpi", fontScale = 1.5f)
    fun narrowPhoneKeepsTheFolderVisibleWithLargeText() = searchOnSmallPhone("zh")

    @Test @Config(qualifiers = "ja-w360dp-h760dp-xhdpi")
    fun japaneseWorkspaceNamesAndPaths() = searchOnSmallPhone("ja")

    @Test @Config(qualifiers = "en-w320dp-h760dp-xhdpi", fontScale = 2f)
    fun maximumTextSizeKeepsTheCurrentWorkspaceReachable() = searchOnSmallPhone("large")

    private fun searchOnSmallPhone(language: String) {
        val row = catalog.first().copy(
            title = "Atlas mobile · authentication settings", branch = "feature/login-screen",
            cwd = "/code/Atlas/mobile/worktrees/login-screen", isMain = false, pinOrder = 1,
        )
        val state = NewAgentState(initialized = true, machineId = "box", workspace = row,
            workspaces = NewAgentWorkspaces.sections(catalog.drop(1) + row, "box"))
        var dark by mutableStateOf(false)
        var picked: AgentWorkspace? = null
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = dark, reduceMotion = true) {
                NewAgentWorkspaceSheet(state, onPick = { picked = it }, onDismiss = {})
            }
        }
        rule.onNode(hasSetTextAction() and hasAnyAncestor(isDialog())).performTextReplacement("Orca login")
        val choice = rule.onNodeWithText(row.cwd)
        choice.performScrollTo().assertIsDisplayed().assertIsSelected()
        val out = File(System.getProperty("persona.shots") ?: "build/workspace-phone-shots").also { it.mkdirs() }
        for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night }
            rule.waitForIdle()
            val bitmap = rule.onNode(isDialog()).captureToImage().asAndroidBitmap()
            out.resolve("workspace-$language-${if (night) "dark" else "light"}.png").outputStream().use {
                check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
        choice.performClick()
        assertEquals(row, picked)
    }

    @Test fun chooseFromManyProjects() {
        val model = NewAgentViewModel(service, store, MutableStateFlow(computers))
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                NewAgentPage(model, computers, online = true, onBack = {})
            }
        }
        try {
            rule.waitUntil(10_000) { !model.state.value.loading && model.state.value.workspaces.isNotEmpty() }
            val out = File(System.getProperty("persona.shots") ?: "build/workspace-phone-shots").also { it.mkdirs() }
            fun save(scene: String, sheet: Boolean = false) {
                for (look in AppStyle.entries) for (night in listOf(false, true)) {
                    rule.runOnIdle { style = look; dark = night }
                    rule.waitForIdle()
                    val root = if (sheet) rule.onNode(isDialog()) else rule.onRoot()
                    val bitmap = root.assertIsDisplayed().captureToImage().asAndroidBitmap()
                    out.resolve("$scene-${look.name.lowercase()}-${if (night) "dark" else "light"}.png").outputStream().use {
                        check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
                    }
                }
            }
            save("workspace")
            rule.runOnIdle { model.prompt("Keep the draft") }
            rule.onNodeWithTag("newAgent.workspaces").assertIsDisplayed().performClick()
            val search = rule.onNode(hasSetTextAction() and hasAnyAncestor(isDialog()))
            search.performTextReplacement("missing")
            rule.onNodeWithText(rule.activity.getString(R.string.agents_workspace_no_match)).assertIsDisplayed()
            search.performTextReplacement("journal")
            save("workspace-search", sheet = true)
            rule.onNodeWithText("release").performClick()
            rule.waitForIdle()
            assertEquals("Journal-release", model.state.value.workspace?.sourceId)
            assertEquals("/code/Journal/release", model.state.value.selection.cwd)
            assertEquals("Keep the draft", model.state.value.prompt)
            rule.onNodeWithTag("newAgent.workspaces").performClick()
            search.performTextReplacement("orca journal release")
            rule.onNode(hasText("release") and hasAnyAncestor(isDialog())).assertIsSelected()
        } finally {
            model.viewModelScope.cancel()
        }
    }
}
