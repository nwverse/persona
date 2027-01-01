import Foundation
import Testing
@testable import PersonaKit

struct PersonRefsTests {
    @Test func acceptsPlausibleHandlesAndRejectsCodeNoise() {
        #expect(PersonRefs.codePersonCandidate("alice_lin") == .init(query: "alice_lin"))
        #expect(PersonRefs.codePersonCandidate("octo-cat") == .init(query: "octo-cat"))
        #expect(PersonRefs.codePersonCandidate("@octocat") == .init(query: "@octocat"))
        #expect(PersonRefs.codePersonCandidate("alice.z") == .init(query: "alice.z"))
        #expect(PersonRefs.codePersonCandidate("alex.1024") == .init(query: "alex.1024"))

        let rejected = [
            "src/app.tsx",
            "README.md",
            "config.json",
            "a.b.c",
            "example.com.cn",
            "123456",
            "deadbeef123",
            "v1.2.3",
            "MAX_RETRIES",
            "HTTP_OK",
            "useState",
            "PathLinks",
            "return",
            "const",
            "localhost",
            "foo bar",
            "--flag",
            "a",
            "alice.",
            "alice_",
            "alice-",
            "alice..bob",
            "alice__bob",
            "alice--bob",
            String(repeating: "a", count: 45),
        ]
        for token in rejected {
            #expect(PersonRefs.codePersonCandidate(token) == nil, "expected \(token) to be rejected")
        }
    }

    @Test func parsesExplicitPersonaPersonHrefs() {
        #expect(
            PersonRefs.parsePersonaPersonHref("persona://person/github/octocat")
                == .init(query: "persona://person/github/octocat", source: "github")
        )
        #expect(
            PersonRefs.parsePersonaPersonHref("persona://person/lark/u_42")
                == .init(query: "persona://person/lark/u_42", source: "lark")
        )
        #expect(
            PersonRefs.parsePersonaPersonHref("persona://person/alice_lin")
                == .init(query: "alice_lin", source: nil)
        )
        #expect(
            PersonRefs.parsePersonaPersonHref("persona://person/lark/ou%5F123")
                == .init(query: "persona://person/lark/ou_123", source: "lark")
        )
        #expect(PersonRefs.parsePersonaPersonHref("https://github.com/octocat") == nil)
        #expect(PersonRefs.parsePersonaPersonHref("persona://open/todos") == nil)
    }

    @Test func findsPlainTextAtMentionsWithoutMatchingEmails() {
        let refs = PersonRefs.findTextPersonRefs("Ask @octocat and send mail to bob@example.com, cc @alice_lin.")
        #expect(refs.map(\.query) == ["@octocat", "@alice_lin"])
    }

    @Test func extractsCandidatesFromMarkdownSkippingCodeFencesAndIndentedBlocks() {
        let md = [
            "Please sync with `alice_lin`, @octocat, and [Carol](persona://person/lark/u_carol).",
            "Ignore `src/index.ts`, `useState`, and `return`.",
            "```ts",
            "const secret_user = '@inside_fence';",
            "const inline = `bob_fence`;",
            "```",
            "~~~",
            "@inside_tilde",
            "~~~",
            "    @inside_indented_block",
        ].joined(separator: "\n")

        #expect(PersonRefs.extractMarkdownPersonCandidates(md) == [
            "persona://person/lark/u_carol",
            "alice_lin",
            "@octocat",
        ])
    }

    @Test func rewritesMatchedCandidatesAndPreservesCodeCopyAndFileLinks() throws {
        let source = "Check `/work/a.md` with `alice_lin`, @octocat, [Carol](persona://person/lark/u_carol), and `make test`."
        let resolved: [String: String] = [
            "alice_lin": "Alice Lin",
            "@octocat": "The Octocat",
            "persona://person/lark/u_carol": "Carol Wu",
        ]

        // Simulate LinkedMarkdown order: PathMarkdown -> PersonMarkdown -> CodeCopyMarkdown.
        let pathStep = PathMarkdown(source).linked(plainCode: true, names: ["/work/a.md": "a.md"], marks: { _ in true }) { $0 == "/work/a.md" }.markdown
        let personStep = PersonMarkdown.linked(pathStep, resolved: resolved)
        let finalStep = CodeCopyMarkdown.linked(personStep.markdown)

        #expect(personStep.matched == Set(resolved.keys))
        #expect(finalStep.contains("[\(PersonRefs.pillMark)Alice Lin](\(try #require(PersonPillURL.make(query: "alice_lin")).absoluteString))"))
        #expect(finalStep.contains("[\(PersonRefs.pillMark)The Octocat](\(try #require(PersonPillURL.make(query: "@octocat")).absoluteString))"))
        #expect(finalStep.contains("[\(PersonRefs.pillMark)Carol Wu](\(try #require(PersonPillURL.make(query: "persona://person/lark/u_carol")).absoluteString))"))
        #expect(finalStep.contains("\(PathMarkdown.mark)a.md"))
        #expect(finalStep.contains("persona-copy:"))
        #expect(!finalStep.contains("`alice_lin`"))
    }

    @Test func personMarkdownSkipsFencedCodeMathFormulasAndUnmatchedTokens() {
        let source = [
            "Formula ![x^2](persona-math:x%5E2) and `unknown_user` with `alice_lin`.",
            "```swift",
            "let x = `alice_lin` // @alice_lin",
            "```",
        ].joined(separator: "\n")

        let res = PersonMarkdown.linked(source, resolved: ["alice_lin": "Alice Lin", "@alice_lin": "Alice Lin"])
        #expect(res.matched == ["alice_lin"])
        #expect(res.markdown.contains("![x^2](persona-math:x%5E2)"))
        #expect(res.markdown.contains("`unknown_user`"))
        #expect(res.markdown.contains("let x = `alice_lin` // @alice_lin"))
    }

    @Test func personPillURLRoundTrips() throws {
        for q in ["alice_lin", "@octocat", "persona://person/lark/ou_42"] {
            let url = try #require(PersonPillURL.make(query: q))
            #expect(PersonPillURL.parse(url) == q)
        }
        #expect(PersonPillURL.parse(try #require(URL(string: "https://example.com"))) == nil)
    }
}
