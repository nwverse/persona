package persona.feature.settings

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import java.io.File
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * The permission pages' [walk] on a real Android runtime, with the whole screen pictured at each step. With an emulator or
 * a dedicated test phone, from `android/`:
 *
 * ```
 * ./gradlew :feature:settings:assembleDebugAndroidTest
 * adb install -r feature/settings/build/outputs/apk/androidTest/debug/settings-debug-androidTest.apk
 * adb shell am instrument -w -e class persona.feature.settings.PermissionOwnerInstrumentedTest \
 *   persona.feature.settings.test/androidx.test.runner.AndroidJUnitRunner
 * adb pull /sdcard/Android/data/persona.feature.settings.test/files/permission-owner-shots
 * ```
 *
 * It must end with `OK (4 tests)`. The assistants and the hub are made up, and nothing leaves the device.
 */
@RunWith(AndroidJUnit4::class)
class PermissionOwnerInstrumentedTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val instrumentation get() = InstrumentationRegistry.getInstrumentation()

    @Test fun fourTiersLight() = walk(PermissionPage.FourTiers, dark = false)

    @Test fun fourTiersDark() = walk(PermissionPage.FourTiers, dark = true)

    @Test fun threePlusOneLight() = walk(PermissionPage.ThreePlusOne, dark = false)

    @Test fun threePlusOneDark() = walk(PermissionPage.ThreePlusOne, dark = true)

    private fun walk(page: PermissionPage, dark: Boolean) = rule.walk(page, dark) { step ->
        rule.waitForIdle()
        val folder = File(instrumentation.targetContext.getExternalFilesDir(null), "permission-owner-shots").apply { mkdirs() }
        val picture = requireNotNull(instrumentation.uiAutomation.takeScreenshot()) { "no screenshot" }
        File(folder, "$page-$step-${if (dark) "dark" else "light"}.png").outputStream().use {
            picture.compress(Bitmap.CompressFormat.PNG, 100, it)
        }
    }
}
