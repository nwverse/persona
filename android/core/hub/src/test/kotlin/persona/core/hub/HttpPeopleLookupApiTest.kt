package persona.core.hub

import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupActionKind
import persona.core.contracts.api.PeopleLookupPersonID
import persona.core.contracts.api.PeopleLookupUserID
import persona.core.contracts.generated.ExtensionID
import persona.core.contracts.generated.ExtensionPeopleLookupContributionID

class HttpPeopleLookupApiTest {
    private fun <T> withHub(block: suspend (MockWebServer, HttpPeopleLookupApi) -> T): T = runBlocking {
        MockWebServer().use { server ->
            server.start()
            val client = OkHttpClient()
            val api = HttpPeopleLookupApi(
                request = { path, method, body, _ ->
                    val target = server.url(path)
                    client.newCall(
                        Request.Builder()
                            .url(target)
                            .header("Accept-Language", "zh-Hans")
                            .method(method, body)
                            .build(),
                    ).execute()
                },
            )
            block(server, api)
        }
    }

    @Test fun callsStateResolveCardAvatarAndOpenChatEndpoints() = withHub { server, api ->
        server.enqueue(
            MockResponse().setBody(
                """{"available":true,"supports_sourceless_uri":true,"providers":[{"extension":"dir","contribution":"corp","name":"Directory","prefixes":["corp"]}]}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"matches":[{"query":"alice_chen","extension":"dir","contribution":"corp","id":"u_alice","name":"Alice Chen","handle":"alice_chen","avatar_url":"/api/v1/avatars/dir/a1","source_label":"Directory","has_card":true}]}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"found":true,"id":"u_alice","name":"Alice Chen","handle":"alice_chen","source_label":"Directory","card_fields":[{"label":"Department","value":"Engineering"}],"actions":[{"kind":"open_chat","label":"Message","messaging_source":"chat_src","user_id":"u_alice"},{"kind":"copy_id","label":"Copy handle","value":"alice_chen"},{"kind":"future_action","label":"Future"}]}""",
            ),
        )
        server.enqueue(MockResponse().setBody(okio.Buffer().write(byteArrayOf(1, 2, 3, 4))))
        server.enqueue(MockResponse().setBody("""{"conversation_id":"conv_42"}"""))

        val state = api.state()
        assertTrue(state.available)
        assertTrue(state.supportsSourcelessUri)
        assertEquals(1, state.providers.size)
        assertEquals(ExtensionID("dir"), state.providers.single().extension)
        assertEquals(ExtensionPeopleLookupContributionID("corp"), state.providers.single().contribution)
        val stateReq = server.takeRequest()
        assertEquals("GET", stateReq.method)
        assertEquals("/api/v1/people-lookup/state", stateReq.path)

        val matches = api.resolve(listOf("alice_chen"))
        assertEquals(1, matches.size)
        assertEquals("Alice Chen", matches.single().name)
        assertEquals(PeopleLookupPersonID("u_alice"), matches.single().id)
        assertEquals("/api/v1/avatars/dir/a1", matches.single().avatarUrl)
        val resolveReq = server.takeRequest()
        assertEquals("POST", resolveReq.method)
        assertEquals("/api/v1/people-lookup/resolve", resolveReq.path)
        assertEquals("""{"queries":["alice_chen"]}""", resolveReq.body.readUtf8())

        val card = api.card(ExtensionID("dir"), ExtensionPeopleLookupContributionID("corp"), PeopleLookupPersonID("u_alice"))
        assertTrue(card.found)
        assertEquals("Engineering", card.cardFields.single().value)
        assertEquals(PeopleLookupActionKind.OpenChat, card.actions[0].kind)
        assertEquals(MessagingSourceID("chat_src"), card.actions[0].messagingSource)
        assertEquals(PeopleLookupUserID("u_alice"), card.actions[0].userId)
        assertEquals(PeopleLookupActionKind.Unknown("future_action"), card.actions[2].kind)
        val cardReq = server.takeRequest()
        assertEquals("POST", cardReq.method)
        assertEquals("/api/v1/people-lookup/card", cardReq.path)
        assertEquals("zh-Hans", cardReq.getHeader("Accept-Language"))
        assertEquals("""{"extension":"dir","contribution":"corp","id":"u_alice"}""", cardReq.body.readUtf8())

        val bytes = api.avatar("/api/v1/avatars/dir/a1?size=64")
        assertArrayEquals(byteArrayOf(1, 2, 3, 4), bytes)
        val avatarReq = server.takeRequest()
        assertEquals("GET", avatarReq.method)
        assertEquals("/api/v1/avatars/dir/a1?size=64", avatarReq.path)

        val opened = api.openChat(MessagingSourceID("chat_src"), PeopleLookupUserID("u_alice"))
        assertEquals("conv_42", opened.conversationId)
        val chatReq = server.takeRequest()
        assertEquals("POST", chatReq.method)
        assertEquals("/api/v1/messaging/chat_src/users/u_alice/chat", chatReq.path)
    }

    @Test fun rejectsNonHubAvatarPaths() = withHub { _, api ->
        for (bad in listOf("https://evil.example/a.png", "//evil.example/api/v1/avatars/a/b", "/api/v1/other/a/b", "/api/v1/avatars/a/b#frag")) {
            try {
                api.avatar(bad)
                fail("Expected IllegalArgumentException for $bad")
            } catch (_: IllegalArgumentException) {
            }
        }
    }
}
