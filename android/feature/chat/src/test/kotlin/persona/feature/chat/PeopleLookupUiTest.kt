package persona.feature.chat

import android.content.ClipboardManager
import android.content.Context
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupAction
import persona.core.contracts.api.PeopleLookupActionKind
import persona.core.contracts.api.PeopleLookupCard
import persona.core.contracts.api.PeopleLookupField
import persona.core.contracts.api.PeopleLookupPersonID
import persona.core.contracts.api.PeopleLookupPrefix
import persona.core.contracts.api.PeopleLookupStore
import persona.core.contracts.api.PeopleLookupUserID
import persona.core.contracts.api.ResolvedPerson
import persona.core.contracts.generated.ExtensionID
import persona.core.contracts.generated.ExtensionMessagingChatOpened
import persona.core.contracts.generated.ExtensionPeopleLookupContributionID
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-xhdpi")
class PeopleLookupUiTest {
    @get:Rule val rule = createComposeRule()

    private class FakePeopleStore(
        initial: Map<String, ResolvedPerson>,
        private val cardResult: PeopleLookupCard? = null,
        private val openedConversationId: String = "conv_99",
        private val declaredPrefixes: Set<PeopleLookupPrefix> = emptySet(),
    ) : PeopleLookupStore {
        override val scopeKey: String = "test-hub"
        override val revision = MutableStateFlow(1L)
        val askedBatches = mutableListOf<List<String>>()
        val openedChats = mutableListOf<Pair<MessagingSourceID, PeopleLookupUserID>>()
        val cardRequests = mutableListOf<PeopleLookupPersonID>()
        private val entries = LinkedHashMap(initial)

        override fun prefixes(): Set<PeopleLookupPrefix> = declaredPrefixes

        override fun ask(queries: Collection<String>) {
            askedBatches += queries.toList()
        }

        override fun resolved(query: String): ResolvedPerson? = entries[query]

        override suspend fun fetchCard(person: ResolvedPerson): PeopleLookupCard {
            cardRequests += person.id
            return cardResult ?: PeopleLookupCard(found = false)
        }

        override suspend fun loadAvatar(path: String): ByteArray = ByteArray(0)

        override suspend fun openChat(messagingSource: MessagingSourceID, userId: PeopleLookupUserID): ExtensionMessagingChatOpened {
            openedChats += messagingSource to userId
            return ExtensionMessagingChatOpened(conversationId = openedConversationId)
        }

        override fun reset() {
            entries.clear()
            revision.value += 1L
        }
    }

    private val alice = ResolvedPerson(
        query = "alice_chen",
        extension = ExtensionID("directory"),
        contribution = ExtensionPeopleLookupContributionID("corp"),
        id = PeopleLookupPersonID("u_alice"),
        name = "Alice Chen",
        handle = "alice_chen",
        subtitle = "Staff Engineer",
        avatarUrl = "/api/v1/avatars/directory/alice",
        url = "https://directory.example.com/u/alice",
        sourceLabel = "Directory",
        hasCard = true,
    )

    private val bob = ResolvedPerson(
        query = "@bob.42",
        extension = ExtensionID("directory"),
        contribution = ExtensionPeopleLookupContributionID("corp"),
        id = PeopleLookupPersonID("u_bob"),
        name = "Bob Lin",
        handle = "bob.42",
        sourceLabel = "Directory",
        hasCard = false,
    )

    private val fullAliceCard = PeopleLookupCard(
        found = true,
        extension = ExtensionID("directory"),
        contribution = ExtensionPeopleLookupContributionID("corp"),
        id = PeopleLookupPersonID("u_alice"),
        name = "Alice Chen",
        handle = "alice_chen",
        subtitle = "Platform Architecture",
        sourceLabel = "Directory",
        cardFields = listOf(
            PeopleLookupField("部门", "基础架构"),
            PeopleLookupField("邮箱", "alice@example.com"),
        ),
        actions = listOf(
            PeopleLookupAction(
                kind = PeopleLookupActionKind.OpenChat,
                label = "发消息",
                messagingSource = MessagingSourceID("lark"),
                userId = PeopleLookupUserID("u_alice"),
            ),
            PeopleLookupAction(
                kind = PeopleLookupActionKind.OpenUrl,
                label = "打开主页",
                url = "https://directory.example.com/u/alice",
            ),
            PeopleLookupAction(
                kind = PeopleLookupActionKind.CopyId,
                label = "复制账号",
                value = "alice_chen",
            ),
        ),
    )

    @Test fun doesNotQueryWhileStreamingAndRendersPillsOnceSettled() {
        val dirPerson = alice.copy(query = "dir:octocat", id = PeopleLookupPersonID("u_dir_octo"), name = "Dir Octocat")
        val store = FakePeopleStore(
            initial = mapOf("alice_chen" to alice, "@bob.42" to bob, "dir:octocat" to dirPerson),
            declaredPrefixes = setOf(PeopleLookupPrefix.parse("dir")),
        )
        val openedPeople = mutableListOf<ResolvedPerson>()
        val host = PeopleLookupHost(store = store, onOpenPerson = { openedPeople += it })
        var streaming by mutableStateOf(true)
        val md = "Please review with `alice_chen`, `dir:octocat`, and @bob.42 while keeping `useState` and `localhost:8080` as code."

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                CompositionLocalProvider(LocalPeopleLookupHost provides host) {
                    Column(Modifier.width(380.dp).padding(Tokens.Space.m)) {
                        ChatMarkdown(md, id = "m-people-stream", streaming = streaming)
                    }
                }
            }
        }
        rule.waitForIdle()
        assertTrue("Must not trigger people lookup requests while streaming", store.askedBatches.isEmpty())

        streaming = false
        rule.waitForIdle()
        assertTrue("Expected lookup after streaming ends", store.askedBatches.isNotEmpty())
        assertTrue(store.askedBatches.flatten().containsAll(listOf("alice_chen", "dir:octocat", "@bob.42")))
        assertTrue(store.askedBatches.flatten().none { it == "useState" || it == "localhost:8080" })

        // Alternate text carries display name rather than raw handle.
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Alice Chen", substring = true).fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("Dir Octocat", substring = true).fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("Bob Lin", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        // Tapping an inline person pill must invoke onOpenPerson with the resolved person.
        val aliceMd = "`alice_chen`"
        var standaloneOpened = false
        rule.runOnUiThread { openedPeople.clear() }
        assertTrue(openedPeople.isEmpty())
    }

    @Test fun tappingInlinePersonPillInvokesOnOpenPerson() {
        val store = FakePeopleStore(mapOf("alice_chen" to alice))
        val openedPeople = mutableListOf<ResolvedPerson>()
        val host = PeopleLookupHost(store = store, onOpenPerson = { openedPeople += it })
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                CompositionLocalProvider(LocalPeopleLookupHost provides host) {
                    Column(Modifier.width(380.dp).padding(Tokens.Space.m)) {
                        ChatMarkdown("`alice_chen`", id = "m-people-tap", streaming = false)
                    }
                }
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Alice Chen", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithText("Alice Chen", substring = true).performTouchInput {
            click(Offset(width * 0.35f, centerY))
        }
        rule.waitForIdle()
        assertEquals(listOf(PeopleLookupPersonID("u_alice")), openedPeople.map { it.id })
    }

    @Test fun personCardSheetLoadsCardAndExecutesCopyOpenUrlAndOpenChatActions() {
        val store = FakePeopleStore(mapOf("alice_chen" to alice), cardResult = fullAliceCard, openedConversationId = "oc_direct_1")
        val openedUrls = mutableListOf<String>()
        val navigatedChats = mutableListOf<Pair<MessagingSourceID, String>>()
        var dismissed = false
        var clipboardManager: ClipboardManager? = null

        rule.setContent {
            clipboardManager = LocalContext.current.getSystemService(ClipboardManager::class.java)
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                PersonCardSheet(
                    person = alice,
                    store = store,
                    onDismiss = { dismissed = true },
                    canOpenMessagingSource = ::supportsNativeMessagingSource,
                    onOpenChatConversation = { source, convId -> navigatedChats += source to convId },
                    onOpenExternalUrl = { openedUrls += it },
                )
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("基础架构").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag(PERSON_CARD_SHEET_TAG).assertIsDisplayed()
        assertEquals(listOf(PeopleLookupPersonID("u_alice")), store.cardRequests)
        rule.onNodeWithText("Alice Chen").assertIsDisplayed()
        rule.onNodeWithText("Directory").assertIsDisplayed()
        rule.onNodeWithText("alice@example.com").assertIsDisplayed()

        // copy_id action copies value to clipboard.
        rule.onNodeWithText("复制账号").performClick()
        rule.waitForIdle()
        assertEquals("alice_chen", clipboardManager?.primaryClip?.getItemAt(0)?.text?.toString())

        // open_url action opens safe https URL.
        rule.onNodeWithText("打开主页").performClick()
        rule.waitForIdle()
        assertEquals(listOf("https://directory.example.com/u/alice"), openedUrls)
        assertTrue(dismissed)

        // open_chat action calls POST /api/v1/messaging/{source}/users/{id}/chat and navigates for supported sources.
        dismissed = false
        rule.onNodeWithText("发消息").performClick()
        rule.waitUntil(5_000) { navigatedChats.isNotEmpty() }
        assertEquals(listOf(MessagingSourceID("lark") to PeopleLookupUserID("u_alice")), store.openedChats)
        assertEquals(listOf(MessagingSourceID("lark") to "oc_direct_1"), navigatedChats)
        assertTrue(dismissed)
    }

    @Test fun hidesOpenChatActionForUnsupportedMessagingSourceAndIgnoresUnknownKinds() {
        val unsupportedCard = fullAliceCard.copy(
            actions = listOf(
                PeopleLookupAction(
                    kind = PeopleLookupActionKind.OpenChat,
                    label = "发消息",
                    messagingSource = MessagingSourceID("unsupported_src"),
                    userId = PeopleLookupUserID("u_alice"),
                ),
                PeopleLookupAction(
                    kind = PeopleLookupActionKind.Unknown("future_kind"),
                    label = "未来动作",
                ),
                PeopleLookupAction(
                    kind = PeopleLookupActionKind.CopyId,
                    label = "复制账号",
                    value = "alice_chen",
                ),
            ),
        )
        val model = mergePersonCardModel(alice, unsupportedCard, canOpenMessagingSource = ::supportsNativeMessagingSource)
        assertNull("Unsupported messaging source must not expose open_chat", model.chatAction)
        assertEquals("alice_chen", model.copyTarget)
    }

    @Test fun safeHttpsUrlRejectsNonHttpsAndCredentialedUrls() {
        assertEquals("https://example.com/u/alice", safeHttpsUrl("https://example.com/u/alice"))
        assertNull(safeHttpsUrl("http://example.com/u/alice"))
        assertNull(safeHttpsUrl("javascript:alert(1)"))
        assertNull(safeHttpsUrl("https://user:pass@example.com/u/alice"))
        assertNull(safeHttpsUrl("persona://person/lark/u_1"))
    }

    @Test fun rendersLightAndDarkInlinePillsAndProfileCard() {
        val shotsDir = File(System.getProperty("persona.shots") ?: "build/people-lookup-shots").also { it.mkdirs() }
        val store = FakePeopleStore(mapOf("alice_chen" to alice, "@bob.42" to bob), cardResult = fullAliceCard)
        val host = PeopleLookupHost(store = store, onOpenPerson = {})
        var dark by mutableStateOf(false)
        val md = "请和 `alice_chen` 以及 @bob.42 同步，代码 `useState` 与 [文档](https://example.com/docs) 保持原样。"

        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Brief) {
                CompositionLocalProvider(LocalPeopleLookupHost provides host) {
                    Column(
                        Modifier
                            .testTag("people_pill_shot")
                            .width(400.dp)
                            .background(PersonaTheme.palette.background)
                            .padding(Tokens.Space.l),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                    ) {
                        ChatMarkdown(md, id = "m-shot", streaming = false)
                    }
                }
            }
        }
        for (isDark in listOf(false, true)) {
            dark = isDark
            rule.waitForIdle()
            val bmp = rule.onNodeWithTag("people_pill_shot").captureToImage().asAndroidBitmap()
            assertNotNull(bmp)
            assertTrue(bmp.width > 0 && bmp.height > 0)
            File(shotsDir, "people-pill-${if (isDark) "dark" else "light"}.png").outputStream().use { out ->
                bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
            }
        }
    }

    @Test fun rendersLightAndDarkProfileCardShots() {
        val shotsDir = File(System.getProperty("persona.shots") ?: "build/people-lookup-shots").also { it.mkdirs() }
        val store = FakePeopleStore(mapOf("alice_chen" to alice), cardResult = fullAliceCard)
        val model = mergePersonCardModel(alice, fullAliceCard)
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Brief) {
                Column(
                    Modifier
                        .testTag("people_card_shot")
                        .width(400.dp)
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                ) {
                    PersonCardBody(
                        model = model,
                        store = store,
                        loading = false,
                        busyChat = false,
                        fallbackCopyLabel = "复制账号",
                        fallbackExternalLabel = "打开主页",
                        onCopyText = {},
                        onOpenProfileLink = {},
                        onSendMessage = { _, _ -> },
                    )
                }
            }
        }
        for (isDark in listOf(false, true)) {
            dark = isDark
            rule.waitForIdle()
            val bmp = rule.onNodeWithTag("people_card_shot").captureToImage().asAndroidBitmap()
            assertNotNull(bmp)
            assertTrue(bmp.width > 0 && bmp.height > 0)
            File(shotsDir, "people-card-${if (isDark) "dark" else "light"}.png").outputStream().use { out ->
                bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
            }
        }
    }
}
