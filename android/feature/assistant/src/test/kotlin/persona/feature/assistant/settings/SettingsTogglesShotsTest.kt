package persona.feature.assistant.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsOn
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isToggleable
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.AssistantPagesFeature
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme
import persona.feature.assistant.R
import java.io.File

/**
 * Settings › Assistant toggle screenshot checks (recent task chats, next suggestions, dashboards, owner approval)
 * split out of [AssistantSettingsShotsTest] so the two `:feature:assistant` Shots shards stay balanced in CI (#52694).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SettingsTogglesShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/i18n-shots").also { it.mkdirs() }

    private fun save(name: String, image: Bitmap) {
        File(out(), name).outputStream().use { assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h2200dp-xhdpi")
    @Test fun recentTaskChatsEnglish() = recentTaskChatsShots("en")

    @Config(sdk = [35], qualifiers = "zh-w400dp-h2200dp-xhdpi")
    @Test fun recentTaskChatsSimplifiedChinese() = recentTaskChatsShots("zh")

    @Config(sdk = [35], qualifiers = "ja-w400dp-h2200dp-xhdpi")
    @Test fun recentTaskChatsJapanese() = recentTaskChatsShots("ja")

    @Config(sdk = [35], qualifiers = "en-w400dp-h2200dp-xhdpi")
    @Test fun nextSuggestionsEnglish() = nextSuggestionShots("en")

    @Config(sdk = [35], qualifiers = "zh-w400dp-h2200dp-xhdpi")
    @Test fun nextSuggestionsSimplifiedChinese() = nextSuggestionShots("zh")

    @Config(sdk = [35], qualifiers = "en-w400dp-h2400dp-xhdpi")
    @Test fun dashboardsEnglish() = dashboardsShots("en")

    @Config(sdk = [35], qualifiers = "zh-w400dp-h2400dp-xhdpi")
    @Test fun dashboardsSimplifiedChinese() = dashboardsShots("zh")

    @Config(sdk = [35], qualifiers = "ja-w400dp-h2400dp-xhdpi")
    @Test fun dashboardsJapanese() = dashboardsShots("ja")

    @Config(sdk = [35], qualifiers = "en-w400dp-h3200dp-xhdpi")
    @Test fun recentTaskChatsLargeFont() = recentTaskChatsLargeFontShots()

    @Config(sdk = [35], qualifiers = "en-w400dp-h2600dp-xhdpi")
    @Test fun nextSuggestionsLargeFont() = nextSuggestionLargeFont()

    @Config(sdk = [35], qualifiers = "en-w400dp-h3600dp-xhdpi")
    @Test fun ownerApprovalEnglish() = ownerApprovalShots()

    private fun recentTaskChatsShots(language: String) {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var enabled by mutableStateOf(false)
        val management = AssistantSettingsShotsFakeManagement("Morning", "Keep it short.").apply {
            config = config.copy(mainBackgroundFolded = true, recentTaskChats = false)
        }
        var title = ""
        rule.setContent {
            title = stringResource(R.string.assistant_settings_recent_task_chats)
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")
                CompositionLocalProvider(LocalManagerRoster provides roster) {
                    Box(Modifier.testTag("recent-shot").width(400.dp).height(2200.dp).background(PersonaTheme.palette.background)) {
                        key(enabled) { AssistantSettingsScreen(management, assistantSettingsShotsMachines, onBack = {}, onModelConfiguration = { _, _ -> }) }
                    }
                }
            }
        }
        for (on in listOf(false, true)) {
            management.config = management.config.copy(recentTaskChats = on)
            enabled = on
            rule.waitForIdle()
            if (on) rule.onNode(hasText(title) and isToggleable()).assertIsOn()
            else rule.onNode(hasText(title) and isToggleable()).assertIsOff()
            val part = if (on) "on" else "off"
            for (s in AppStyle.entries) for (d in listOf(false, true)) {
                style = s
                dark = d
                rule.waitForIdle()
                val image = rule.onNodeWithTag("recent-shot").captureToImage().asAndroidBitmap()
                save("settings-recent-task-chats-$language-$part-${s.name.lowercase()}-${if (d) "dark" else "light"}.png", image)
            }
        }
        management.config = management.config.copy(recentTaskChats = null)
        enabled = false
        rule.waitForIdle()
        rule.onNodeWithText(title).assertDoesNotExist()
    }

    private fun recentTaskChatsLargeFontShots() {
        var fontScale by mutableStateOf(1f)
        val management = AssistantSettingsShotsFakeManagement("Morning", "Keep it short.").apply {
            config = config.copy(mainBackgroundFolded = true, recentTaskChats = false)
        }
        var title = ""
        rule.setContent {
            title = stringResource(R.string.assistant_settings_recent_task_chats)
            val density = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides Density(density.density, fontScale)) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")
                    CompositionLocalProvider(LocalManagerRoster provides roster) {
                        Box(Modifier.testTag("recent-large").width(400.dp).height(3200.dp).background(PersonaTheme.palette.background)) {
                            AssistantSettingsScreen(management, assistantSettingsShotsMachines, onBack = {}, onModelConfiguration = { _, _ -> })
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNode(hasText(title) and isToggleable()).assertIsOff()
        val standard = rule.onNodeWithTag("recent-large").captureToImage().asAndroidBitmap()
        fontScale = 2f
        rule.waitForIdle()
        rule.onNode(hasText(title) and isToggleable()).assertIsOff()
        val large = rule.onNodeWithTag("recent-large").captureToImage().asAndroidBitmap()
        assertFalse("the large-text capture really scales Compose text", standard.sameAs(large))
        save("settings-recent-task-chats-en-off-glass-light-font-2.png", large)
    }

    private fun nextSuggestionShots(language: String) {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var value by mutableStateOf<Boolean?>(false)
        val management = AssistantSettingsShotsFakeManagement("Morning", "Keep it short.").apply {
            config = config.copy(mainBackgroundFolded = true, nextSuggestions = false)
        }
        var title = ""
        rule.setContent {
            title = stringResource(R.string.assistant_settings_next_suggestions)
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")
                CompositionLocalProvider(LocalManagerRoster provides roster) {
                    Box(Modifier.testTag("next-shot").width(400.dp).height(2200.dp).background(PersonaTheme.palette.background)) {
                        key(value) { AssistantSettingsScreen(management, assistantSettingsShotsMachines, onBack = {}, onModelConfiguration = { _, _ -> }) }
                    }
                }
            }
        }
        for (next in listOf<Boolean?>(false, true, null)) {
            management.config = management.config.copy(nextSuggestions = next)
            value = next
            rule.waitForIdle()
            when (next) {
                false -> rule.onNode(hasText(title) and isToggleable()).assertIsOff()
                true -> rule.onNode(hasText(title) and isToggleable()).assertIsOn()
                null -> rule.onNodeWithText(title).assertDoesNotExist()
            }
            val part = when (next) { false -> "off"; true -> "on"; null -> "legacy" }
            for (s in AppStyle.entries) for (d in listOf(false, true)) {
                style = s
                dark = d
                rule.waitForIdle()
                val image = rule.onNodeWithTag("next-shot").captureToImage().asAndroidBitmap()
                save("settings-next-suggestions-$language-$part-${s.name.lowercase()}-${if (d) "dark" else "light"}.png", image)
            }
        }
    }

    /** Dashboards (#15017): no switch while the hub does not say assistant_pages; with it, off (absent) and on. */
    private fun dashboardsShots(language: String) {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var features by mutableStateOf(emptySet<String>())
        var value by mutableStateOf<Boolean?>(null)
        val management = AssistantSettingsShotsFakeManagement("Morning", "Keep it short.")
        var title = ""
        rule.setContent {
            title = stringResource(R.string.assistant_settings_dashboards)
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")
                CompositionLocalProvider(LocalManagerRoster provides roster, LocalHubFeatures provides features) {
                    Box(Modifier.testTag("dashboards-shot").width(400.dp).height(2400.dp).background(PersonaTheme.palette.background)) {
                        key(value) { AssistantSettingsScreen(management, assistantSettingsShotsMachines, onBack = {}, onModelConfiguration = { _, _ -> }) }
                    }
                }
            }
        }
        for ((part, feature, next) in listOf(Triple("hidden", false, null), Triple("off", true, null), Triple("on", true, true))) {
            management.config = management.config.copy(dashboards = next)
            features = if (feature) setOf(AssistantPagesFeature) else emptySet()
            value = next
            rule.waitForIdle()
            when (part) {
                "hidden" -> rule.onNodeWithText(title).assertDoesNotExist()
                "off" -> rule.onNode(hasText(title) and isToggleable()).assertIsOff()
                else -> rule.onNode(hasText(title) and isToggleable()).assertIsOn()
            }
            for (s in AppStyle.entries) for (d in listOf(false, true)) {
                style = s
                dark = d
                rule.waitForIdle()
                val image = rule.onNodeWithTag("dashboards-shot").captureToImage().asAndroidBitmap()
                save("settings-dashboards-$language-$part-${s.name.lowercase()}-${if (d) "dark" else "light"}.png", image)
            }
        }
    }

    private fun nextSuggestionLargeFont() {
        var fontScale by mutableStateOf(1f)
        val management = AssistantSettingsShotsFakeManagement("Morning", "Keep it short.").apply {
            config = config.copy(mainBackgroundFolded = true, nextSuggestions = false)
        }
        var title = ""
        rule.setContent {
            title = stringResource(R.string.assistant_settings_next_suggestions)
            val density = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides Density(density.density, fontScale)) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")
                    CompositionLocalProvider(LocalManagerRoster provides roster) {
                        Box(Modifier.testTag("next-large").width(400.dp).height(2600.dp).background(PersonaTheme.palette.background)) {
                            AssistantSettingsScreen(management, assistantSettingsShotsMachines, onBack = {}, onModelConfiguration = { _, _ -> })
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNode(hasText(title) and isToggleable()).assertIsOff()
        val standard = rule.onNodeWithTag("next-large").captureToImage().asAndroidBitmap()
        fontScale = 2f
        rule.waitForIdle()
        rule.onNode(hasText(title) and isToggleable()).assertIsOff()
        val large = rule.onNodeWithTag("next-large").captureToImage().asAndroidBitmap()
        assertFalse("the large-text capture really scales Compose text", standard.sameAs(large))
        save("settings-next-suggestions-en-off-glass-light-font-2.png", large)
    }

    private fun ownerApprovalShots() {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var fontScale by mutableStateOf(1f)
        val management = AssistantSettingsShotsFakeManagement("Morning", "Keep it short.").apply {
            config = config.copy(mainBackgroundFolded = true, ownerReplyApproval = false,
                persistentOwnerActionCards = false, ownerReplyApprovalPhrases = listOf("发", "同意"))
        }
        var replyTitle = ""
        var persistentTitle = ""
        var saveTitle = ""
        var zoneTitle = ""
        rule.setContent {
            replyTitle = stringResource(R.string.assistant_settings_owner_approval)
            persistentTitle = stringResource(R.string.assistant_settings_owner_approval_persistent)
            saveTitle = stringResource(R.string.assistant_settings_owner_approval_save_phrases)
            zoneTitle = stringResource(R.string.assistant_settings_zone_follow)
            val density = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides Density(density.density, fontScale)) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                    val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")
                    CompositionLocalProvider(LocalManagerRoster provides roster) {
                        Box(Modifier.testTag("owner-shot").width(400.dp).height(3600.dp).background(PersonaTheme.palette.background)) {
                            AssistantSettingsScreen(management, assistantSettingsShotsMachines, onBack = {}, onModelConfiguration = { _, _ -> })
                        }
                    }
                }
            }
        }
        for (s in AppStyle.entries) for (d in listOf(false, true)) for (scale in listOf(1f, 2f)) {
            style = s; dark = d; fontScale = scale
            rule.waitForIdle()
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasText(replyTitle))
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasText("发\n同意"))
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasText(saveTitle))
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasText(zoneTitle))
            rule.onNode(hasText(replyTitle) and isToggleable()).assertIsOff()
            rule.onNode(hasText(persistentTitle) and isToggleable()).assertIsOff()
            rule.onNodeWithText("发\n同意").assertExists()
            val image = rule.onNodeWithTag("owner-shot").captureToImage().asAndroidBitmap()
            val font = if (scale > 1f) "font-2" else "default"
            save("settings-owner-approval-en-off-$font-${s.name.lowercase()}-${if (d) "dark" else "light"}.png", image)
        }
    }
}
