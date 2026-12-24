import Foundation
import PersonaKit
import PersonaWire
import Testing
import UIKit
@testable import Persona

/// The hair space `CJKEmphasis` puts beside a bold it opens or closes next to CJK text (#39811) is only parsed: a copy, a
/// selection's copy, a search and read-aloud all take the words as written.
@MainActor
struct CJKBoldGapTests {
    /// Bold that ends after a bracket whose partner is inside it, right before a Chinese letter: it needs the gap.
    static let reply = "而**第三个通道（编号 B2）**的问题集中在三处"
    static let words = "而第三个通道（编号 B2）的问题集中在三处"
    static let gap = String(CJKEmphasis.gap)

    @Test func theReplyNeedsTheGap() {
        #expect(CJKEmphasis.apply(Self.reply).contains(Self.gap))
    }

    /// The HTML copy is MarkdownUI's own cmark-gfm rendering, the chat's parser: it opens and closes the bold at the gap
    /// on both sides, and the copy has no gap.
    @Test func aCopyIsTheWordsAsWritten() throws {
        for (text, strong) in [(Self.reply, "第三个通道（编号 B2）"), ("这是**（重要）说明**的", "（重要）说明"),
                               ("而**通道 #3 (代号 A1)**在", "通道 #3 (代号 A1)"), ("这是**“重要”说明**的", "“重要”说明"),
                               ("成功率**达到 100%**左右", "达到 100%"), ("**(全部)**完成了", "(全部)"), ("很**%的**比例", "%的"),
                               ("**注意\\!**后", "注意!")] {
            let html = RichClipboard.markdownHTML(text)
            #expect(html.contains("<strong>\(strong)</strong>"), "\(text): \(html)")
            #expect(!html.contains(Self.gap), "\(text)")
        }
        let board = try #require(UIPasteboard(name: UIPasteboard.Name("persona-tests-\(UUID().uuidString)"), create: true))
        defer { UIPasteboard.remove(withName: board.name) }
        RichClipboard.copyMarkdown(Self.reply, to: board)
        #expect(board.string == Self.reply)
    }

    @Test func aSelectionCopiesTheWordsAsWritten() throws {
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let s = ReplyText.attributed(Self.reply, look: look, width: 360)
        // Laid out as the chat draws it, the gap in its place, so the words lie over the chat's.
        #expect(s.string.contains(Self.gap))
        #expect(ReplyText.copyText(s) == Self.words)
        let rich = try #require(ReplyText.richCopy(s))
        #expect(!rich.string.contains(Self.gap))
        #expect(rich.string == Self.words)
    }

    @Test func searchFindsTheWordsAsWritten() throws {
        let fields: [String: Any] = ["machine_id": "mac", "session_id": "s1", "title": "Photo sync", "cwd": "/work/sync",
                                     "status": "idle", "state": "idle", "agent": "claude", "last_text": Self.reply]
        let session = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: fields))
        // Search reads the reply as written (its marks included), never the parsed words with the gap.
        #expect(session.matchesScope(.all, terms: ["第三个通道（编号 B2）"]))
        #expect(session.matchesScope(.all, terms: ["的问题集中"]))
        #expect(!(session.lastText ?? "").contains(Self.gap))
    }

    /// Read-aloud parses the reply as written with Foundation's Markdown parser, never through `CJKEmphasis`. That parser
    /// leaves this bold's marks in place, as it did before; nothing is put between the words.
    @Test func readAloudReadsTheWordsAsWritten() {
        let spoken = ReplySpeechText.clean(Self.reply, full: true, truncated: "", omitted: "")
        #expect(!spoken.contains(Self.gap))
        #expect(spoken.replacingOccurrences(of: "**", with: "").contains(Self.words), "\(spoken)")
    }
}
