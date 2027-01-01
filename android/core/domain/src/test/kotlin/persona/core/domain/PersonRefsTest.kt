package persona.core.domain

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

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
            PersonCandidate(query = "u_99", source = null),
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
            PersonCandidate("github:octocat", "github"),
            PersonRefs.codePersonCandidate("github:octocat"),
        )
        assertEquals(
            PersonCandidate("gh:octo-cat", "gh"),
            PersonRefs.codePersonCandidate("gh:octo-cat"),
        )
        assertEquals(
            PersonCandidate("gh:octocat", "gh"),
            PersonRefs.codePersonCandidate("GH:@octocat"),
        )
        assertEquals(
            PersonCandidate("lark:alice_chen", "lark"),
            PersonRefs.codePersonCandidate("lark:alice_chen"),
        )
        assertEquals(
            PersonCandidate("feishu:ou_12345", "feishu"),
            PersonRefs.codePersonCandidate("feishu:ou_12345"),
        )
        assertEquals(
            PersonCandidate("larkx:alice.42", "larkx"),
            PersonRefs.codePersonCandidate("larkx:alice.42"),
        )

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
            assertNull("Expected '$token' to be rejected", PersonRefs.codePersonCandidate(token))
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
            Ask `morganlin`, `taylor.1024`, `github:octocat`, `lark:bob_li`, @alice_chen and [Bob](persona://person/lark/ou_bob).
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

        val candidates = PersonRefs.extractMarkdownCandidates(md)
        assertEquals(
            listOf(
                "persona://person/lark/ou_bob",
                "morganlin",
                "taylor.1024",
                "github:octocat",
                "lark:bob_li",
                "@alice_chen",
            ),
            candidates,
        )
        assertTrue(candidates.none { "fenced" in it || "tilde" in it })
    }
}
