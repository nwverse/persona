import Foundation
import PersonaKit
import Testing
#if os(iOS)
import UIKit
#endif
@testable import Persona

/// Unit tests for the pure TextKit 2 single-engine rendering core (`MarkdownBlockSplitter`,
/// `MarkdownAttributedTextBuilder`, `MarkdownTextBlockView`, `MarkdownTextBlockSizeCache`),
/// resilient `TextAnchor` / `InlineCommentHighlight` anchoring, backward-compatible `Quote N` / `Comment N`
/// serialization, and split-column edit menu clamping.
struct MarkdownTextBlockTests {

    @Test func textAnchorCodableAndLegacyCacheCompatibility() throws {
        // Legacy cached MessageComment JSON without `anchor` must decode cleanly with `anchor == nil`.
        let legacyJSON = #"{"id":"11111111-1111-1111-1111-111111111111","quoted":"direct","note":"Yes"}"#
        let legacy = try JSONDecoder().decode(MessageComment.self, from: Data(legacyJSON.utf8))
        #expect(legacy.quoted == "direct")
        #expect(legacy.note == "Yes")
        #expect(legacy.anchor == nil)

        // Anchored MessageComment round-trips every `TextAnchor` field cleanly.
        let anchor = TextAnchor(
            itemID: "msg-42",
            partIndex: 2,
            version: 1,
            utf16Start: 12,
            utf16Length: 6,
            before: "hello ",
            exact: "direct"
        )
        let anchored = MessageComment(quoted: "direct", note: "Explain this", anchor: anchor)
        let encoded = try JSONEncoder().encode(anchored)
        let decoded = try JSONDecoder().decode(MessageComment.self, from: encoded)
        #expect(decoded == anchored)
        #expect(decoded.anchor == anchor)
        // Anchored inline quotes emit `> Quote 1` (while `MessageComments.split` parses both `Quote` and legacy `Comment`).
        let serialized = MessageComments.message([anchored], text: "")
        #expect(serialized == "> Quote 1\n> Selected text:\n> > direct\n> \n> Explain this")
        let parsedBack = MessageComments.split(serialized)
        #expect(parsedBack?.comments.count == 1)
        #expect(parsedBack?.comments.first?.quoted == "direct")
        #expect(parsedBack?.comments.first?.note == "Explain this")
        // Unanchored shared fixture comments keep `> Comment 1` for spec/fixtures/comments compatibility.
        let unanchored = MessageComment(quoted: "direct", note: "Explain this")
        #expect(MessageComments.message([unanchored], text: "") == "> Comment 1\n> Selected text:\n> > direct\n> \n> Explain this")
    }

    @Test func textAnchorCaptureAndResolutionAcrossOffsetsAndBlocks() throws {
        let full = "这条消息好像缺少上下文。直接告诉我需求就行。" // i18n-ignore
        let ns = full as NSString
        let targetRange = ns.range(of: "直接") // i18n-ignore
        let anchor = try #require(TextAnchor.capture(itemID: "m1", in: full, utf16Range: targetRange))
        #expect(anchor.exact == "直接") // i18n-ignore
        #expect(anchor.utf16Start == targetRange.location)
        #expect(anchor.utf16Length == targetRange.length)
        #expect(anchor.before == "这条消息好像缺少上下文。") // i18n-ignore
        #expect(anchor.resolve(in: full) == targetRange)

        // Shifted text still resolves via `before + exact`.
        let shifted = "前缀：" + full // i18n-ignore
        let expectedShifted = (shifted as NSString).range(of: "直接") // i18n-ignore
        #expect(anchor.resolve(in: shifted) == expectedShifted)

        // Repeated word across two paragraphs highlights ONLY the paragraph whose `before` matches.
        let para1 = "如果你现在在 Persona App 里看到报错" // i18n-ignore
        let para2 = "如果是想让我排查本机项目或 Persona 的什么问题" // i18n-ignore
        let whole = para1 + "\n\n" + para2
        let secondPersona = (whole as NSString).range(of: "Persona", options: .backwards)
        let disambiguated = try #require(TextAnchor.capture(itemID: "m2", in: whole, utf16Range: secondPersona))
        #expect(disambiguated.resolveRanges(inBlock: para1).isEmpty)
        let para2Hits = disambiguated.resolveRanges(inBlock: para2)
        #expect(para2Hits == [(para2 as NSString).range(of: "Persona")])
    }

    @Test func textAnchorHandlesMultipleHighlightsAndLayoutMarkers() throws {
        let line = "There was a network issue connecting to the server, please try again."
        let ns = line as NSString
        let a1 = try #require(TextAnchor.capture(itemID: "m3", in: line, utf16Range: ns.range(of: "again")))
        let a2 = try #require(TextAnchor.capture(itemID: "m3", in: line, utf16Range: ns.range(of: "network")))
        let ranges = InlineCommentHighlight.ranges(for: [a1, a2], in: line)
        #expect(ranges == [ns.range(of: "network"), ns.range(of: "again")])

        // Layout-only thin spaces (`\u{200A}`) and file-icon marks (`\u{2000}\u{2006}`) map back to original UTF-16 indices.
        let withMarkers = "看 \u{2000}\u{2006}a.md 和\u{200A}直接\u{200A}修改" // i18n-ignore
        let clean = "看 a.md 和直接修改" // i18n-ignore
        let cleanRange = (clean as NSString).range(of: "直接") // i18n-ignore
        let markerAnchor = try #require(TextAnchor.capture(itemID: "m4", in: clean, utf16Range: cleanRange))
        let resolved = markerAnchor.resolveRanges(inBlock: withMarkers)
        #expect(resolved == [(withMarkers as NSString).range(of: "直接")]) // i18n-ignore
    }

    @Test func textAnchorCapturesSafelyAcrossEmojiSurrogatePairs() throws {
        let prefix = String(repeating: "😀", count: 15) // 30 UTF-16 units
        let text = prefix + "target"
        let range = (text as NSString).range(of: "target")
        let anchor = try #require(TextAnchor.capture(itemID: "m5", in: text, utf16Range: range))
        #expect(anchor.before.utf16.count <= TextAnchor.maxBeforeUnits)
        #expect(anchor.exact == "target")
        #expect(anchor.resolve(in: text) == range)
    }

    @Test func splitRightColumnMenuClampGeometryPreservesVerticalBounds() {
        let windowLocal = CGRect(x: -324, y: -120, width: 951, height: 669)
        let paneLocal = CGRect(x: -4, y: -42, width: 631, height: 487) // starts 320 pt right of window.minX
        let leftmostWord = CGRect(x: 16, y: 120, width: 22, height: 40)
        let clamped = InlineSelectionGeometry.clampedMenuTargetRect(
            leftmostWord,
            paneRectInLocal: paneLocal,
            windowRectInLocal: windowLocal
        )
        #expect(clamped.midX >= paneLocal.minX + 180 + Theme.Space.m - 0.5)
        #expect(clamped.minY == leftmostWord.minY)
        #expect(clamped.height == leftmostWord.height)

        // Centered word inside right column stays untouched.
        let middleWord = CGRect(x: 290, y: 120, width: 40, height: 40)
        #expect(InlineSelectionGeometry.clampedMenuTargetRect(middleWord, paneRectInLocal: paneLocal, windowRectInLocal: windowLocal) == middleWord)

        // Single-column full-width layout stays untouched even on the leftmost word.
        let singleWindow = CGRect(x: -20, y: 0, width: 393, height: 852)
        let singlePane = CGRect(x: -20, y: 80, width: 393, height: 660)
        #expect(InlineSelectionGeometry.clampedMenuTargetRect(leftmostWord, paneRectInLocal: singlePane, windowRectInLocal: singleWindow) == leftmostWord)
    }

    #if os(iOS)
    @Test @MainActor func markdownBlockSplitterSeparatesTextAndRichBlocksCleanly() {
        let md = """
        # Heading One

        First paragraph with **bold** and `inlineCode`.

        - Item one
          - Nested item
        - Item two

        > Short blockquote stays inside single-engine TextKit 2.

        ```swift
        let answer = 42
        ```

        | Col A | Col B |
        | --- | --- |
        | A | B |

        Final trailing paragraph.
        """
        let blocks = MarkdownBlockSplitter.split(md)
        // 0: .text (heading + paragraph + nested list + short quote coalesced into ONE TextKit 2 block)
        // 1: .rich (fenced code block)
        // 2: .rich (GFM table)
        // 3: .text (trailing paragraph)
        #expect(blocks.count == 4)
        #expect(blocks[0].kind == .text)
        #expect(blocks[0].markdown.contains("# Heading One"))
        #expect(blocks[0].markdown.contains("Short blockquote stays inside single-engine TextKit 2"))
        #expect(blocks[1].kind == .rich)
        #expect(blocks[1].markdown.contains("let answer = 42"))
        #expect(blocks[2].kind == .rich)
        #expect(blocks[2].markdown.contains("| Col A | Col B |"))
        #expect(blocks[3].kind == .text)
        #expect(blocks[3].markdown == "Final trailing paragraph.")
        #expect(blocks[0].topGap == 0)
        #expect(blocks[1].topGap > 0)

        // Long foldable blockquote (>5 lines) stays `.rich` so `ReplyQuote` disclosure keeps working.
        let longQuote = (1...7).map { "> Quoted line \($0) verifying foldable long quote stays rich." }.joined(separator: "\n")
        let quoteBlocks = MarkdownBlockSplitter.split(longQuote)
        #expect(quoteBlocks.count == 1)
        #expect(quoteBlocks[0].kind == .rich)
    }

    @Test @MainActor func textAnchorMatchesLinkCodeListAndCJKAdjacentInlineCodeInTextKit2() throws {
        let markdown = """
        - **Started**: [Fix alignment issue](https://example.com/task/1) is running on the node.
        - **Merged**: [Support outside tap dismissal](https://example.com/task/2) merged into`main`（PR [#53103](https://example.com/pr/53103), commit`7c6a5b62afff`）：ready to verify.
        """ // i18n-ignore

        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let baseAttr = MarkdownAttributedTextBuilder.buildMarkdown(markdown, context: .init(look: look))
        let cleanFull = MarkdownAttributedTextBuilder.cleanCopyText(baseAttr)

        // Case 1: Mid-link through end of list item across CJK-adjacent inline code.
        let quote1 = "outside tap dismissal merged into main（PR #53103, commit 7c6a5b62afff）：ready to verify." // i18n-ignore
        let r1 = (cleanFull as NSString).range(of: "outside tap dismissal")
        #expect(r1.location != NSNotFound)
        let a1 = try #require(TextAnchor.capture(itemID: "m-1209", in: cleanFull, utf16Range: r1))
        let comment1 = MessageComment(quoted: quote1, note: "Check highlight", anchor: a1)
        let highlighted = MarkdownAttributedTextBuilder.buildMarkdown(
            markdown,
            context: .init(look: look),
            comments: [comment1]
        )
        let hlRange = (highlighted.string as NSString).range(of: "outside tap dismissal")
        #expect(hlRange.location != NSNotFound)
        #expect((highlighted.attribute(.tk2QuoteHighlightID, at: hlRange.location, effectiveRange: nil) as? UUID) == comment1.id)

        // Case 2: Real `PathMarkdown.mark` and `PersonRefs.pillMark` strip cleanly when resolving highlights.
        let withRealMarks = "Check \(PathMarkdown.mark)MarkdownTextBlockView.swift and \(PersonRefs.pillMark)Alice edits"
        let cleanMarks = "Check MarkdownTextBlockView.swift and Alice edits"
        let r2 = (cleanMarks as NSString).range(of: "MarkdownTextBlockView.swift and Alice")
        let a2 = try #require(TextAnchor.capture(itemID: "m-marks", in: cleanMarks, utf16Range: r2))
        let markHits = InlineCommentHighlight.ranges(for: [a2], in: withRealMarks)
        #expect(markHits.count == 1)
    }

    @Test @MainActor func markdownTextBlockViewSupportsPureTextKit2SelectionHighlightsAndTapHitTesting() throws {
        let linkURL = try #require(URL(string: "https://example.com/codex"))
        let sample = "Inspect [TextKit 2 architecture](https://example.com/codex) with `NSTextLayoutManager` selection and persistent quote highlights."
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let comment = MessageComment(
            quoted: "persistent quote highlights",
            note: "Confirm tap opens edit or remove",
            anchor: TextAnchor(
                itemID: "msg-tk2",
                utf16Start: 0,
                utf16Length: 27,
                before: "selection and ",
                exact: "persistent quote highlights"
            )
        )
        let attr = MarkdownAttributedTextBuilder.buildMarkdown(sample, context: .init(look: look), comments: [comment])

        let view = MarkdownTextBlockView()
        view.itemID = "msg-tk2"
        view.setContent(attr, activeComments: [comment])

        let measured = view.measureSize(forWidth: 360, hugsWidth: false)
        #expect(measured.width == 360)
        #expect(measured.height > 30)
        view.frame = CGRect(origin: .zero, size: measured)
        view.layoutIfNeeded()

        // 1. Verify custom attributes on the single-engine NSAttributedString.
        let ns = attr.string as NSString
        let codeRange = ns.range(of: "NSTextLayoutManager")
        #expect(codeRange.location != NSNotFound)
        #expect(attr.attribute(.tk2InlineCode, at: codeRange.location, effectiveRange: nil) != nil)

        let linkRange = ns.range(of: "TextKit 2 architecture")
        #expect(linkRange.location != NSNotFound)
        #expect((attr.attribute(.tk2Link, at: linkRange.location, effectiveRange: nil) as? URL) == linkURL)

        let hlRange = ns.range(of: "persistent quote highlights")
        #expect(hlRange.location != NSNotFound)
        #expect((attr.attribute(.tk2QuoteHighlightID, at: hlRange.location, effectiveRange: nil) as? UUID) == comment.id)

        // 2. Verify UITextInput geometry & selection rects (`containsStart`, `containsEnd`, `caretRect`).
        let tkRange = TK2TextRange(nsRange: codeRange)
        view.selectedTextRange = tkRange
        #expect(view.hasActiveSelection)
        #expect(view.text(in: tkRange) == "NSTextLayoutManager")
        let selRects = view.selectionRects(for: tkRange)
        #expect(!selRects.isEmpty)
        #expect(selRects.first?.containsStart == true)
        #expect(selRects.last?.containsEnd == true)
        let caret = view.caretRect(for: tkRange.start)
        #expect(caret.width > 0 && caret.height > 10)
        let first = view.firstRect(for: tkRange)
        #expect(!first.isEmpty)
        // Expanded hit-test area allows grabbing handles above line 1 when selection is active.
        #expect(view.point(inside: CGPoint(x: 20, y: -6), with: nil))
        view.clearSelection(notifyDelegate: true)
        #expect(!view.point(inside: CGPoint(x: 20, y: -6), with: nil))

        // 3. Verify same-layer tap hit-testing distinguishes quote highlight vs link vs plain prose.
        let hlRect = view.firstRect(for: TK2TextRange(nsRange: hlRange))
        #expect(!hlRect.isEmpty)
        let hlHit = try #require(view.tapHit(at: CGPoint(x: hlRect.midX, y: hlRect.midY)))
        if case .highlight(let hitComment, _) = hlHit.target {
            #expect(hitComment.id == comment.id)
        } else {
            Issue.record("Expected highlight tap hit on quoted span")
        }

        let linkRect = view.firstRect(for: TK2TextRange(nsRange: linkRange))
        #expect(!linkRect.isEmpty)
        let linkHit = try #require(view.tapHit(at: CGPoint(x: linkRect.midX, y: linkRect.midY)))
        if case .link(let hitURL) = linkHit.target {
            #expect(hitURL == linkURL)
        } else {
            Issue.record("Expected link tap hit on Markdown link")
        }

        // 4. Verify rendering pass succeeds in both Light and Dark mode without crashing.
        for style in [UIUserInterfaceStyle.light, .dark] {
            view.overrideUserInterfaceStyle = style
            let renderer = UIGraphicsImageRenderer(size: measured)
            let img = renderer.image { _ in
                view.drawHierarchy(in: CGRect(origin: .zero, size: measured), afterScreenUpdates: false)
            }
            #expect(img.size.height == measured.height)
        }
        view.teardown()
    }

    @Test @MainActor func markdownTextBlockViewHugsWidthForCompactUserBubbleAndDoubleFlippedScrollAutoScroll() throws {
        let shortAttr = MarkdownAttributedTextBuilder.buildPlain(
            "OK",
            ink: .primary,
            link: Theme.accent,
            linkedWords: nil,
            icons: [:],
            design: .default,
            traits: UITraitCollection(preferredContentSizeCategory: .large),
            comments: []
        )
        let view = MarkdownTextBlockView()
        view.isPlainUserMessage = true
        view.hugsWidth = true
        view.setContent(shortAttr, activeComments: [])
        let compact = view.measureSize(forWidth: 320, hugsWidth: true)
        #expect(compact.width > 16 && compact.width < 80, "Short user bubble must hug its text width, got \(compact.width)")
        #expect(compact.height > 15)

        // Verify double-flipped `.flippedBack()` scroll container math & coordinate orientation.
        let windowFrame = CGRect(x: 0, y: 0, width: 393, height: 852)
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = windowFrame
        } else {
            window = UIWindow(frame: windowFrame)
        }
        let root = UIViewController()
        root.view.frame = windowFrame
        window.rootViewController = root
        window.isHidden = false
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }

        let scrollView = UIScrollView(frame: windowFrame)
        scrollView.contentSize = CGSize(width: 393, height: 2400)
        scrollView.transform = CGAffineTransform(scaleX: 1, y: -1) // outer `.flippedBack()`
        let row = UIView(frame: CGRect(x: 16, y: 200, width: 360, height: 60))
        row.transform = CGAffineTransform(scaleX: 1, y: -1) // inner row `.flippedBack()`
        view.frame = CGRect(origin: .zero, size: compact)
        row.addSubview(view)
        scrollView.addSubview(row)
        root.view.addSubview(scrollView)
        root.view.layoutIfNeeded()

        // Outer scroll view is vertically flipped, while double-flipped text block is upright in window space.
        #expect(TextSelectionEdgeAutoScrollSupport.isVerticallyFlipped(scrollView, in: window))
        let topWin = view.convert(CGPoint(x: 0, y: 0), to: window)
        let bottomWin = view.convert(CGPoint(x: 0, y: 20), to: window)
        #expect(bottomWin.y > topWin.y, "Double-flipped MarkdownTextBlockView must remain upright in window space")
        #expect(TextSelectionEdgeAutoScrollSupport.contentOffsetDeltaY(visualDeltaY: -12, isVerticallyFlipped: true) == 12)
        #expect(TextSelectionEdgeAutoScrollSupport.contentOffsetDeltaY(visualDeltaY: 12, isVerticallyFlipped: false) == 12)

        view.teardown()
    }

    @Test func markdownTextBlockSizeCacheQuantizesAndEvictsCleanly() {
        var cache = MarkdownTextBlockSizeCache(limit: 2)
        let s1 = CGSize(width: 320, height: 84)
        let s2 = CGSize(width: 580, height: 48)
        let s3 = CGSize(width: 400, height: 66)

        cache.store(s1, width: 320.0, fingerprint: 11, hugsWidth: false)
        // Quantized within 0.5pt hits cache cleanly.
        #expect(cache.get(width: 320.1, fingerprint: 11, hugsWidth: false) == s1)
        #expect(cache.get(width: 320.0, fingerprint: 12, hugsWidth: false) == nil)
        #expect(cache.get(width: 320.0, fingerprint: 11, hugsWidth: true) == nil)

        cache.store(s2, width: 580.0, fingerprint: 11, hugsWidth: false)
        cache.store(s3, width: 400.0, fingerprint: 11, hugsWidth: false)
        // Oldest entry (s1) evicted when exceeding limit=2.
        #expect(cache.get(width: 320.0, fingerprint: 11, hugsWidth: false) == nil)
        #expect(cache.get(width: 580.0, fingerprint: 11, hugsWidth: false) == s2)
        #expect(cache.get(width: 400.0, fingerprint: 11, hugsWidth: false) == s3)

        cache.clear()
        #expect(cache.get(width: 580.0, fingerprint: 11, hugsWidth: false) == nil)
    }

    @Test @MainActor func textKit2SplitRightColumnClampsMenuAnchorHorizontally() throws {
        let windowFrame = CGRect(x: 0, y: 0, width: 951, height: 669)
        let viewport = CGRect(x: 320, y: 78, width: 631, height: 487)
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = windowFrame
        } else {
            window = UIWindow(frame: windowFrame)
        }
        let root = UIViewController()
        root.view.frame = windowFrame
        window.rootViewController = root
        window.isHidden = false
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }

        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let attr = MarkdownAttributedTextBuilder.buildMarkdown("Why the system edit menu must stay inside the right chat column.", context: .init(look: look))
        let view = MarkdownTextBlockView()
        view.viewportRectProvider = { viewport }
        view.frame = CGRect(x: 340, y: 140, width: 591, height: 80)
        root.view.addSubview(view)
        view.setContent(attr, activeComments: [])
        view.layoutIfNeeded()

        let leftmost = TK2TextRange(start: 0, end: 3)
        view.selectedTextRange = leftmost
        let clampedLocal = view.clampedMenuTargetRect(for: leftmost)
        let clampedWindow = view.convert(clampedLocal, to: window)
        #expect(clampedWindow.midX >= viewport.minX + 180 + Theme.Space.m - 1.0,
                "TextKit 2 menu anchor \(clampedWindow.midX) crossed too close to split divider \(viewport.minX)")

        view.teardown()
    }
    #endif
}
