package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File

/**
 * Light and dark Robolectric screenshots for #41220 read-only cards at 360dp phone width and 2.0x font scale,
 * in English and Chinese (written outside the repository when `-Dpersona.shots` is set).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h900dp-xhdpi", application = QuestionTestApplication::class)
class CardToReadShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun outDir(): File = File(
        System.getProperty("persona.shots")
            ?: System.getenv("PERSONA_SHOTS")
            ?: "build/shots-41220-card-to-read",
    ).also { it.mkdirs() }

    private fun save(name: String) {
        rule.waitForIdle()
        val bmp = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
        File(outDir(), "$name.png").outputStream().use {
            assertTrue(bmp.compress(Bitmap.CompressFormat.PNG, 100, it))
        }
    }

    private val commandCard = Interaction(
        id = "ix_cmd",
        machineId = "box",
        sessionId = "s1",
        kind = "permission",
        toolName = "Bash",
        toolInput = buildJsonObject {
            put(
                "command",
                listOf(
                    "git fetch origin main --prune &&",
                    "git diff --stat origin/main..HEAD &&",
                    "./gradlew :feature:chat:testDebugUnitTest --tests '*CardToRead*' &&",
                    "python3 scripts/app/android_i18n_check.py &&",
                    "python3 scripts/privacy_check.py --range origin/main..HEAD",
                ).joinToString("\n"),
            )
            put("description", "Verify branch diff and run Android unit tests")
        },
        terminalOnly = true,
        answerIn = "orca",
    )

    private val longPlanCard = Interaction(
        id = "ix_plan",
        machineId = "box",
        sessionId = "s1",
        kind = "plan",
        plan = listOf(
            "## Rollout plan",
            "1. Decode `terminal_only` and `answer_in` on `Interaction` in `core:contracts`, keeping older hubs and cached snapshots backward compatible.",
            "2. Block all answer paths in `AnswerBuilder`, `ChatTaps`, notifications, shortcuts, and agent list cards.",
            "3. Show read-only cards with full plan viewing, expandable long commands, all questions and choices, and selectable text.",
            "4. Keep Stop available where the chat supports interrupt without squeezing the guidance line.",
            "5. Verify light and dark screenshots at phone width and max font scale.",
        ).joinToString("\n\n"),
        terminalOnly = true,
        answerIn = "orca",
    )

    private val threeQuestionsCard = Interaction(
        id = "ix_q3",
        machineId = "box",
        sessionId = "s1",
        kind = "question",
        canCancel = true,
        questions = listOf(
            Question(
                question = listOf(
                    "1. Which target environment should receive this build?",
                    "• Staging (Recommended) — Preview cluster with synthetic test data",
                    "• Production — Live rollout after canary verification",
                    "",
                    "2. Run schema migrations before restarting workers?",
                    "• Yes — Apply pending migrations automatically",
                    "• No — Skip migrations for this deploy",
                    "",
                    "3. Where should the release summary be posted?",
                    "• Team channel",
                    "• Silent (no announcement)",
                ).joinToString("\n"),
                options = emptyList(),
            ),
        ),
        terminalOnly = true,
        answerIn = "orca",
    )

    private fun commandCardFor(lang: String) = if (lang == "zh") {
        commandCard.copy(
            toolInput = buildJsonObject {
                put(
                    "command",
                    listOf(
                        "git fetch origin main --prune &&",
                        "git diff --stat origin/main..HEAD &&",
                        "./gradlew :feature:chat:testDebugUnitTest --tests '*CardToRead*' &&",
                        "python3 scripts/app/android_i18n_check.py &&",
                        "python3 scripts/privacy_check.py --range origin/main..HEAD",
                    ).joinToString("\n"),
                )
                put("description", "核对分支改动并运行 Android 单元测试")
            },
        )
    } else commandCard

    private fun planCardFor(lang: String) = if (lang == "zh") {
        longPlanCard.copy(
            plan = listOf(
                "## 发布计划",
                "1. 在 `core:contracts` 中解码 `Interaction` 的 `terminal_only` 和 `answer_in`，保持旧版服务器与本地缓存向后兼容。",
                "2. 在 `AnswerBuilder`、`ChatTaps`、通知、快捷方式与 Agent 列表卡片中屏蔽全部回答入口。",
                "3. 渲染只读卡片，支持查看完整计划、展开长命令、展示全部问题和选项，以及长按选择和复制文字。",
                "4. 在支持打断的会话上保留「停止」按钮，且不挤压底部说明文字。",
            ).joinToString("\n\n"),
        )
    } else longPlanCard

    private fun threeQuestionsCardFor(lang: String) = if (lang == "zh") {
        threeQuestionsCard.copy(
            questions = listOf(
                Question(
                    question = listOf(
                        "1. 本次构建部署到哪个目标环境？",
                        "• 预发环境（推荐） — 使用模拟数据的预览集群",
                        "• 生产环境 — 灰度验证通过后正式发布",
                        "",
                        "2. 重启工作进程前是否先执行数据库迁移？",
                        "• 是 — 自动执行待运行的迁移脚本",
                        "• 否 — 本次发布跳过迁移",
                        "",
                        "3. 发布摘要发到哪里？",
                        "• 团队频道",
                        "• 静默发布（不发通知）",
                    ).joinToString("\n"),
                    options = emptyList(),
                ),
            ),
        )
    } else threeQuestionsCard

    private fun captureSuite(lang: String) {
        val cmd = commandCardFor(lang)
        val plan = planCardFor(lang)
        val q3 = threeQuestionsCardFor(lang)
        var dark by mutableStateOf(false)
        var card by mutableStateOf(cmd)
        var fontScale by mutableFloatStateOf(1f)
        var maxHeightDp by mutableStateOf(640.dp)

        rule.setContent {
            val baseDensity = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides Density(baseDensity.density, fontScale)) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                    Box(
                        Modifier
                            .width(360.dp)
                            .background(PersonaTheme.palette.background)
                            .padding(Tokens.Space.m)
                            .testTag("shot"),
                    ) {
                        Column(Modifier.fillMaxWidth()) {
                            InteractionPanel(
                                requests = listOf(card),
                                machine = null,
                                maxHeight = maxHeightDp,
                                busyId = null,
                                uncertainIds = emptySet(),
                                onResolve = { _, _ -> },
                                onTerminal = null,
                                onOverlay = {},
                                stopFor = { {} },
                            )
                        }
                    }
                }
            }
        }

        for ((themeName, isDark) in listOf("light" to false, "dark" to true)) {
            rule.runOnUiThread {
                dark = isDark
                fontScale = 1f
                maxHeightDp = 640.dp
                card = cmd
            }
            save("card-to-read-${lang}-${themeName}-command")

            // Expanded command
            rule.onNodeWithTag("card-to-read-command-toggle").performClick()
            save("card-to-read-${lang}-${themeName}-command-expanded")
            rule.onNodeWithTag("card-to-read-command-toggle").performClick()

            // Long plan in dock
            rule.runOnUiThread { card = plan }
            save("card-to-read-${lang}-${themeName}-plan")

            // Three questions
            rule.runOnUiThread { card = q3 }
            save("card-to-read-${lang}-${themeName}-three-questions")
        }

        // Largest font size (2.0x) at 360dp phone width, light & dark, with Stop button visible.
        for ((themeName, isDark) in listOf("light" to false, "dark" to true)) {
            rule.runOnUiThread {
                dark = isDark
                fontScale = 2.0f
                maxHeightDp = 760.dp
                card = cmd
            }
            save("card-to-read-${lang}-${themeName}-command-font2x")
            rule.runOnUiThread { card = q3 }
            save("card-to-read-${lang}-${themeName}-three-questions-font2x")
        }
    }

    @Test fun captureEnglishShots() = captureSuite("en")

    @Config(sdk = [35], qualifiers = "zh-w360dp-h900dp-xhdpi", application = QuestionTestApplication::class)
    @Test fun captureChineseShots() = captureSuite("zh")
}
