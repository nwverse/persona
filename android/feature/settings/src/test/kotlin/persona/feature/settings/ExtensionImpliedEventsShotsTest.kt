package persona.feature.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasScrollAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.After
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.HubExtension
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

/**
 * Robolectric Native Graphics visual captures for the `implied_events` permission row (before/read-only without Stop,
 * after/full-rights with Stop) and the Stop confirmation dialog in English and Simplified Chinese, light and dark
 * (#19652). Output defaults to `build/implied-events-shots/` or `-Dpersona.shots=<dir>` (never committed to git).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ExtensionImpliedEventsShotsTest {
    @get:Rule val rule = createComposeRule()

    @Before fun choose() = AssistantManagerChoice.choose(null, null, "assistant")
    @After fun reset() { AssistantManagerChoice.reset(); AssistantManagerChoice.forgetItems() }

    private fun out(): File = File(
        System.getProperty("persona.shots")?.takeIf(String::isNotBlank)
            ?: System.getenv("PERSONA_SHOTS")?.takeIf(String::isNotBlank)
            ?: "build/implied-events-shots",
    ).also { it.mkdirs() }

    private fun detailFor(language: String): ExtensionDetail {
        val (netTitle, impliedTitle, impliedDetail) = if (language == "zh") {
            Triple(
                "网络访问",
                "之前沿用：接收这些事件",
                "agent.needs_you, agent.finished。这些事件现在需要单独授权。",
            )
        } else {
            Triple(
                "Network access",
                "Kept from before: receive these events",
                "agent.needs_you, agent.finished. These events now need a permission.",
            )
        }
        return ExtensionDetail(
            extension = HubExtension(
                id = "implied-ext",
                name = "Implied Events Extension",
                kind = "events",
                status = "running",
                version = "1.0.0",
                source = "installed",
                enabled = true,
            ),
            permissions = listOf(
                ExtensionPermission("network", netTitle, "api.example.com"),
                ExtensionPermission(ExtensionPermission.KEY_IMPLIED_EVENTS, impliedTitle, impliedDetail),
            ),
        )
    }

    private class ShotsApi(private val detail: ExtensionDetail, private val fullRights: Boolean) : ExtensionApiStub() {
        @Volatile var loaded = 0
        @Volatile var rightsChecked = 0
        override suspend fun extension(id: String): ExtensionDetail {
            loaded += 1
            return detail
        }
        override suspend fun hasFullDeviceRights(): Boolean {
            rightsChecked += 1
            return fullRights
        }
    }

    private fun saveBitmap(name: String, bitmap: Bitmap) {
        val background = bitmap.getPixel(1, 1)
        var other = 0
        for (y in 0 until bitmap.height step 5) {
            for (x in 0 until bitmap.width step 5) {
                if (bitmap.getPixel(x, y) != background) other++
            }
        }
        assertTrue("$name rendered empty or flat ($other differing pixels)", other > 50)
        File(out(), "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    private fun captureLanguage(language: String) {
        val res = ApplicationProvider.getApplicationContext<android.content.Context>().resources
        val detail = detailFor(language)
        var dark by mutableStateOf(false)
        var sceneKey by mutableStateOf(0)
        var api by mutableStateOf<ShotsApi?>(null)

        rule.setContent {
            val currentApi = api
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                if (currentApi != null) {
                    key(sceneKey) {
                        Box(Modifier.testTag("shot").width(400.dp).height(1100.dp).background(PersonaTheme.palette.background)) {
                            ExtensionPage(currentApi, detail.extension.id, onBack = {})
                        }
                    }
                }
            }
        }

        val stopLabel = res.getString(R.string.settings_ext_implied_events_stop)
        val dialogTitle = res.getString(R.string.settings_ext_implied_events_stop_title, detail.extension.name)

        for (isDark in listOf(false, true)) {
            val theme = if (isDark) "dark" else "light"

            // 1. Before / restricted view (no Stop button on implied_events row).
            val beforeApi = ShotsApi(detail, fullRights = false)
            rule.runOnIdle {
                dark = isDark
                api = beforeApi
                sceneKey += 1
            }
            rule.waitForIdle()
            rule.waitUntil(timeoutMillis = 15_000) { beforeApi.rightsChecked > 0 }
            rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
            rule.waitForIdle()
            rule.onNodeWithTag("permission-implied-events-stop").assertDoesNotExist()
            saveBitmap(
                "implied-events-before-row-$language-$theme",
                rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap(),
            )

            // 2. After / full-rights view (Stop button rendered on implied_events row only).
            val afterApi = ShotsApi(detail, fullRights = true)
            rule.runOnIdle {
                api = afterApi
                sceneKey += 1
            }
            rule.waitForIdle()
            rule.waitUntil(timeoutMillis = 15_000) { afterApi.rightsChecked > 0 }
            rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
            rule.waitForIdle()
            assertTrue(rule.onAllNodesWithText(stopLabel).fetchSemanticsNodes().isNotEmpty())
            saveBitmap(
                "implied-events-after-row-$language-$theme",
                rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap(),
            )

            // 3. Confirmation dialog opened from Stop.
            rule.onNodeWithTag("permission-implied-events-stop").performClick()
            rule.waitForIdle()
            rule.waitUntil(timeoutMillis = 15_000) { rule.onAllNodesWithText(dialogTitle).fetchSemanticsNodes().isNotEmpty() }
            rule.waitForIdle()
            saveBitmap(
                "implied-events-confirm-dialog-$language-$theme",
                rule.onNode(isDialog()).captureToImage().asAndroidBitmap(),
            )
        }
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
    @Test fun englishLightAndDark() = captureLanguage("en")

    @Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-xhdpi")
    @Test fun simplifiedChineseLightAndDark() = captureLanguage("zh")
}
