package persona.core.domain

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.PeopleLookupPrefix
import java.io.File

class PersonRefsTest {
    @Test fun parsesExplicitPersonaPersonUris() {
        assertEquals(
            PersonCandidate(query = "persona://person/lark/ou_12345", source = "lark"),
            PersonRefs.parsePersonaPersonHref("persona://person/lark/ou_12345"),
        )
        assertEquals(
            PersonCandidate(query = "persona://person/github/alice-dev", source = "github"),
            PersonRefs.parsePersonaPersonHref("  PERSONA://PERSON/GitHub/alice-dev "),
        )
        assertEquals(
            PersonCandidate(query = "persona://person/u_99", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/u_99"),
        )
        assertEquals(
            PersonCandidate(query = "persona://person/dir/alice+ops", source = "dir"),
            PersonRefs.parsePersonaPersonHref("persona://person/dir/alice+ops"),
        )
        assertNull(PersonRefs.parsePersonaPersonHref("https://example.com/person/alice"))
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/"))
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/a/b/c"))
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/lark/bad%0Aid"))
    }

    @Test fun enforces128CodePointBoundsOnPersonaPersonUrisWithLegacySourcelessFallback() {
        // Source-less: parsed up to 128-code-point bare ID so older hubs (bare-ID fallback in
        // PeopleLookupRepository.resolveBatch) can still resolve 112..128-code-point IDs, while
        // newer hubs skip > 128-code-point wire URIs per item in resolveBatch.
        val maxSourcelessModernId = "a".repeat(111)
        assertEquals(
            PersonCandidate(query = "persona://person/$maxSourcelessModernId", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/$maxSourcelessModernId"),
        )
        val longId120 = "u".repeat(120)
        assertEquals(
            PersonCandidate(query = "persona://person/$longId120", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/$longId120"),
        )
        val maxBareId128 = "u".repeat(128)
        assertEquals(
            PersonCandidate(query = "persona://person/$maxBareId128", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/$maxBareId128"),
        )
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/${"u".repeat(129)}"))

        // Source-scoped: "persona://person/github/" is 24 code points -> max id is 104 (24 + 104 = 128).
        val maxGithubId = "b".repeat(104)
        assertEquals(
            PersonCandidate(query = "persona://person/github/$maxGithubId", source = "github"),
            PersonRefs.parsePersonaPersonHref("persona://person/github/$maxGithubId"),
        )
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/github/${"b".repeat(105)}"))
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/lark/$longId120"))

        // Supplementary Unicode code points count as 1 code point each (matching Go utf8.RuneCountInString).
        val maxAstralId = "\uD83D\uDE00".repeat(128)
        assertEquals(
            PersonCandidate(query = "persona://person/$maxAstralId", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/$maxAstralId"),
        )
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/${"\uD83D\uDE00".repeat(129)}"))

        // Percent-encoded UTF-8 up to worst-case 128 * 12 = 1536 raw ASCII chars decodes before checking 128 code points.
        val encodedFits = "%E2%82%AC".repeat(50)
        assertEquals(
            PersonCandidate(query = "persona://person/${"\u20AC".repeat(50)}", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/$encodedFits"),
        )
        val encodedMaxAstral = "%F0%9F%98%80".repeat(128)
        assertEquals(
            PersonCandidate(query = "persona://person/$maxAstralId", source = null),
            PersonRefs.parsePersonaPersonHref("persona://person/$encodedMaxAstral"),
        )
        assertNull(PersonRefs.parsePersonaPersonHref("persona://person/${"%F0%9F%98%80".repeat(129)}"))

        // Markdown batch extraction skips overlong links (> 128 bare for source-less, > 128 full for scoped)
        // while keeping 120-code-point source-less URIs reachable for resolveBatch and valid siblings intact.
        val md = "[TooLong129](persona://person/${"u".repeat(129)}) [TooLongScoped](persona://person/lark/$longId120) " +
            "[Legacy120](persona://person/$longId120) [Valid](persona://person/alice_chen) and `bob_li`."
        assertEquals(
            listOf("persona://person/$longId120", "persona://person/alice_chen", "bob_li"),
            PersonRefs.extractMarkdownCandidates(md),
        )
    }

    @Test fun extractsValidInlineCodeHandlesAndRejectsCodeNoise() {
        assertEquals(PersonCandidate("morganlin"), PersonRefs.codePersonCandidate("morganlin"))
        assertEquals(PersonCandidate("taylor.1024"), PersonRefs.codePersonCandidate("taylor.1024"))
        assertEquals(PersonCandidate("alice_chen"), PersonRefs.codePersonCandidate("alice_chen"))
        assertEquals(PersonCandidate("@alice_chen"), PersonRefs.codePersonCandidate("@alice_chen"))
        assertEquals(PersonCandidate("@AliceChen"), PersonRefs.codePersonCandidate("@AliceChen"))
        assertEquals(
            PersonCandidate("persona://person/lark/u_42", "lark"),
            PersonRefs.codePersonCandidate("persona://person/lark/u_42"),
        )
        assertEquals(
            PersonCandidate("persona://person/octocat", null),
            PersonRefs.codePersonCandidate("persona://person/octocat"),
        )
        // Without provider-declared prefixes, `<prefix>:<id>` shorthands stay rejected (fail closed).
        assertNull(PersonRefs.codePersonCandidate("github:octocat"))
        assertNull(PersonRefs.codePersonCandidate("dir:alice_chen"))

        // With provider-declared prefixes (including third-party prefixes like `dir`), `<prefix>:<id>` is accepted.
        val declared = setOf(
            PeopleLookupPrefix.parse("github"),
            PeopleLookupPrefix.parse("gh"),
            PeopleLookupPrefix.parse("dir"),
        )
        assertEquals(
            PersonCandidate("github:octocat", "github"),
            PersonRefs.codePersonCandidate("github:octocat", declared),
        )
        assertEquals(
            PersonCandidate("gh:octo-cat", "gh"),
            PersonRefs.codePersonCandidate("gh:octo-cat", declared),
        )
        assertEquals(
            PersonCandidate("gh:octocat", "gh"),
            PersonRefs.codePersonCandidate("GH:@octocat", declared),
        )
        assertEquals(
            PersonCandidate("dir:alice.42", "dir"),
            PersonRefs.codePersonCandidate("dir:alice.42", declared),
        )
        assertNull(PersonRefs.codePersonCandidate("other:alice", declared))

        // Rejected noise: paths, multi-dot domains, file extensions, numbers, hashes, versions, constants, camel/PascalCase, stopwords, too long, key:val/host:port.
        val rejected = listOf(
            "",
            "a",
            "a".repeat(41),
            "src/main/App.kt",
            "/tmp/alice",
            "a.b.c",
            "mail.example.com",
            "README.md",
            "app.ts",
            "service.go",
            "photo.png",
            "123456",
            "deadbeef",
            "a1b2c3d4e5f60718293a",
            "v1.2.3",
            "MAX_RETRIES",
            "HTTP_OK",
            "useState",
            "PathLinks",
            "return",
            "kotlin",
            "localhost",
            "localhost:8080",
            "http://example.com",
            "https://github.com/octocat",
            "C:\\Users\\alice",
            "a:b",
            "foo:bar",
            "type:string",
            "github:a",
            "github:-bad",
            "github:bad-",
            "github:a..b",
            "github:foo/bar",
            "android",
            "alice.",
            "alice_",
            "alice-",
            "alice..bob",
            "alice__bob",
            "alice--bob",
            "foo bar",
            "--flag",
            "a=b",
        )
        for (token in rejected) {
            assertNull("Expected '$token' to be rejected", PersonRefs.codePersonCandidate(token, declared))
        }
    }

    @Test fun findsPlainTextAtMentionsWithoutMatchingEmailsOrTrailingPunctuation() {
        val text = "CC @alice_chen. and @bob.42, email me@example.com, ignore @true and @README.md!"
        val refs = PersonRefs.findTextPersonRefs(text)
        assertEquals(listOf("@alice_chen", "@bob.42"), refs.map { it.query })
        assertEquals(listOf("@alice_chen", "@bob.42"), refs.map { text.substring(it.start, it.end) })
    }

    @Test fun extractsMarkdownCandidatesAndSkipsFencedCodeBlocks() {
        val md = """
            Ask `morganlin`, `taylor.1024`, `github:octocat`, `dir:bob_li`, `unknown:charlie`, @alice_chen, [Dana](persona://person/dana) and [Bob](persona://person/lark/ou_bob).
            Also ignore `useState`, `README.md`, `MAX_RETRIES`, `deadbeef`, `a.b.c`, `12345`, `kotlin`, `localhost:8080`, `type:string`.

            ```kotlin
            val ignored = "@fenced_user"
            val other = `fenced_handle`
            val uri = "persona://person/lark/ou_fenced"
            ```

            ~~~sh
            echo @tilde_fenced
            ~~~

            Duplicate `morganlin` and @alice_chen should be deduplicated.
        """.trimIndent()

        val candidates = PersonRefs.extractMarkdownCandidates(
            md,
            setOf(PeopleLookupPrefix.parse("github"), PeopleLookupPrefix.parse("dir")),
        )
        assertEquals(
            listOf(
                "persona://person/dana",
                "persona://person/lark/ou_bob",
                "morganlin",
                "taylor.1024",
                "github:octocat",
                "dir:bob_li",
                "@alice_chen",
            ),
            candidates,
        )
        assertTrue(candidates.none { "fenced" in it || "tilde" in it })
    }

    @Test fun peopleLookupPrefixParsesCanonicalValuesAndRejectsInvalidOnes() {
        assertEquals("dir", PeopleLookupPrefix.parse(" Dir ").raw)
        assertEquals("my_ext-1", PeopleLookupPrefix.parse("MY_EXT-1").raw)
        assertNull(PeopleLookupPrefix.parseOrNull(""))
        assertNull(PeopleLookupPrefix.parseOrNull("   "))
        assertNull(PeopleLookupPrefix.parseOrNull("-leading"))
        assertNull(PeopleLookupPrefix.parseOrNull("bad prefix"))
        assertNull(PeopleLookupPrefix.parseOrNull("a".repeat(33)))
    }

    private fun fixtureFile(): File {
        System.getProperty("persona.repo.root")?.let { root ->
            val candidate = File(root, "spec/fixtures/people-lookup-bounds/cases.json")
            if (candidate.isFile) return candidate
        }
        var dir: File? = File(System.getProperty("user.dir")).canonicalFile
        while (dir != null) {
            val candidate = File(dir, "spec/fixtures/people-lookup-bounds/cases.json")
            if (candidate.isFile) return candidate
            dir = dir.parentFile
        }
        error("Unable to locate spec/fixtures/people-lookup-bounds/cases.json")
    }

    private fun expandFixtureString(el: JsonElement): String = when (el) {
        is JsonPrimitive -> el.content
        is JsonObject -> el.getValue("prefix").jsonPrimitive.content +
            el.getValue("repeat").jsonPrimitive.content.repeat(el.getValue("count").jsonPrimitive.int)
        else -> error("Unexpected fixture string element: $el")
    }

    @Test fun replaysSharedPeopleLookupBoundsParseHrefFixtures() {
        val root = JsonCodec.parseToJsonElement(fixtureFile().readText()).jsonObject
        assertEquals(1, root.getValue("version").jsonPrimitive.int)
        val cases = root.getValue("parse_href_cases").jsonArray
        assertTrue(cases.isNotEmpty())
        for (el in cases) {
            val tc = el.jsonObject
            val name = tc.getValue("name").jsonPrimitive.content
            val href = expandFixtureString(tc.getValue("input").jsonObject.getValue("href"))
            val expectedEl = tc.getValue("expected")
            val expected = if (expectedEl is JsonNull) {
                null
            } else {
                val obj = expectedEl.jsonObject
                PersonCandidate(
                    query = expandFixtureString(obj.getValue("query")),
                    source = obj["source"]?.jsonPrimitive?.contentOrNull,
                )
            }
            assertEquals("Fixture case '$name'", expected, PersonRefs.parsePersonaPersonHref(href))
        }
    }
}
