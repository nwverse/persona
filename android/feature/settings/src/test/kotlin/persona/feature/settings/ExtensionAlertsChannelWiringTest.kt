package persona.feature.settings

import java.io.File
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Round-1 GPT findings on nwverse/persona #23289 (slice T13402-17) pin the two corrected call sites in
 * `DeviceSettingsPages.kt` as source guards, in the same style as `ExtensionAlertCategoriesWiringTest`:
 *
 * 1. The Settings › Notifications Extension alerts load sees ONE selected/paired hub's category list. It must apply
 *    the non-destructive `ExtensionNotificationChannels.upsert`; the deleting `ExtensionNotificationChannels.sync`
 *    is authorized only by the all-hub union coordinator (`ExtensionChannelUnionTracker.deletionUnionIfAuthorized`)
 *    driven from the resident `HubService`. A single-hub `sync` would delete every `ext.*` channel the other
 *    connected hubs still name when Settings opens on a multi-hub device.
 * 2. A dimmed (`can_disable=false` / in-flight / scoped-credential) row must compose the shared localized
 *    disabled-state reason into its secondary line rather than showing only the extension name.
 *
 * Round-3 GPT findings pin the cross-client claims: the web (#23142) and iOS (#23141) sibling PRs are still OPEN, so
 * the KDoc and the docs must say this Android PR defines the strings those slices are expected to adopt rather than
 * claiming the wording or the views are already shared with merged web/Apple rows; the new `:feature:settings` →
 * `:platform:notify` edge must be reflected in the Android module table.
 *
 * Round-4 GPT finding corrects the locked-row cause: the server sets `can_disable=false` only for a read-only
 * extension (`ReadOnly()`: sourced from hub.json/manager.json or an identity problem —
 * `server/internal/extmgr/notification_categories.go` `CanDisable: !p.ReadOnly()`), never because a category is
 * "required". The reason key is therefore `settings_extension_alerts_reason_read_only` with config-file wording in
 * all three locales; the old `..._reason_required` key and its false "required" copy must stay gone from the
 * resources, the state and the docs.
 *
 * The behavioral reconciliation rules themselves are held by `ExtensionNotificationChannelsTest`,
 * `ExtensionChannelUnionReconciliationTest` (platform:notify) and `ExtensionAlertsStateTest`; the composed row is
 * rendered and pixel-checked by `ExtensionAlertsShotsTest`.
 */
class ExtensionAlertsChannelWiringTest {
    private val repoRoot: File = generateSequence(
        File(System.getProperty("persona.repo.root") ?: System.getProperty("user.dir")),
    ) { it.parentFile }
        .first {
            File(it, "android/feature/settings/src/main/kotlin/persona/feature/settings/DeviceSettingsPages.kt").isFile
        }

    private val pages: String = File(
        repoRoot,
        "android/feature/settings/src/main/kotlin/persona/feature/settings/DeviceSettingsPages.kt",
    ).readText()

    private val state: String = File(
        repoRoot,
        "android/feature/settings/src/main/kotlin/persona/feature/settings/DeviceSettingsState.kt",
    ).readText()

    private val stringsEn: String = File(
        repoRoot,
        "android/feature/settings/src/main/res/values/strings.xml",
    ).readText()

    private val stringsZh: String = File(
        repoRoot,
        "android/feature/settings/src/main/res/values-zh/strings.xml",
    ).readText()

    private val stringsJa: String = File(
        repoRoot,
        "android/feature/settings/src/main/res/values-ja/strings.xml",
    ).readText()

    private val extensionsDoc: String = File(repoRoot, "docs/extensions/extensions.md").readText()

    private val androidDoc: String = File(repoRoot, "docs/android/android.md").readText()

    @Test fun settingsAlertLoadUpsertsItsSingleHubListAndNeverCallsDestructiveSync() {
        assertTrue(
            "the Extension alerts onLoaded hook must call ExtensionNotificationChannels.upsert with the single loaded list",
            pages.contains("ExtensionNotificationChannels.upsert(context.applicationContext, categories)"),
        )
        assertFalse(
            "DeviceSettingsPages must not call the destructive ExtensionNotificationChannels.sync with one hub's list; " +
                "deletion belongs to the all-hub union coordinator in HubService",
            pages.contains("ExtensionNotificationChannels.sync"),
        )
    }

    @Test fun lockedAlertRowAppendsTheLocalizedDisabledReasonToItsSecondaryLine() {
        assertTrue(
            "the state must map a can_disable=false category to the read-only config reason string",
            state.contains("R.string.settings_extension_alerts_reason_read_only"),
        )
        assertFalse(
            "the state must not reference the renamed-away required reason key",
            state.contains("settings_extension_alerts_reason_required"),
        )
        assertTrue(
            "the state must reuse the shared Saving word for an in-flight row",
            state.contains("R.string.settings_saving"),
        )
        assertTrue(
            "the state must give a scoped credential the owner-only reason",
            state.contains("R.string.settings_extension_alerts_reason_owner_only"),
        )
        assertTrue(
            "the row must ask ExtensionAlertsState for the localized disabled reason",
            pages.contains("alerts.disabledReason(category)"),
        )
        assertTrue(
            "the secondary line must compose the extension name with the reason through the row-subtitle format",
            pages.contains("R.string.settings_extension_alerts_row_subtitle"),
        )
    }

    @Test fun lockedReasonTellsTheReadOnlyConfigCauseInEveryLocaleAndNeverCallsTheAlertRequired() {
        // The key rename must be complete across the three locale files with identical key sets.
        for ((locale, xml, expectedText) in listOf(
            Triple("en", stringsEn, "Set in this assistant\\'s configuration file; change it there"),
            Triple("zh-Hans", stringsZh, "在这个助手的配置文件中设置，请到那里修改"),
            Triple("ja", stringsJa, "このアシスタントの設定ファイルで設定されているため、そこで変更してください"),
        )) {
            assertTrue(
                "$locale strings must define settings_extension_alerts_reason_read_only",
                xml.contains("name=\"settings_extension_alerts_reason_read_only\""),
            )
            assertTrue(
                "$locale strings must carry the corrected read-only config wording",
                xml.contains(expectedText),
            )
            assertFalse(
                "$locale strings must not keep the renamed required-reason key",
                xml.contains("settings_extension_alerts_reason_required"),
            )
        }
        // The false "required category" copy must be gone from every locale's values.
        assertFalse("en must not call the alert required", stringsEn.contains("This alert is required"))
        assertFalse("zh-Hans must not call the alert a required item", stringsZh.contains("这类提醒为必需项"))
        assertFalse("ja must not call the notification required", stringsJa.contains("この通知は必須のため"))
        // The KDoc and both docs must state the real server cause (read-only config/identity), not a required alert.
        assertTrue("the pages KDoc must explain can_disable=false as a read-only extension", pages.contains("read-only extension"))
        assertTrue("android.md must name the renamed read-only reason key", androidDoc.contains("settings_extension_alerts_reason_read_only"))
        assertTrue("extensions.md must name the renamed read-only reason key", extensionsDoc.contains("settings_extension_alerts_reason_read_only"))
        assertFalse(
            "android.md must not repeat the server-required can_disable=false claim",
            androidDoc.contains("server-required `can_disable=false`"),
        )
        assertFalse(
            "extensions.md must not repeat the required can_disable=false alert claim",
            extensionsDoc.contains("a required `can_disable=false` alert"),
        )
        assertFalse(
            "the docs must not reference the old required reason key",
            androidDoc.contains("settings_extension_alerts_reason_required") ||
                extensionsDoc.contains("settings_extension_alerts_reason_required"),
        )
    }

    @Test fun crossClientClaimsNameTheOpenSiblingPrsInsteadOfClaimingMergedParity() {
        // The KDoc must point at the still-open web/iOS sibling PRs and frame the wording as intended-to-share.
        assertTrue(
            "the DeviceSettingsPages KDoc must name the open web sibling PR #23142",
            pages.contains("#23142"),
        )
        assertTrue(
            "the DeviceSettingsPages KDoc must name the open iOS sibling PR #23141",
            pages.contains("#23141"),
        )
        assertTrue(
            "the KDoc must say the sibling slices are expected to adopt this PR's strings",
            pages.contains("expected to adopt"),
        )
        assertFalse(
            "the KDoc must not claim the reason wording is already shared with shipped web and Apple rows",
            pages.contains("the wording is shared with the web and Apple rows"),
        )

        // docs/extensions/extensions.md must carry the same accurate cross-client status.
        assertTrue(
            "extensions.md must cite the open web sibling PR #23142",
            extensionsDoc.contains("#23142"),
        )
        assertTrue(
            "extensions.md must cite the open iOS sibling PR #23141",
            extensionsDoc.contains("#23141"),
        )
        assertTrue(
            "extensions.md must state the web and iOS slices are still open sibling PRs",
            extensionsDoc.contains("still open sibling PRs"),
        )
        assertFalse(
            "extensions.md must not say Android already draws the same views as web and Apple",
            extensionsDoc.contains("draws the same two thin views as web and Apple"),
        )

        // The new :feature:settings -> :platform:notify edge must be in the Android module table.
        val settingsRow = androidDoc.lineSequence()
            .firstOrNull { it.startsWith("| `:feature:settings` |") }
        assertTrue("docs/android/android.md must have a :feature:settings module-table row", settingsRow != null)
        assertTrue(
            "the :feature:settings module-table row must list the new :platform:notify dependency",
            settingsRow!!.contains("`:platform:notify`"),
        )
    }
}
